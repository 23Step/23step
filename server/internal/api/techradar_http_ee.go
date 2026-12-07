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
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/ee/techradar"
	"github.com/23Step/23step/server/internal/tenant"
)

type techRadarFilterState struct {
	Tab             string
	View            string
	Repo            string
	Quadrant        string
	Ring            string
	Blip            string
	Query           string
	Visibility      string
	Discoverability string
	Author          string
}

func (f techRadarFilterState) Href() string {
	v := url.Values{}
	if f.Tab != "" && f.Tab != "radar" {
		v.Set("tab", f.Tab)
	}
	if f.View != "" && f.View != "all" {
		v.Set("view", f.View)
	}
	if f.Repo != "" {
		v.Set("repo", f.Repo)
	}
	if f.Quadrant != "" && f.Quadrant != "all" {
		v.Set("quadrant", f.Quadrant)
	}
	if f.Ring != "" && f.Ring != "all" {
		v.Set("ring", f.Ring)
	}
	if f.Blip != "" {
		v.Set("blip", f.Blip)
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
		return "/app/marketplace/techradar"
	}
	return "/app/marketplace/techradar?" + v.Encode()
}

func (f techRadarFilterState) WithTab(tab string) string {
	f.Tab = tab
	if tab == "sweeps" {
		f.Blip = ""
	}
	return f.Href()
}

func (f techRadarFilterState) WithView(v string) string {
	f.View = v
	f.Blip = ""
	return f.Href()
}

func (f techRadarFilterState) WithRepo(rk string) string {
	if strings.EqualFold(f.Repo, rk) {
		f.Repo = ""
	} else {
		f.Repo = rk
	}
	f.Blip = ""
	return f.Href()
}

func (f techRadarFilterState) WithQuadrant(q string) string {
	if q == "" || q == "all" || strings.EqualFold(f.Quadrant, q) {
		f.Quadrant = ""
	} else {
		f.Quadrant = q
	}
	f.Blip = ""
	return f.Href()
}

func (f techRadarFilterState) WithRing(r string) string {
	if r == "" || r == "all" || strings.EqualFold(f.Ring, r) {
		f.Ring = ""
	} else {
		f.Ring = r
	}
	f.Blip = ""
	return f.Href()
}

func (f techRadarFilterState) WithBlip(key string) string {
	f.Tab = "radar"
	f.Blip = key
	return f.Href()
}

type techRadarBlipView struct {
	tenant.TechRadarBlip
	Index         int                               `json:"index"`
	Href          string                            `json:"href"`
	SessionHref   string                            `json:"session_href"`
	QuadrantTitle string                            `json:"quadrant_title"`
	RingTitle     string                            `json:"ring_title"`
	RingClass     string                            `json:"ring_class"`
	MoveBadge     string                            `json:"move_badge"`
	MoveLabel     string                            `json:"move_label"`
	MoveClass     string                            `json:"move_class"`
	UpdatedShort  string                            `json:"updated_short"`
	Repos         []string                          `json:"repos"`
	Signals       []string                          `json:"signals"`
	MigratingFrom []string                          `json:"migrating_from,omitempty"`
	History       []techradar.RadarBlipHistoryEntry `json:"history"`
	Evidence      []techradar.RadarEvidenceItem     `json:"evidence"`
	VisualProof   []lastlook.VisualProofItem           `json:"visual_proof,omitempty"`
	DefaultCiteID string                            `json:"default_cite_id"`
}

type techRadarQuadrantGroup struct {
	Key   string              `json:"key"`
	Title string              `json:"title"`
	Items []techRadarBlipView `json:"items"`
}

type techRadarRingStat struct {
	Key    string
	Label  string
	Class  string
	Count  int
	Active bool
	Href   string
}

type techRadarSweepFeedItem struct {
	tenant.TechRadarSweep
	Href           string
	ShareHref      string
	ShareURL       string
	SessionHref    string
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
}

func techRadarSharePath(doc tenant.TechRadarSweep) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/n/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/techradar/" + url.PathEscape(doc.SessionID)
}

func radarRingClass(ring string) string {
	switch tenant.NormalizeRadarRing(ring) {
	case techradar.RingAdopted:
		return "is-adopted"
	case techradar.RingTesting:
		return "is-testing"
	case techradar.RingMigrating:
		return "is-migrating"
	case techradar.RingHold:
		return "is-hold"
	default:
		return "is-prototyping"
	}
}

func radarMovementPresentation(mov, prevRing, ring string) (badge, label, cls string) {
	switch strings.ToLower(strings.TrimSpace(mov)) {
	case "new":
		return "▲ NEW", "Newly pinged on radar", "is-new"
	case "promoted":
		if prevRing != "" {
			return "◈ PROMOTED", fmt.Sprintf("Promoted from %s → %s", techradar.RingLabel(prevRing), techradar.RingLabel(ring)), "is-promoted"
		}
		return "◈ PROMOTED", "Promoted inward", "is-promoted"
	case "migrating":
		return "⇄ MIGRATING", "Active migration underway", "is-migrating"
	case "demoted":
		if prevRing != "" {
			return "↘ SHIFTED", fmt.Sprintf("Moved from %s → %s", techradar.RingLabel(prevRing), techradar.RingLabel(ring)), "is-demoted"
		}
		return "↘ SHIFTED", "Shifted outward", "is-demoted"
	default:
		return "● STEADY", "Reinforced across sessions", "is-steady"
	}
}

func rewriteTechRadarMediaURLs(shareOrSessionKey string, isPublicShort bool, vp []lastlook.VisualProofItem, ev []techradar.RadarEvidenceItem) {
	key := strings.TrimSpace(shareOrSessionKey)
	if key == "" {
		return
	}
	prefix := "/app/marketplace/techradar/"
	if isPublicShort {
		prefix = "/n/"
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

func buildTechRadarBlipView(idx int, b tenant.TechRadarBlip, f techRadarFilterState, isPublicShort bool, shortKey string) techRadarBlipView {
	var payload techradar.StoredBlipPayload
	_ = json.Unmarshal([]byte(b.BlipJSON), &payload)
	var repos []string
	_ = json.Unmarshal([]byte(b.ReposJSON), &repos)
	if len(repos) == 0 && b.LastRepoKey != "" {
		repos = []string{b.LastRepoKey}
	}

	mediaKey := b.LastSessionID
	if isPublicShort && shortKey != "" {
		mediaKey = shortKey
	}
	rewriteTechRadarMediaURLs(mediaKey, isPublicShort, payload.VisualProof, payload.Evidence)

	defaultCite := ""
	if len(payload.Evidence) > 0 {
		defaultCite = payload.Evidence[0].ID
	}
	mBadge, mLabel, mClass := radarMovementPresentation(b.Movement, b.PreviousRing, b.Ring)
	sessHref := "/app/sessions"
	if b.LastSessionID != "" {
		sessHref = "/app/sessions/" + url.PathEscape(b.LastSessionID)
	}

	return techRadarBlipView{
		TechRadarBlip: b,
		Index:         idx,
		Href:          f.WithBlip(b.TechKey),
		SessionHref:   sessHref,
		QuadrantTitle: techradar.QuadrantLabel(b.Quadrant),
		RingTitle:     techradar.RingLabel(b.Ring),
		RingClass:     radarRingClass(b.Ring),
		MoveBadge:     mBadge,
		MoveLabel:     mLabel,
		MoveClass:     mClass,
		UpdatedShort:  formatShortDate(b.UpdatedAt),
		Repos:         repos,
		Signals:       payload.Signals,
		MigratingFrom: payload.MigratingFrom,
		History:       payload.History,
		Evidence:      payload.Evidence,
		VisualProof:   payload.VisualProof,
		DefaultCiteID: defaultCite,
	}
}

func groupBlipsByQuadrant(blips []techRadarBlipView) []techRadarQuadrantGroup {
	order := []string{
		techradar.QuadLanguages,
		techradar.QuadData,
		techradar.QuadPlatforms,
		techradar.QuadTools,
	}
	byQ := map[string][]techRadarBlipView{}
	for _, b := range blips {
		q := tenant.NormalizeRadarQuadrant(b.Quadrant)
		byQ[q] = append(byQ[q], b)
	}
	var out []techRadarQuadrantGroup
	for _, q := range order {
		if len(byQ[q]) == 0 {
			continue
		}
		out = append(out, techRadarQuadrantGroup{
			Key:   q,
			Title: techradar.QuadrantLabel(q),
			Items: byQ[q],
		})
	}
	return out
}

func compileLivingRadarMarkdown(orgName string, blips []techRadarBlipView) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s — Living Technology Sonar Radar\n\n", nonEmptyStr(orgName, "Organization"))
	fmt.Fprintf(&sb, "Tracked Technologies: **%d**\n\n", len(blips))
	sb.WriteString("| # | Technology | Quadrant | Ring | Movement | Confidence | Sessions | Repos | Notes |\n")
	sb.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, b := range blips {
		note := strings.ReplaceAll(b.Summary, "|", "\\|")
		if b.MigratingTo != "" {
			note += " (→ " + b.MigratingTo + ")"
		}
		fmt.Fprintf(&sb, "| %d | **%s** | %s | **%s** | `%s` | %d%% | %d | %s | %s |\n",
			b.Index, b.Name, b.QuadrantTitle, b.RingTitle, b.Movement, b.Confidence, b.SessionCount, strings.Join(b.Repos, ", "), note)
	}
	return strings.TrimSpace(sb.String()) + "\n"
}

func (s *Server) techradarHomePage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/techradar")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginTechRadar)
	trSub, hasSub := subMap[tenant.PluginTechRadar]
	if !hasSub || !trSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to TechRadar in Session Marketplace to access this plugin")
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
	if tab != "sweeps" {
		tab = "radar"
	}
	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	switch view {
	case "all", "mine", "squad", "team", "org":
	default:
		if tab == "sweeps" {
			view = "mine"
		} else {
			view = "all"
		}
	}
	repoFilter := strings.TrimSpace(q.Get("repo"))
	quadFilter := strings.ToLower(strings.TrimSpace(q.Get("quadrant")))
	ringFilter := strings.ToLower(strings.TrimSpace(q.Get("ring")))
	blipSlug := strings.ToLower(strings.TrimSpace(q.Get("blip")))
	query := strings.TrimSpace(q.Get("q"))
	visibility := normalizeStepVisibilityFilter(q.Get("visibility"))
	discoverability := normalizeStepDiscoverabilityFilter(q.Get("discoverability"))
	author := strings.TrimSpace(q.Get("author"))
	isJSON := wantsJSON(r)
	wantCandidates := query == "" && visibility == "" && discoverability == "" && author == ""
	sweepView := view
	if sweepView == "all" {
		sweepView = "mine"
	}

	var unfilteredBlips, broaderBlips []tenant.TechRadarBlip
	var broaderErr error
	var sweepDocs []tenant.TechRadarSweep
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, "", wantCandidates, !isJSON, func() error {
		var berr error
		var fns []func()
		fns = append(fns, func() {
			unfilteredBlips, berr = s.accounts.ListTechRadarBlips(r.Context(), p, tenant.TechRadarFilter{
				View:            view,
				RepoKey:         repoFilter,
				Query:           query,
				Visibility:      visibility,
				Discoverability: discoverability,
				Author:          author,
				Limit:           200,
			})
		})
		if repoFilter != "" {
			fns = append(fns, func() {
				broaderBlips, broaderErr = s.accounts.ListTechRadarBlips(r.Context(), p, tenant.TechRadarFilter{
					View:        view,
					Limit:       200,
					SummaryOnly: true,
				})
			})
		}
		fns = append(fns, func() {
			sweepDocs, _ = s.accounts.ListTechRadarSweeps(r.Context(), p, tenant.TechRadarFilter{
				View:            sweepView,
				RepoKey:         repoFilter,
				Query:           query,
				Visibility:      visibility,
				Discoverability: discoverability,
				Author:          author,
				Limit:           60,
				SummaryOnly:     !isJSON,
			})
		})
		runConcurrent(fns...)
		return berr
	})
	if err != nil {
		s.failPage(w, r, err)
		return
	}

	// Also collect all repo keys across visible blips in this view.
	allRepoBlips := unfilteredBlips
	if repoFilter != "" && broaderErr == nil {
		allRepoBlips = broaderBlips
	}
	seenRepo := map[string]bool{}
	var repoKeys []string
	for _, b := range allRepoBlips {
		var rks []string
		_ = json.Unmarshal([]byte(b.ReposJSON), &rks)
		if len(rks) == 0 && b.LastRepoKey != "" {
			rks = []string{b.LastRepoKey}
		}
		for _, rk := range rks {
			rk = strings.TrimSpace(rk)
			if rk != "" && !seenRepo[strings.ToLower(rk)] {
				seenRepo[strings.ToLower(rk)] = true
				repoKeys = append(repoKeys, rk)
			}
		}
	}
	sort.Strings(repoKeys)

	ringCounts := map[string]int{}
	migrationPairs := []techradar.RadarMigrationPair{}
	seenMig := map[string]bool{}
	for _, b := range unfilteredBlips {
		ringCounts[b.Ring]++
		if b.MigratingTo != "" {
			mk := b.TechKey + "->" + strings.ToLower(b.MigratingTo)
			if !seenMig[mk] {
				seenMig[mk] = true
				migrationPairs = append(migrationPairs, techradar.RadarMigrationPair{
					FromKey:  b.TechKey,
					FromName: b.Name,
					ToKey:    techradar.NormalizeTechKey(b.MigratingTo),
					ToName:   b.MigratingTo,
					Stage:    "active",
					Summary:  b.Summary,
				})
			}
		}
	}

	filter := techRadarFilterState{
		Tab:             tab,
		View:            view,
		Repo:            repoFilter,
		Quadrant:        quadFilter,
		Ring:            ringFilter,
		Blip:            blipSlug,
		Query:           query,
		Visibility:      visibility,
		Discoverability: discoverability,
		Author:          author,
	}

	var blipViews []techRadarBlipView
	var plotted []techradar.PlottedBlip
	for _, b := range unfilteredBlips {
		if quadFilter != "" && quadFilter != "all" && b.Quadrant != tenant.NormalizeRadarQuadrant(quadFilter) {
			continue
		}
		if ringFilter != "" && ringFilter != "all" && b.Ring != tenant.NormalizeRadarRing(ringFilter) {
			continue
		}
		idx := len(blipViews) + 1
		bv := buildTechRadarBlipView(idx, b, filter, false, "")
		blipViews = append(blipViews, bv)
		plotted = append(plotted, techradar.PlottedBlip{
			Index:        idx,
			TechKey:      b.TechKey,
			Name:         b.Name,
			Quadrant:     b.Quadrant,
			Ring:         b.Ring,
			PreviousRing: b.PreviousRing,
			Movement:     b.Movement,
			Confidence:   b.Confidence,
			MigratingTo:  b.MigratingTo,
			SessionCount: b.SessionCount,
		})
	}

	activeIdx := 0
	if blipSlug != "" {
		for i, bv := range blipViews {
			if bv.TechKey == blipSlug {
				activeIdx = i
				break
			}
		}
	}
	var activeBlip *techRadarBlipView
	activeKey := ""
	if len(blipViews) > 0 {
		activeBlip = &blipViews[activeIdx]
		activeKey = activeBlip.TechKey
	}

	sonarSVG := template.HTML(techradar.RenderSonarRadarSVG(plotted, activeKey))
	quadGroups := groupBlipsByQuadrant(blipViews)

	ringStats := []techRadarRingStat{
		{Key: techradar.RingAdopted, Label: "Adopted", Class: "is-adopted", Count: ringCounts[techradar.RingAdopted], Active: ringFilter == techradar.RingAdopted, Href: filter.WithRing(techradar.RingAdopted)},
		{Key: techradar.RingTesting, Label: "Testing", Class: "is-testing", Count: ringCounts[techradar.RingTesting], Active: ringFilter == techradar.RingTesting, Href: filter.WithRing(techradar.RingTesting)},
		{Key: techradar.RingPrototyping, Label: "Prototyping", Class: "is-prototyping", Count: ringCounts[techradar.RingPrototyping], Active: ringFilter == techradar.RingPrototyping, Href: filter.WithRing(techradar.RingPrototyping)},
		{Key: techradar.RingMigrating, Label: "Migrating", Class: "is-migrating", Count: ringCounts[techradar.RingMigrating], Active: ringFilter == techradar.RingMigrating, Href: filter.WithRing(techradar.RingMigrating)},
		{Key: techradar.RingHold, Label: "Hold", Class: "is-hold", Count: ringCounts[techradar.RingHold], Active: ringFilter == techradar.RingHold, Href: filter.WithRing(techradar.RingHold)},
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	canManageOrg := subbar.CanManageOrg
	baseURL := strings.TrimRight(s.base(r), "/")

	sweepItems := make([]techRadarSweepFeedItem, 0, len(sweepDocs))
	sweptSet := make(map[string]bool, len(sweepDocs))
	for _, d := range sweepDocs {
		sweptSet[d.SessionID] = true
		shPath := techRadarSharePath(d)
		sweepItems = append(sweepItems, techRadarSweepFeedItem{
			TechRadarSweep: d,
			Href:           "/app/marketplace/techradar/" + url.PathEscape(d.SessionID),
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
		candidates = buildUnreviewedCandidates(extras.sessionGroups, sweptSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription": trSub,
			"tab":          tab,
			"view":         view,
			"repo":         repoFilter,
			"repos":        repoKeys,
			"ring_counts":  ringCounts,
			"blips":        blipViews,
			"migrations":   migrationPairs,
			"sweeps":       sweepDocs,
			"candidates":   candidates,
		})
		return
	}

	org := extras.org
	rawMarkdown := compileLivingRadarMarkdown(org.Name, blipViews)
	var homeCollab pluginCollabView
	if activeBlip != nil {
		for _, b := range unfilteredBlips {
			if strings.EqualFold(b.TechKey, activeBlip.TechKey) {
				homeCollab, _ = s.collabForTechRadarBlip(r, p, true, true, b)
				break
			}
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := techRadarTmpl.Execute(w, map[string]any{
		"SEOHead":        renderShareSEOHead(shareSEOMeta{Public: false}),
		"Org":            org,
		"PlanName":       s.effectivePlan(org).Name,
		"Subbar":         subbar,
		"Collab":         homeCollab,
		"ShowSubbar":     true,
		"InSameOrg":      true,
		"IsSingleSweep":  false,
		"Tab":            tab,
		"View":           view,
		"Query":          query,
		"ActiveRepo":     repoFilter,
		"ActiveQuadrant": quadFilter,
		"ActiveRing":     ringFilter,
		"RepoKeys":       repoKeys,
		"Filter":         filter,
		"TotalBlips":     len(unfilteredBlips),
		"RingStats":      ringStats,
		"Migrations":     migrationPairs,
		"SonarSVG":       sonarSVG,
		"Blips":          blipViews,
		"QuadrantGroups": quadGroups,
		"ActiveBlip":     activeBlip,
		"SweepItems":     sweepItems,
		"Candidates":     candidates,
		"RawMarkdown":    rawMarkdown,
		"ClientDataJSON": marshalSafeScriptJSON(blipViews),
		"Notice":         marketplaceNoticeText(q.Get("sub")),
		"Header":         s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("techradar home page: %v", err)
	}
}

func (s *Server) techradarSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/techradar/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "techradar_settings")
	trSub, hasSub := subMap[tenant.PluginTechRadar]
	if !hasSub || !trSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to TechRadar in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginTechRadar, trSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginTechRadar, p.Email, now)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     trSub,
			"org_enabled":      trSub.Enabled,
			"trigger_mode":     trSub.TriggerMode,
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
	if err := techRadarSettingsTmpl.Execute(w, map[string]any{
		"Org":              org,
		"PlanName":         s.effectivePlan(org).Name,
		"Subbar":           subbar,
		"Sub":              trSub,
		"TriggerModeLabel": triggerModeLabel(trSub.TriggerMode),
		"CanManageOrg":     canManageOrg,
		"IsTeamAdmin":      isTeamAdmin,
		"Teams":            teamsView,
		"Squads":           squadsView,
		"EffectiveForMe":   effMe,
		"BlockedReason":    blockedReason,
		"Notice":           marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":           s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("techradar settings page: %v", err)
	}
}

func (s *Server) resolveTechRadarSweepForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.TechRadarSweep, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetTechRadarSweep(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginTechRadar)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to TechRadar in Session Marketplace")
				}
				return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This TechRadar sweep is not shared with you")
			}
			return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicTechRadarSweep(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginTechRadar); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This TechRadar sweep is not shared with you")
			}
			return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this TechRadar sweep")
			return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginTechRadar)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to TechRadar in Session Marketplace")
		}
		return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.TechRadarSweepExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This TechRadar sweep is not shared with you")
		}
		return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, tenant.PluginTechRadar, id, now); lazyOK {
		if got, gerr := s.accounts.GetTechRadarSweep(r.Context(), p, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginTechRadar, quotaMsg)
		return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.TechRadarSweep{}, tenant.Principal{}, false, false, false
}

func (s *Server) techradarDocPage(w http.ResponseWriter, r *http.Request) {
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

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveTechRadarSweepForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var sw techradar.StructuredTechRadarSweep
	_ = json.Unmarshal([]byte(doc.SweepJSON), &sw)

	isShort := strings.HasPrefix(r.URL.Path, "/n/")
	mediaKey := doc.SessionID
	if doc.ShareID != "" {
		mediaKey = doc.ShareID
		isShort = true
	}
	rewriteTechRadarMediaURLs(mediaKey, isShort, sw.VisualProof, sw.Evidence)

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := techRadarSharePath(doc)
	baseURL := strings.TrimRight(s.base(r), "/")
	shareURL := baseURL + shPath
	collab, hyd := s.collabForTechRadarSweep(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "json":
		writeJSON(w, http.StatusOK, map[string]any{
			"sweep":           doc,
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

	evByID := make(map[string]techradar.RadarEvidenceItem, len(sw.Evidence))
	for _, ev := range sw.Evidence {
		evByID[ev.ID] = ev
	}

	blipSlug := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("blip")))
	var blipViews []techRadarBlipView
	var plotted []techradar.PlottedBlip
	ringCounts := map[string]int{}
	repoKey := nonEmptyStr(sw.RepoKey, doc.RepoKey)

	for i, draft := range sw.Blips {
		ringCounts[draft.Ring]++
		var cites []techradar.RadarEvidenceItem
		for _, cid := range draft.CiteIDs {
			if ev, found := evByID[cid]; found {
				cites = append(cites, ev)
			}
		}
		if len(cites) == 0 && len(sw.Evidence) > 0 {
			cites = sw.Evidence[:1]
		}
		payloadBytes, _ := json.Marshal(techradar.StoredBlipPayload{
			Signals: draft.Signals,
			History: []techradar.RadarBlipHistoryEntry{{
				SessionID:  doc.SessionID,
				RepoKey:    repoKey,
				Ring:       draft.Ring,
				Movement:   draft.Movement,
				Confidence: draft.Confidence,
				At:         doc.UpdatedAt,
				Note:       draft.Summary,
			}},
			Evidence:    cites,
			VisualProof: sw.VisualProof,
		})
		reposBytes, _ := json.Marshal([]string{repoKey})
		synth := tenant.TechRadarBlip{
			OrgID:           doc.OrgID,
			TechKey:         draft.TechKey,
			ShareID:         doc.ShareID,
			Revision:        doc.SessionRevision,
			Name:            draft.Name,
			Quadrant:        draft.Quadrant,
			Ring:            draft.Ring,
			PreviousRing:    draft.PreviousRing,
			Movement:        draft.Movement,
			Confidence:      draft.Confidence,
			MigratingTo:     draft.MigratingTo,
			VersionHint:     draft.VersionHint,
			Summary:         draft.Summary,
			OwnerEmail:      doc.OwnerEmail,
			Visibility:      doc.Visibility,
			Discoverability: doc.Discoverability,
			LastSessionID:   doc.SessionID,
			LastRepoKey:     repoKey,
			SessionCount:    1,
			RepoCount:       1,
			ReposJSON:       string(reposBytes),
			BlipJSON:        string(payloadBytes),
			UpdatedAt:       doc.UpdatedAt,
		}
		idx := i + 1
		bv := buildTechRadarBlipView(idx, synth, techRadarFilterState{}, isShort, mediaKey)
		bv.Href = r.URL.Path + "?blip=" + url.QueryEscape(draft.TechKey)
		blipViews = append(blipViews, bv)
		plotted = append(plotted, techradar.PlottedBlip{
			Index:        idx,
			TechKey:      draft.TechKey,
			Name:         draft.Name,
			Quadrant:     draft.Quadrant,
			Ring:         draft.Ring,
			PreviousRing: draft.PreviousRing,
			Movement:     draft.Movement,
			Confidence:   draft.Confidence,
			MigratingTo:  draft.MigratingTo,
			SessionCount: 1,
		})
	}

	activeIdx := 0
	if blipSlug != "" {
		for i, bv := range blipViews {
			if bv.TechKey == blipSlug {
				activeIdx = i
				break
			}
		}
	}
	var activeBlip *techRadarBlipView
	activeKey := ""
	if len(blipViews) > 0 {
		activeBlip = &blipViews[activeIdx]
		activeKey = activeBlip.TechKey
	}

	sonarSVG := template.HTML(techradar.RenderSonarRadarSVG(plotted, activeKey))
	quadGroups := groupBlipsByQuadrant(blipViews)
	ringStats := []techRadarRingStat{
		{Key: techradar.RingAdopted, Label: "Adopted", Class: "is-adopted", Count: ringCounts[techradar.RingAdopted]},
		{Key: techradar.RingTesting, Label: "Testing", Class: "is-testing", Count: ringCounts[techradar.RingTesting]},
		{Key: techradar.RingPrototyping, Label: "Prototyping", Class: "is-prototyping", Count: ringCounts[techradar.RingPrototyping]},
		{Key: techradar.RingMigrating, Label: "Migrating", Class: "is-migrating", Count: ringCounts[techradar.RingMigrating]},
		{Key: techradar.RingHold, Label: "Hold", Class: "is-hold", Count: ringCounts[techradar.RingHold]},
	}

	var subbar marketplaceSubbarData
	var org tenant.Org
	planName := ""
	headerSection := ""
	if inSameOrg && sameOrgSub {
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginTechRadar)
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
		headerSection = "plugins"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := techRadarTmpl.Execute(w, map[string]any{
		"SEOHead":        buildPluginDocSEO(w, doc.Visibility, doc.Title, "TechRadar", nonEmptyStr(doc.RepoKey, "Technology radar sweep generated on 23step."), shareURL),
		"Org":            org,
		"PlanName":       planName,
		"Subbar":         subbar,
		"Collab":         collab,
		"ShowSubbar":     inSameOrg && sameOrgSub,
		"InSameOrg":      inSameOrg,
		"IsSingleSweep":  true,
		"SweepDoc":       doc,
		"ShareURL":       shareURL,
		"SessionHref":    tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":   "/app/marketplace/techradar/" + url.PathEscape(doc.SessionID) + "/generate",
		"CanManage":      canManage,
		"Tab":            "radar",
		"View":           "all",
		"TotalBlips":     len(blipViews),
		"RingStats":      ringStats,
		"Migrations":     sw.Migrations,
		"SonarSVG":       sonarSVG,
		"Blips":          blipViews,
		"QuadrantGroups": quadGroups,
		"ActiveBlip":     activeBlip,
		"RawMarkdown":    doc.Markdown,
		"ClientDataJSON": marshalSafeScriptJSON(blipViews),
		"Header":         s.publicPluginHeader(r, headerSection, tenant.PluginTechRadar, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("techradar doc page: %v", err)
	}
}

func (s *Server) patchTechRadarDoc(w http.ResponseWriter, r *http.Request) {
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

	updated, err := s.accounts.SetTechRadarSweepAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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

	s.notifyLive(p.OrgID, "techradar_updated", updated.SessionID)
	shPath := techRadarSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"techradar_url":   baseURL + "/app/marketplace/techradar/" + url.PathEscape(updated.SessionID),
		"share_url":       baseURL + shPath,
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
	})
}

func techRadarSweepAllowsFrame(sweepJSON, runID string, seq int) bool {
	if !contract.ValidRunID(runID) || seq < 1 {
		return false
	}
	var sw techradar.StructuredTechRadarSweep
	if err := json.Unmarshal([]byte(sweepJSON), &sw); err != nil {
		return false
	}
	for _, vp := range sw.VisualProof {
		if vp.RunID == runID && vp.Seq == seq {
			return true
		}
	}
	for _, ev := range sw.Evidence {
		if ev.Kind == "frame" && ev.RunID == runID && ev.Seq == seq {
			return true
		}
	}
	return false
}

func (s *Server) techradarDocThumb(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveTechRadarSweepForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq || !techRadarSweepAllowsFrame(doc.SweepJSON, runID, seq) {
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

func (s *Server) techradarDocFrame(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveTechRadarSweepForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq || !techRadarSweepAllowsFrame(doc.SweepJSON, runID, seq) {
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

func (s *Server) checkTechRadarRequestAllowed(ctx context.Context, p tenant.Principal, ownerEmail string, now time.Time) (bool, string) {
	en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTechRadar, ownerEmail, now)
	if !en {
		return false, reason
	}
	if p.Email != "" && !strings.EqualFold(p.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		if callerEn, callerReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTechRadar, p.Email, now); !callerEn {
			return false, callerReason
		}
	}
	return true, ""
}

func (s *Server) techradarRequestOnDemand(w http.ResponseWriter, r *http.Request) {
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
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginTechRadar)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "TechRadar subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginTechRadar, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginTechRadar, creditMsg)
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
	if allowed, reason := s.checkTechRadarRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertTechRadarSweep(r.Context(), tenant.TechRadarSweep{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.TechRadarStatusQueued,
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
	s.notifyLive(p.OrgID, "techradar_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	go func() {
		time.Sleep(100 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionNow(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginTechRadar, true)
		}
	}()

	targetHref := "/app/marketplace/techradar/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"session_id": sessionID,
			"status":     tenant.TechRadarStatusQueued,
			"url":        targetHref,
			"message":    "TechRadar sonar sweep queued — blips will update automatically.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) techradarGenerateNow(w http.ResponseWriter, r *http.Request) {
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
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginTechRadar, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginTechRadar)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "TechRadar subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginTechRadar, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginTechRadar, creditMsg)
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
	if allowed, reason := s.checkTechRadarRequestAllowed(r.Context(), p, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	wantRev := 0
	if s.mpEngine != nil {
		rev, _, perr := s.mpEngine.DispatchSessionNow(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginTechRadar, true)
		if perr != nil {
			s.fail(w, perr)
			return
		}
		wantRev = rev
	}

	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if doc, gerr := s.accounts.GetTechRadarSweep(r.Context(), p, sessionID); gerr == nil && doc.SessionRevision >= wantRev && (doc.Status == tenant.TechRadarStatusReady || doc.Status == tenant.TechRadarStatusFailed) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	target := "/app/marketplace/techradar/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetTechRadarSweep(r.Context(), p, sessionID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "url": target, "sweep": doc})
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) populateListedSessionsTechRadar(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	trSub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginTechRadar)
	if err != nil || !trSub.Active(now) {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}
	trMap := s.accounts.TechRadarStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTechRadar, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range sessions {
		sid := sessions[i].SessionID
		owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginTechRadar, owner, now)
			ownerCache[owner] = ownerEn
		}
		sessions[i].TechRadarSubscribed = true
		sessions[i].TechRadarEnabled = ownerEn && callerAllowed
		sessions[i].TechRadarHref = "/app/marketplace/techradar/" + url.PathEscape(sid)
		sessions[i].TechRadarGenerateHref = "/app/marketplace/techradar/" + url.PathEscape(sid) + "/generate"
		if doc, found := trMap[sid]; found {
			sessions[i].TechRadarStatus = doc.Status
			sessions[i].TechRadarBlips = doc.BlipsCreated + doc.BlipsMoved + doc.BlipsUpdated
		}
	}
}

var techRadarClientScript = `<script>
(function () {
  var dataEl = document.getElementById("techradar-blips-data");
  var blips = [];
  if (dataEl && dataEl.textContent) {
    try { blips = JSON.parse(dataEl.textContent) || []; } catch (e) { blips = []; }
  }
  var blipByKey = {};
  var evMap = {};
  blips.forEach(function (b) {
    blipByKey[b.tech_key] = b;
    (b.evidence || []).forEach(function (ev) { evMap[ev.id] = ev; });
  });

  function esc(s) {
    return String(s || "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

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

  // Live Sonar Sweep Beam Pause / Resume
  var sweepToggle = document.getElementById("tr-toggle-sweep");
  var sonarStage = document.getElementById("tr-sonar-stage");
  if (sweepToggle && sonarStage) {
    sweepToggle.addEventListener("click", function () {
      var paused = sonarStage.classList.toggle("is-sweep-paused");
      sweepToggle.classList.toggle("is-on", !paused);
      sweepToggle.textContent = paused ? "▶ Resume Sweep" : "⏸ Live Sonar";
    });
  }

  // Copy Markdown & Copy Share Link
  var copyMdBtn = document.getElementById("tr-copy-md");
  if (copyMdBtn) {
    copyMdBtn.addEventListener("click", function () {
      var mdEl = document.getElementById("tr-raw-markdown");
      copyClip(mdEl ? mdEl.value : "", copyMdBtn, "Copied Markdown!");
    });
  }
  document.querySelectorAll(".js-copy-tr-link").forEach(function (btn) {
    btn.addEventListener("click", function () {
      copyClip(btn.getAttribute("data-share-url") || window.location.href, btn, "Copied Link!");
    });
  });

  // Visibility & Discoverability PATCH on Single-Sweep View
  document.querySelectorAll("[data-tr-access]").forEach(function (box) {
    var sid = box.getAttribute("data-tr-access") || "";
    var vSel = box.querySelector(".js-tr-vis");
    var dSel = box.querySelector(".js-tr-disc");
    var note = box.querySelector("[data-tr-access-note]");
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
      fetch("/app/marketplace/techradar/" + encodeURIComponent(sid), {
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

  // Auto-poll when sweep is queued or processing
  if (window.__step23TrPollTimer) {
    clearTimeout(window.__step23TrPollTimer);
    window.__step23TrPollTimer = null;
  }
  var pollEl = document.querySelector("[data-tr-poll-status]");
  if (pollEl) {
    var st = pollEl.getAttribute("data-tr-poll-status");
    if (st === "queued" || st === "processing") {
      window.__step23TrPollTimer = setTimeout(function () {
        if (!pollEl.isConnected) return;
        if (window.__step23SoftNav && typeof window.__step23SoftNav.navigate === "function") {
          window.__step23SoftNav.navigate(window.location.href, {push: false, bypassCache: true});
        } else {
          window.location.reload();
        }
      }, 2200);
    }
  }

  function selectCite(cid) {
    var ev = evMap[cid];
    if (!ev) return;
    document.querySelectorAll("[data-tr-cite]").forEach(function (b) {
      b.classList.toggle("is-selected", b.getAttribute("data-tr-cite") === cid);
    });
    var badgeEl = document.getElementById("tr-ev-badge");
    var titleEl = document.getElementById("tr-ev-title");
    var metaEl = document.getElementById("tr-ev-meta");
    var snipEl = document.getElementById("tr-ev-snippet");
    var linkEl = document.getElementById("tr-ev-link");
    if (badgeEl) badgeEl.textContent = ev.badge || cid;
    if (titleEl) titleEl.textContent = ev.title || "";
    if (metaEl) metaEl.textContent = ev.meta || "";
    if (snipEl) snipEl.textContent = ev.snippet || "";
    if (linkEl && ev.step_href) linkEl.href = ev.step_href;
  }

  function selectBlip(key) {
    var b = blipByKey[key];
    if (!b) return;
    document.querySelectorAll(".tr-blip-node").forEach(function (n) {
      n.classList.toggle("is-selected", n.getAttribute("data-blip-key") === key);
    });
    document.querySelectorAll("[data-blip-row]").forEach(function (r) {
      r.classList.toggle("is-selected", r.getAttribute("data-blip-row") === key);
    });

    var callsign = document.getElementById("tr-dossier-callsign");
    var title = document.getElementById("tr-dossier-title");
    var ringBadge = document.getElementById("tr-dossier-ring");
    var moveBadge = document.getElementById("tr-dossier-move");
    var quadEl = document.getElementById("tr-dossier-quad");
    var confBar = document.getElementById("tr-dossier-conf-fill");
    var confVal = document.getElementById("tr-dossier-conf-val");
    var sessCnt = document.getElementById("tr-dossier-sessions");
    var summary = document.getElementById("tr-dossier-summary");
    var migBox = document.getElementById("tr-dossier-mig");
    var reposBox = document.getElementById("tr-dossier-repos");
    var sigsBox = document.getElementById("tr-dossier-signals");
    var histBox = document.getElementById("tr-dossier-history");
    var citesBox = document.getElementById("tr-dossier-cites");

    if (callsign) callsign.textContent = "BLIP #" + b.index + (b.version_hint ? " · " + b.version_hint : "");
    if (title) title.textContent = b.name;
    if (ringBadge) {
      ringBadge.className = "tr-ring-pill " + (b.ring_class || "is-prototyping");
      ringBadge.textContent = b.ring_title || b.ring;
    }
    if (moveBadge) {
      moveBadge.className = "tr-move-tag " + (b.move_class || "is-steady");
      moveBadge.textContent = b.move_badge || b.movement;
    }
    if (quadEl) quadEl.textContent = b.quadrant_title || b.quadrant;
    if (confBar) confBar.style.width = Math.max(8, Math.min(100, b.confidence || 75)) + "%";
    if (confVal) confVal.textContent = (b.confidence || 75) + "% confidence";
    if (sessCnt) sessCnt.textContent = (b.session_count || 1) + " session sweep(s) · " + ((b.repos || []).length || 1) + " repo(s)";
    if (summary) summary.textContent = b.summary || "";

    if (migBox) {
      var migParts = [];
      if (b.migrating_to) migParts.push("Migrating → <strong>" + esc(b.migrating_to) + "</strong>");
      if (b.migrating_from && b.migrating_from.length) migParts.push("Receiving migration from <strong>" + esc(b.migrating_from.join(", ")) + "</strong>");
      if (migParts.length) {
        migBox.innerHTML = "⇄ " + migParts.join(" · ");
        migBox.hidden = false;
      } else {
        migBox.hidden = true;
      }
    }

    if (reposBox) {
      reposBox.innerHTML = (b.repos || []).map(function (rk) {
        return '<span class="chip chip-repo">' + esc(rk) + '</span>';
      }).join("");
    }

    if (sigsBox) {
      var sigs = b.signals || [];
      sigsBox.innerHTML = sigs.length
        ? sigs.map(function (s) { return "<li>" + esc(s) + "</li>"; }).join("")
        : '<li class="muted">Synthesized from session telemetry</li>';
    }

    if (histBox) {
      var hist = b.history || [];
      histBox.innerHTML = hist.map(function (h) {
        return '<div class="tr-hist-row">' +
          '<span class="tr-ring-dot is-' + esc(h.ring) + '"></span>' +
          '<div><strong>' + esc(String(h.ring || "").toUpperCase()) + '</strong> <span class="muted">(' + esc(h.movement) + ' · ' + (h.confidence || 75) + '%)</span>' +
          '<div class="muted" style="font-size:0.74rem"><a href="/app/sessions/' + encodeURIComponent(h.session_id || "") + '"><code>' + esc(h.session_id || "") + '</code></a>' + (h.repo_key ? ' · ' + esc(h.repo_key) : '') + '</div></div>' +
          '</div>';
      }).join("");
    }

    if (citesBox) {
      var evs = b.evidence || [];
      citesBox.innerHTML = evs.map(function (ev) {
        return '<button type="button" class="lore-cite-pill is-r1" data-tr-cite="' + esc(ev.id) + '">✦ ' + esc(ev.badge) + '</button>';
      }).join(" ");
      citesBox.querySelectorAll("[data-tr-cite]").forEach(function (btn) {
        btn.addEventListener("click", function () { selectCite(btn.getAttribute("data-tr-cite")); });
      });
      if (evs.length) selectCite(evs[0].id);
    }
  }

  document.querySelectorAll(".tr-blip-node").forEach(function (node) {
    node.addEventListener("click", function () {
      selectBlip(node.getAttribute("data-blip-key"));
    });
    node.addEventListener("keydown", function (e) {
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        selectBlip(node.getAttribute("data-blip-key"));
      }
    });
  });

  document.querySelectorAll("[data-blip-row]").forEach(function (row) {
    row.addEventListener("click", function (e) {
      if (e.target && e.target.closest("a")) return;
      selectBlip(row.getAttribute("data-blip-row"));
    });
  });

  document.querySelectorAll("[data-tr-cite]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      selectCite(btn.getAttribute("data-tr-cite"));
    });
  });

  // Instant Sonar Scope Search ("/") — dims non-matching blips on SVG and filters matrix rows
  var searchIn = document.getElementById("tr-radar-search");
  if (searchIn) {
    searchIn.addEventListener("input", function () {
      var q = searchIn.value.trim().toLowerCase();
      document.querySelectorAll("[data-blip-row]").forEach(function (row) {
        var hay = (row.getAttribute("data-search-text") || "").toLowerCase();
        var match = !q || hay.indexOf(q) !== -1;
        row.hidden = !match;
        var key = row.getAttribute("data-blip-row");
        var svgNode = document.querySelector('.tr-blip-node[data-blip-key="' + key + '"]');
        if (svgNode) svgNode.classList.toggle("is-dimmed", !match);
      });
    });
  }

  if (window.__step23TrKeyHandler) {
    document.removeEventListener("keydown", window.__step23TrKeyHandler);
  }
  window.__step23TrKeyHandler = function (ev) {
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
  document.addEventListener("keydown", window.__step23TrKeyHandler);

  var dossierRoot = document.getElementById("tr-dossier-root");
  if (dossierRoot && dossierRoot.getAttribute("data-init-blip")) {
    selectBlip(dossierRoot.getAttribute("data-init-blip"));
  }
})();
</script>`

var techRadarTmpl = template.Must(template.New("techradar_home").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{if .IsSingleSweep}}{{.SweepDoc.Title}} · TechRadar{{else}}TechRadar · Living Company Sonar Radar{{end}}</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack"{{if .IsSingleSweep}} data-tr-poll-status="{{.SweepDoc.Status}}"{{end}}>
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card tr-hero">
  <div class="lore-hero-top">
    <div>
      {{if .IsSingleSweep}}
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/techradar">← Full Company Sonar Radar</a> · {{else}}<span>📡 23step TechRadar · </span>{{end}}<code>{{.SweepDoc.SessionID}}</code> · revision r{{.SweepDoc.SessionRevision}}</p>
      {{end}}
      <div class="lore-title-row">
        <span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span>
        <h1>{{if .IsSingleSweep}}{{.SweepDoc.Title}}{{else}}{{if .Org.Name}}{{.Org.Name}}{{else}}Company{{end}} · TechRadar Sonar{{end}}</h1>
        <span class="chip tr-chip-sonar">{{.TotalBlips}} technologies tracked</span>
        {{if gt (len .Migrations) 0}}<span class="chip tr-chip-mig">⇄ {{len .Migrations}} active migration(s)</span>{{end}}
      </div>
      <p class="muted" style="margin:4px 0 0;font-size:0.86rem">
        {{if .IsSingleSweep}}
          {{if .SweepDoc.Summary}}{{.SweepDoc.Summary}}{{else}}Technology adoption, testing, prototyping, and migration signals swept from this coding session.{{end}}
        {{else}}
          Living sonar radar continuously building on completed coding sessions to map what your company has adopted, is testing, prototyping, migrating, or holding—built by 23step.
        {{end}}
      </p>
    </div>

    <div class="row lore-hero-actions">
      {{if not .IsSingleSweep}}
      <div class="seg" role="group" aria-label="TechRadar workspace mode">
        <a class="seg-btn{{if eq .Tab "radar"}} is-on{{end}}" href="{{.Filter.WithTab "radar"}}" title="Sonar Radar — Explore your living company technology radar across Adopt, Trial, Assess, Migrating, and Hold rings" data-plugin-tip="Sonar Radar — Explore your living company technology radar across Adopt, Trial, Assess, Migrating, and Hold rings">Sonar Radar</a>
        <a class="seg-btn{{if eq .Tab "sweeps"}} is-on{{end}}" href="{{.Filter.WithTab "sweeps"}}" title="Session Sweeps — Inspect individual coding sessions swept onto your company TechRadar" data-plugin-tip="Session Sweeps — Inspect individual coding sessions swept onto your company TechRadar">Session Sweeps ({{len .SweepItems}})</a>
      </div>
      <div class="seg" role="group" aria-label="Radar scope">
        <a class="seg-btn{{if eq .View "all"}} is-on{{end}}" href="{{.Filter.WithView "all"}}">All</a>
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
      {{else}}
        {{if .CanManage}}
        <div class="session-access-controls" data-tr-access="{{.SweepDoc.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="TechRadar link access (Visibility)">
            <span class="ctrl-label">Visibility</span>
            <select class="js-tr-vis" aria-label="TechRadar visibility">
              <option value="private"{{if eq .SweepDoc.Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .SweepDoc.Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .SweepDoc.Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .SweepDoc.Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .SweepDoc.Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm" title="TechRadar feed discoverability">
            <span class="ctrl-label">Listed in</span>
            <select class="js-tr-disc" aria-label="TechRadar discoverability">
              <option value="hidden"{{if eq .SweepDoc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .SweepDoc.Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .SweepDoc.Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .SweepDoc.Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-tr-access-note hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-sm js-copy-tr-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable TechRadar sweep URL" data-plugin-tip="Copy Link — Copy shareable TechRadar sweep URL">Copy Link</button>
        {{if .InSameOrg}}
        <form method="POST" action="{{.GenerateHref}}" style="display:inline">
          <button type="submit" class="ghost btn btn-sm" title="Re-sweep — Re-extract technology blips and migration signals from this session" data-plugin-tip="Re-sweep — Re-extract technology blips and migration signals from this session">↻ Re-sweep</button>
        </form>
        <a class="btn btn-sm" href="{{.SessionHref}}" title="Open Session — Open the source 23step session runs and timeline" data-plugin-tip="Open Session — Open the source 23step session runs and timeline">Open Session →</a>
        {{end}}
      {{end}}
      <button type="button" id="tr-toggle-sweep" class="ghost btn btn-sm is-on" title="Live Sonar — Pause or resume the animated sonar sweep beam" data-plugin-tip="Live Sonar — Pause or resume the animated sonar sweep beam">⏸ Live Sonar</button>
      <button type="button" id="tr-copy-md" class="ghost btn btn-sm" title="Copy Markdown — Copy TechRadar technology blips and migration summary as Markdown" data-plugin-tip="Copy Markdown — Copy TechRadar technology blips and migration summary as Markdown">Copy Markdown</button>
    </div>
  </div>

  <!-- Ring Telemetry & Filter Strip -->
  <div class="tr-ring-strip">
    {{if not .IsSingleSweep}}
      <a class="tr-ring-chip{{if eq .ActiveRing ""}} is-active{{end}}" href="{{.Filter.WithRing "all"}}">All Rings <strong>{{.TotalBlips}}</strong></a>
      {{range .RingStats}}
        <a class="tr-ring-chip {{.Class}}{{if .Active}} is-active{{end}}" href="{{.Href}}">
          <span class="tr-ring-dot {{.Class}}"></span>{{.Label}} <strong>{{.Count}}</strong>
        </a>
      {{end}}
    {{else}}
      {{range .RingStats}}
        <span class="tr-ring-chip {{.Class}}"><span class="tr-ring-dot {{.Class}}"></span>{{.Label}} <strong>{{.Count}}</strong></span>
      {{end}}
    {{end}}
  </div>

  {{if and (not .IsSingleSweep) .RepoKeys}}
  <div class="lore-repo-strip">
    <span class="muted" style="font-size:0.75rem;font-weight:600">Repositories:</span>
    <a class="chip{{if eq .ActiveRepo ""}} is-selected-repo{{end}}" href="{{.Filter.WithRepo ""}}">All repos ({{len .RepoKeys}})</a>
    {{range .RepoKeys}}
      <a class="chip{{if eq . $.ActiveRepo}} is-selected-repo{{end}}" href="{{$.Filter.WithRepo .}}">{{.}}</a>
    {{end}}
  </div>
  {{end}}
</section>

{{if .Migrations}}
<section class="card tr-migrations-banner">
  <div class="tr-mig-kicker">⇄ Active Technology Migrations Detected</div>
  <div class="tr-mig-grid">
    {{range .Migrations}}
    <div class="tr-mig-card">
      <div class="tr-mig-pair">
        <span class="tr-ring-pill is-migrating">{{.FromName}}</span>
        <span class="tr-mig-arrow">⇢</span>
        <span class="tr-ring-pill is-adopted">{{.ToName}}</span>
        {{if .Stage}}<span class="chip">{{.Stage}}</span>{{end}}
      </div>
      <p class="muted" style="margin:4px 0 0;font-size:0.8rem">{{.Summary}}</p>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if .Candidates}}
<section class="card mp-candidates-card">
  <div class="mp-candidates-head">
    <strong>Completed sessions ready to sweep into TechRadar</strong>
    <span class="muted">Ping additional repositories and sessions into your living company technology sonar</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/techradar/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs" type="submit" title="TechRadar — Sweep languages, frameworks, tools, and migrations from this session onto your living technology sonar" data-plugin-tip="TechRadar — Sweep languages, frameworks, tools, and migrations from this session onto your living technology sonar">📡 Sweep into Radar</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if and .IsSingleSweep (ne .SweepDoc.Status "ready")}}
<section class="card empty">
  {{if eq .SweepDoc.Status "failed"}}
    <h2>TechRadar sweep failed</h2>
    <p class="muted">{{.SweepDoc.ErrorMessage}}</p>
  {{else}}
    <h2>Sweeping session telemetry onto Sonar Radar…</h2>
    <p class="muted">Extracting languages, frameworks, infrastructure, test runners, and migration signals. This page refreshes automatically.</p>
  {{end}}
</section>
{{else if eq .Tab "sweeps"}}
  {{if not .SweepItems}}
  <section class="card empty">
    <h2>No sessions swept into TechRadar yet</h2>
    <p class="muted">Completed sessions sweep automatically based on your trigger mode, or click <strong>📡 Sweep into Radar</strong> above.</p>
  </section>
  {{else}}
  <ul class="mp-lastlook-list">
    {{range .SweepItems}}
    <li class="card mp-lastlook-card">
      <div class="mp-lastlook-card-head">
        <div>
          <div class="mp-lastlook-badges">
            <span class="lastlook-verdict-pill {{if eq .Status "ready"}}is-safe{{else if eq .Status "failed"}}is-blocked{{else}}is-pending{{end}}">{{if eq .Status "ready"}}+{{.BlipsCreated}} new · {{.BlipsMoved}} moved · {{.BlipsUpdated}} reinforced{{else if eq .Status "failed"}}Sweep failed{{else}}⟳ Sweeping…{{end}}</span>
            {{if gt .MigrationsCount 0}}<span class="chip tr-chip-mig">⇄ {{.MigrationsCount}} migration(s)</span>{{end}}
            {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
            <span class="chip">r{{.SessionRevision}} · {{.RunCount}} run(s) · {{.StepCount}} steps</span>
            <span class="chip chip-vis chip-vis-{{.Visibility}}">{{.Visibility}}</span>
          </div>
          <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
        </div>
        <div class="row lastlook-card-actions">
          <button type="button" class="ghost btn btn-xs js-copy-tr-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable TechRadar sweep URL" data-plugin-tip="Copy Link — Copy shareable TechRadar sweep URL">Copy Link</button>
          <a class="btn btn-xs" href="{{.Href}}" title="TechRadar Sweep — Open technology blips and migration signals extracted from this session" data-plugin-tip="TechRadar Sweep — Open technology blips and migration signals extracted from this session">Open Sonar Sweep →</a>
          <a class="ghost btn btn-xs" href="{{.SessionHref}}" title="Source Session — Open recorded 23step session runs and timeline" data-plugin-tip="Source Session — Open recorded 23step session runs and timeline">Session</a>
        </div>
      </div>
      {{if .Summary}}<p class="mp-lastlook-tldr">{{.Summary}}</p>{{end}}
      <p class="muted mp-lastlook-meta"><code>{{.SessionID}}</code> · {{.OwnerEmail}} · {{.UpdatedDisplay}}</p>
    </li>
    {{end}}
  </ul>
  {{end}}
{{else if not .ActiveBlip}}
  <section class="card empty">
    <h2>No technology blips on your radar yet</h2>
    <p class="muted">As coding sessions finish across your repositories, TechRadar automatically pings languages, data stores, cloud platforms, and testing tools onto your company sonar.</p>
  </section>
{{else}}
  <div class="tr-workspace-grid">
    <!-- Left / Center: Interactive Sonar Scope + Quadrant Blip Matrix -->
    <div class="stack">
      <section class="card tr-sonar-card" id="tr-sonar-stage">
        <div class="tr-sonar-toolbar">
          <input type="search" id="tr-radar-search" class="lore-search-input tr-search-input" placeholder="Filter radar blips, repos, or migrations… (/)" autocomplete="off">
          {{if not .IsSingleSweep}}
          <div class="seg" role="group" aria-label="Quadrant filter">
            <a class="seg-btn{{if eq .ActiveQuadrant ""}} is-on{{end}}" href="{{.Filter.WithQuadrant "all"}}">All Sectors</a>
            <a class="seg-btn{{if eq .ActiveQuadrant "languages_frameworks"}} is-on{{end}}" href="{{.Filter.WithQuadrant "languages_frameworks"}}">Languages</a>
            <a class="seg-btn{{if eq .ActiveQuadrant "data_storage"}} is-on{{end}}" href="{{.Filter.WithQuadrant "data_storage"}}">Data</a>
            <a class="seg-btn{{if eq .ActiveQuadrant "platforms_infra"}} is-on{{end}}" href="{{.Filter.WithQuadrant "platforms_infra"}}">Platforms</a>
            <a class="seg-btn{{if eq .ActiveQuadrant "tools_testing"}} is-on{{end}}" href="{{.Filter.WithQuadrant "tools_testing"}}">Testing</a>
          </div>
          {{end}}
        </div>

        <div class="tr-sonar-canvas-wrap">
          {{.SonarSVG}}
        </div>

        <div class="tr-sonar-legend">
          <span><strong>▲</strong> Newly pinged</span>
          <span><strong>◈</strong> Promoted inward</span>
          <span><strong>●</strong> Steady across sessions</span>
          <span><strong>⇢</strong> Active migration vector</span>
        </div>
      </section>

      <!-- Quadrant Blip Roster -->
      <section class="tr-quadrants-grid">
        {{range .QuadrantGroups}}
        <div class="card tr-quad-card">
          <div class="tr-quad-head">
            <h3>{{.Title}}</h3>
            <span class="badge">{{len .Items}}</span>
          </div>
          <div class="tr-blip-table">
            {{range .Items}}
            <div class="tr-blip-row{{if eq .TechKey $.ActiveBlip.TechKey}} is-selected{{end}}" data-blip-row="{{.TechKey}}" data-search-text="{{.Name}} {{.TechKey}} {{.RingTitle}} {{.QuadrantTitle}} {{.Summary}} {{.MigratingTo}}">
              <div class="tr-blip-row-main">
                <span class="tr-blip-num">{{.Index}}</span>
                <strong>{{.Name}}</strong>
                {{if .VersionHint}}<code class="tr-ver-tag">{{.VersionHint}}</code>{{end}}
                {{if .MigratingTo}}<span class="tr-mig-inline">→ {{.MigratingTo}}</span>{{end}}
              </div>
              <div class="tr-blip-row-badges">
                <span class="tr-move-tag {{.MoveClass}}">{{.MoveBadge}}</span>
                <span class="tr-ring-pill {{.RingClass}}">{{.RingTitle}}</span>
                <span class="muted" style="font-size:0.74rem">{{.SessionCount}}x</span>
              </div>
            </div>
            {{end}}
          </div>
        </div>
        {{end}}
      </section>
    </div>

    <!-- Right Rail: Sonar Target Dossier + Step Evidence Inspector -->
    <aside class="tr-dossier-rail" id="tr-dossier-root" data-init-blip="{{.ActiveBlip.TechKey}}">
      <section class="card tr-dossier-card">
        <div class="tr-dossier-kicker">
          <span id="tr-dossier-callsign">BLIP #{{.ActiveBlip.Index}}{{if .ActiveBlip.VersionHint}} · {{.ActiveBlip.VersionHint}}{{end}}</span>
          <span class="tr-move-tag {{.ActiveBlip.MoveClass}}" id="tr-dossier-move">{{.ActiveBlip.MoveBadge}}</span>
        </div>
        <div class="tr-dossier-head">
          <h2 id="tr-dossier-title">{{.ActiveBlip.Name}}</h2>
          <span class="tr-ring-pill {{.ActiveBlip.RingClass}}" id="tr-dossier-ring">{{.ActiveBlip.RingTitle}}</span>
        </div>
        <p class="muted" id="tr-dossier-quad" style="margin:2px 0 8px;font-size:0.8rem">{{.ActiveBlip.QuadrantTitle}}</p>

        <div class="tr-conf-meter">
          <div class="tr-conf-track"><div class="tr-conf-fill" id="tr-dossier-conf-fill" style="width:{{.ActiveBlip.Confidence}}%"></div></div>
          <div class="tr-conf-meta">
            <span id="tr-dossier-conf-val">{{.ActiveBlip.Confidence}}% confidence</span>
            <span id="tr-dossier-sessions">{{.ActiveBlip.SessionCount}} session sweep(s) · {{len .ActiveBlip.Repos}} repo(s)</span>
          </div>
        </div>

        <div class="tr-mig-alert" id="tr-dossier-mig" {{if and (not .ActiveBlip.MigratingTo) (not .ActiveBlip.MigratingFrom)}}hidden{{end}}>
          {{if .ActiveBlip.MigratingTo}}⇄ Migrating → <strong>{{.ActiveBlip.MigratingTo}}</strong>{{end}}
        </div>

        <p class="tr-dossier-summary" id="tr-dossier-summary">{{.ActiveBlip.Summary}}</p>

        <div class="lore-rail-kicker" style="margin-top:10px">Repositories</div>
        <div class="chips" id="tr-dossier-repos">
          {{range .ActiveBlip.Repos}}<span class="chip chip-repo">{{.}}</span>{{end}}
        </div>

        <div class="lore-rail-kicker" style="margin-top:12px">Observed Telemetry Signals</div>
        <ul class="lore-bullets tr-sig-list" id="tr-dossier-signals">
          {{range .ActiveBlip.Signals}}<li>{{.}}</li>{{end}}
        </ul>

        <div class="lore-rail-kicker" style="margin-top:12px">Radar Ring Trajectory</div>
        <div class="tr-history-list" id="tr-dossier-history">
          {{range .ActiveBlip.History}}
          <div class="tr-hist-row">
            <span class="tr-ring-dot is-{{.Ring}}"></span>
            <div>
              <strong>{{.Ring}}</strong> <span class="muted">({{.Movement}} · {{.Confidence}}%)</span>
              <div class="muted" style="font-size:0.74rem"><a href="/app/sessions/{{.SessionID}}"><code>{{.SessionID}}</code></a>{{if .RepoKey}} · {{.RepoKey}}{{end}}</div>
            </div>
          </div>
          {{end}}
        </div>

        <div class="lore-rail-kicker" style="margin-top:12px">Grounded Citations</div>
        <div class="chips" id="tr-dossier-cites">
          {{range .ActiveBlip.Evidence}}
            <button type="button" class="lore-cite-pill is-r1" data-tr-cite="{{.ID}}">✦ {{.Badge}}</button>
          {{end}}
        </div>
      </section>

      <section class="card lore-rail-card lore-evidence-box">
        <div class="lore-rail-kicker">
          <span style="color:#34d399">📡 Sonar Step Evidence</span>
          <code id="tr-ev-badge">step</code>
        </div>
        <div class="lore-ev-title" id="tr-ev-title">Select a citation pill</div>
        <div class="lore-ev-meta" id="tr-ev-meta">Inspect the exact file diff, manifest edit, or shell command behind this radar blip.</div>
        <pre class="lore-ev-pre" id="tr-ev-snippet"></pre>
        <div class="row" style="justify-content:flex-end;margin-top:8px">
          <a id="tr-ev-link" class="btn btn-xs" href="{{.ActiveBlip.SessionHref}}">Open in 23step →</a>
        </div>
      </section>
    </aside>
  </div>
  `+pluginCollabSectionPartial+`
  <textarea id="tr-raw-markdown" hidden readonly>{{.RawMarkdown}}</textarea>
{{end}}

<script id="techradar-blips-data" type="application/json">{{.ClientDataJSON}}</script>
</main>
`+marketplaceModalScript+techRadarClientScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var techRadarSettingsTmpl = template.Must(template.New("techradar_settings").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>TechRadar Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/techradar">← Back to TechRadar Sonar</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>TechRadar Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure when TechRadar sweeps completed coding sessions to update your company's living technology sonar across Adopted, Testing, Prototyping, Migrating, and Hold rings.</p>
</section>

<section class="card stack-sm" id="techradar-trigger-settings">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/techradar/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto</strong>
          <span>Automatically sweep substantive completed sessions onto your living company TechRadar.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "push_or_pr"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="push_or_pr"{{if eq .Sub.TriggerMode "push_or_pr"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Push or Pull Request only</strong>
          <span>Only sweep sessions when commits are pushed or pull requests are opened/merged.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "on_demand"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="on_demand"{{if eq .Sub.TriggerMode "on_demand"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>On-demand only</strong>
          <span>Sweep sessions only when explicitly triggered via <strong>📡 Sweep into Radar</strong>.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "all_sessions"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="all_sessions"{{if eq .Sub.TriggerMode "all_sessions"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>All sessions</strong>
          <span>Sweep every completed session across your organization's repositories.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save trigger mode</button></div>
  </form>
  {{else}}
  <p class="muted">Trigger mode is currently set to <strong>{{.TriggerModeLabel}}</strong>. Only an organization admin can change the organization-wide trigger mode.</p>
  {{end}}
</section>

<section class="card stack-sm" id="techradar-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    <span class="muted" style="font-size:0.8rem">Hierarchical rules (Org → Team → Squad)</span>
  </div>
  <div class="mp-scope-row">
    <div>
      <strong>Organization-wide TechRadar</strong>
      <p class="muted" style="margin:2px 0 0;font-size:0.82rem">Master switch for {{.Org.Name}} without canceling your subscription.</p>
    </div>
    {{if .CanManageOrg}}
    <form method="POST" action="/app/marketplace/plugins/techradar/settings">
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
    <form method="POST" action="/app/marketplace/plugins/techradar/settings">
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
    <form method="POST" action="/app/marketplace/plugins/techradar/settings">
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
