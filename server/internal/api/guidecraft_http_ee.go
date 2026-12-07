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
	"github.com/23Step/23step/server/ee/guidecraft"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

func guidecraftVerdictClass(verdict, status string) string {
	if status != tenant.GuideCraftStatusReady {
		if status == tenant.GuideCraftStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case "publish ready":
		return "is-safe"
	case "cli / api runbook":
		return "is-review"
	case "internal walkthrough":
		return "is-warn"
	default:
		return "is-review"
	}
}

func guidecraftScoreClass(score int, status string) string {
	if status != tenant.GuideCraftStatusReady {
		return "is-pending"
	}
	switch {
	case score >= 88:
		return "is-safe"
	case score >= 70:
		return "is-review"
	case score >= 50:
		return "is-warn"
	default:
		return "is-blocked"
	}
}

func guidecraftSharePath(doc tenant.GuideCraftDocument) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/g/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/guidecraft/" + url.PathEscape(doc.SessionID)
}

func rewriteGuideCraftVisualURLs(doc tenant.GuideCraftDocument, sg *guidecraft.StructuredGuide) {
	if sg == nil || len(sg.Steps) == 0 {
		return
	}
	key := strings.TrimSpace(doc.ShareID)
	prefix := "/g/"
	if key == "" {
		key = url.PathEscape(doc.SessionID)
		prefix = "/app/marketplace/guidecraft/"
	}
	for i := range sg.Steps {
		st := &sg.Steps[i]
		if !contract.ValidRunID(st.RunID) || st.Seq < 1 {
			continue
		}
		bq := extractBranchQuery(st.ThumbPath)
		if bq == "" && st.BranchID != "" && st.BranchID != "main" {
			bq = "?branch=" + url.QueryEscape(contract.NormalizeBranch(st.BranchID))
		}
		baseThumb := fmt.Sprintf("%s%s/thumb/%s/%d%s", prefix, key, st.RunID, st.Seq, bq)
		baseFull := fmt.Sprintf("%s%s/frames/%s/%d%s", prefix, key, st.RunID, st.Seq, bq)
		st.ThumbPath = baseThumb
		st.FullPath = baseFull
		st.RedactedThumb = appendQueryFlag(baseThumb, "redacted=1")
		st.RedactedFull = appendQueryFlag(baseFull, "redacted=1")
	}
}

func guidecraftDocFrameBoxes(sectionsJSON, runID string, seq int) ([]auditplugins.NormalizedBox, bool) {
	if !contract.ValidRunID(runID) || seq < 1 {
		return nil, false
	}
	var sg guidecraft.StructuredGuide
	if err := json.Unmarshal([]byte(sectionsJSON), &sg); err != nil {
		return nil, false
	}
	for _, st := range sg.Steps {
		if st.RunID == runID && st.Seq == seq {
			boxes := st.PIIBoxes
			if len(boxes) == 0 {
				boxes = []auditplugins.NormalizedBox{{X: 0.91, Y: 0.005, W: 0.085, H: 0.068, Tag: "Account chrome"}}
			}
			return boxes, true
		}
	}
	return nil, false
}

type guidecraftFeedItem struct {
	tenant.GuideCraftDocument
	Href           string
	ShareHref      string
	ShareURL       string
	EmbedHref      string
	SessionHref    string
	VerdictClass   string
	ScoreClass     string
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
}

func (s *Server) guidecraftFeedPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/guidecraft")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginGuideCraft)
	plugSub, hasSub := subMap[tenant.PluginGuideCraft]
	if !hasSub || !plugSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to GuideCraft in Session Marketplace to access this plugin")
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
	visibility := normalizeStepVisibilityFilter(q.Get("visibility"))
	discoverability := normalizeStepDiscoverabilityFilter(q.Get("discoverability"))
	isJSON := wantsJSON(r)
	wantCandidates := view == "mine" && query == "" && visibility == "" && discoverability == "" && author == ""

	var docs []tenant.GuideCraftDocument
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, tenant.PluginGuideCraft, wantCandidates, !isJSON, func() error {
		var lerr error
		docs, lerr = s.accounts.ListGuideCraftDocuments(r.Context(), p, tenant.GuideCraftFilter{
			View:            view,
			Query:           query,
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

	items := make([]guidecraftFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for _, d := range docs {
		docSessionSet[d.SessionID] = true
		shPath := guidecraftSharePath(d)
		items = append(items, guidecraftFeedItem{
			GuideCraftDocument: d,
			Href:               "/app/marketplace/guidecraft/" + url.PathEscape(d.SessionID),
			ShareHref:          shPath,
			ShareURL:           baseURL + shPath,
			EmbedHref:          shPath + ".embed.html",
			SessionHref:        tenant.SessionHrefForID(d.SessionID),
			VerdictClass:       guidecraftVerdictClass(d.Verdict, d.Status),
			ScoreClass:         guidecraftScoreClass(d.ReadinessScore, d.Status),
			RepoDisplay:        formatRepoBranch(d.GitRepo, d.GitBranch),
			UpdatedDisplay:     formatShortDate(d.UpdatedAt),
			CanManage:          callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
		})
	}

	var candidates []unreviewedSessionCandidate
	if wantCandidates {
		candidates = buildUnreviewedCandidates(extras.sessionGroups, docSessionSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"plugin_id":       tenant.PluginGuideCraft,
			"subscription":    plugSub,
			"view":            view,
			"visibility":      visibility,
			"discoverability": discoverability,
			"documents":       docs,
			"candidates":      candidates,
		})
		return
	}

	authors := extras.authors
	filter := auditFilterState{
		PluginID:        tenant.PluginGuideCraft,
		View:            view,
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
	if err := guidecraftFeedTmpl.Execute(w, map[string]any{
		"Org":             org,
		"PlanName":        s.effectivePlan(org).Name,
		"Subbar":          subbar,
		"View":            view,
		"Query":           query,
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
		log.Printf("guidecraft feed page: %v", err)
	}
}

func (s *Server) guidecraftSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/guidecraft/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "guidecraft_settings")
	plugSub, hasSub := subMap[tenant.PluginGuideCraft]
	if !hasSub || !plugSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to GuideCraft in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginGuideCraft, plugSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginGuideCraft, p.Email, now)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"plugin_id":        tenant.PluginGuideCraft,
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

	meta := auditPluginMeta{
		ID:            tenant.PluginGuideCraft,
		Name:          "GuideCraft",
		Icon:          "🧭",
		SharePrefix:   "/g/",
		SingularTitle: "GuideCraft Product Guide",
		PluralTitle:   "GuideCraft Product Guides",
		ActionVerb:    "Craft guide",
	}
	org, _ := s.accounts.Org(r.Context(), p.OrgID)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := auditSettingsTmpl.Execute(w, map[string]any{
		"Meta":             meta,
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
		log.Printf("guidecraft settings page: %v", err)
	}
}

func (s *Server) resolveGuideCraftDocumentForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.GuideCraftDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetGuideCraftDocument(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginGuideCraft)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to GuideCraft in Session Marketplace")
				}
				return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This GuideCraft guide is not shared with you")
			}
			return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicGuideCraftDocument(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginGuideCraft); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This GuideCraft guide is not shared with you")
			}
			return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this GuideCraft guide")
			return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginGuideCraft)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to GuideCraft in Session Marketplace")
		}
		return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.GuideCraftDocExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This GuideCraft guide is not shared with you")
		}
		return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, tenant.PluginGuideCraft, id, now); lazyOK {
		if got, gerr := s.accounts.GetGuideCraftDocument(r.Context(), p, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, tenant.PluginGuideCraft, quotaMsg)
		return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.GuideCraftDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) guidecraftDocPage(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.PathValue("id"))
	format := "html"
	id := raw
	switch {
	case strings.HasSuffix(raw, ".embed.html"):
		format = "embed"
		id = strings.TrimSuffix(raw, ".embed.html")
	case strings.HasSuffix(raw, ".json"):
		format = "json"
		id = strings.TrimSuffix(raw, ".json")
	case strings.HasSuffix(raw, ".md"):
		format = "md"
		id = strings.TrimSuffix(raw, ".md")
	case wantsJSON(r):
		format = "json"
	}

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveGuideCraftDocumentForRead(w, r, id, format == "html" || format == "embed")
	if !ok {
		return
	}

	var sg guidecraft.StructuredGuide
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sg)
	rewriteGuideCraftVisualURLs(doc, &sg)

	baseURL := strings.TrimRight(s.base(r), "/")
	shPath := guidecraftSharePath(doc)
	shareURL := baseURL + shPath
	enforcedRedaction := doc.Visibility != contract.VisPrivate

	snapStub := marketplace.SessionSnapshotV1{
		SessionID: doc.SessionID,
		Title:     doc.Title,
		GitRepo:   doc.GitRepo,
		GitBranch: doc.GitBranch,
	}
	renderedMD := doc.Markdown
	if len(sg.Steps) > 0 {
		renderedMD = guidecraft.RenderMarkdown(sg, snapStub)
	}
	renderedEmbed := doc.EmbedHTML
	if len(sg.Steps) > 0 {
		renderedEmbed = guidecraft.RenderEmbedHTML(sg, snapStub, baseURL)
	}

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}
	collab, hyd := s.collabForGuideCraft(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "embed":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", accountPageCSP())
		_, _ = io.WriteString(w, renderedEmbed)
		return
	case "json":
		if !inSameOrg {
			pubSG := sg
			pubSG.ImplementationLinks = nil
			pubSG.RunMatrix = nil
			for i := range pubSG.Steps {
				pubSG.Steps[i].InternalNote = ""
				pubSG.Steps[i].RawURL = ""
				pubSG.Steps[i].CommandSnippet = ""
				pubSG.Steps[i].StepHref = ""
				pubSG.Steps[i].PIIBoxes = nil
				pubSG.Steps[i].PIIStatus = ""
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"share_id":           doc.ShareID,
				"title":              doc.Title,
				"structured":         pubSG,
				"markdown":           renderedMD,
				"embed_html":         renderedEmbed,
				"share_url":          shareURL,
				"embed_url":          shareURL + ".embed.html",
				"enforced_redaction": true,
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"document":           doc,
			"structured":         sg,
			"markdown":           renderedMD,
			"embed_html":         renderedEmbed,
			"share_url":          shareURL,
			"embed_url":          shareURL + ".embed.html",
			"can_manage":         canManage,
			"enforced_redaction": enforcedRedaction,
			"tasks":              hyd.Tasks,
			"open_task_count":    hyd.OpenTaskCount,
			"done_task_count":    hyd.DoneTaskCount,
			"comments":           hyd.Comments,
		})
		return
	case "md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, renderedMD)
		return
	}

	flowSVG := template.HTML(guidecraft.RenderFlowSVG(sg.Flow))
	hasVisualSteps := false
	for _, st := range sg.Steps {
		if st.ThumbPath != "" {
			hasVisualSteps = true
			break
		}
	}

	var subbar marketplaceSubbarData
	var org tenant.Org
	planName := ""
	headerSection := ""
	if inSameOrg && sameOrgSub {
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginGuideCraft)
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
		headerSection = "plugins"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := guidecraftDocTmpl.Execute(w, map[string]any{
		"SEOHead":           buildPluginDocSEO(w, doc.Visibility, doc.Title, "GuideCraft", doc.Verdict, shareURL),
		"Org":               org,
		"PlanName":          planName,
		"ShowSubbar":        inSameOrg && sameOrgSub,
		"InSameOrg":         inSameOrg,
		"CanManage":         canManage,
		"EnforcedRedaction": enforcedRedaction,
		"HasVisualSteps":    hasVisualSteps,
		"Subbar":            subbar,
		"Collab":            collab,
		"Doc":               doc,
		"SG":                sg,
		"FlowSVG":           flowSVG,
		"RenderedMarkdown":  renderedMD,
		"RenderedEmbedHTML": renderedEmbed,
		"VerdictClass":      guidecraftVerdictClass(doc.Verdict, doc.Status),
		"ScoreClass":        guidecraftScoreClass(doc.ReadinessScore, doc.Status),
		"RepoDisplay":       formatRepoBranch(doc.GitRepo, doc.GitBranch),
		"ShareURL":          shareURL,
		"MarkdownHref":      shPath + ".md",
		"EmbedHref":         shPath + ".embed.html",
		"SessionHref":       tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":      "/app/marketplace/guidecraft/" + url.PathEscape(doc.SessionID) + "/generate",
		"PatchHref":         "/app/marketplace/guidecraft/" + url.PathEscape(doc.SessionID),
		"Header":            s.publicPluginHeader(r, headerSection, tenant.PluginGuideCraft, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("guidecraft doc page: %v", err)
	}
}

func (s *Server) ensureGuideCraftRedactionsBaked(ctx context.Context, doc *tenant.GuideCraftDocument) {
	if s == nil || s.store == nil || doc == nil {
		return
	}
	var sg guidecraft.StructuredGuide
	if err := json.Unmarshal([]byte(doc.SectionsJSON), &sg); err != nil || len(sg.Steps) == 0 {
		return
	}
	var redMap map[string]string
	_ = json.Unmarshal([]byte(doc.RedactedFramesJSON), &redMap)
	if redMap == nil {
		redMap = map[string]string{}
	}
	changed := false
	for _, st := range sg.Steps {
		if st.RunID == "" || st.Seq < 1 {
			continue
		}
		refKey := auditplugins.FrameRefKey(st.RunID, st.BranchID, st.Seq)
		if existingKey := redMap[refKey]; existingKey != "" {
			if b, err := s.store.GetBytes(ctx, existingKey); err == nil && len(b) > 0 {
				continue
			}
		}
		rawBytes, _, err := s.ensureFrameThumb(ctx, st.RunID, st.BranchID, st.Seq)
		if err != nil || len(rawBytes) == 0 {
			continue
		}
		boxes := st.PIIBoxes
		if len(boxes) == 0 {
			boxes = []auditplugins.NormalizedBox{{X: 0.91, Y: 0.005, W: 0.085, H: 0.068, Tag: "Account chrome"}}
		}
		baked, berr := auditplugins.BakeRedactedJPEG(rawBytes, boxes)
		if berr != nil || len(baked) == 0 {
			continue
		}
		objKey := auditplugins.RedactedObjectKey(tenant.PluginGuideCraft, doc.OrgID, doc.SessionID, doc.SessionRevision, st.RunID, st.BranchID, st.Seq)
		if perr := s.store.PutBytes(ctx, objKey, baked); perr == nil {
			redMap[refKey] = objKey
			changed = true
		}
	}
	if changed {
		if rawJSON, merr := json.Marshal(redMap); merr == nil {
			doc.RedactedFramesJSON = string(rawJSON)
			_ = s.accounts.UpdateGuideCraftRedactedFrames(ctx, doc.OrgID, doc.SessionID, doc.RedactedFramesJSON)
		}
	}
}

func (s *Server) serveBakedRedactedGuideCraftFrame(ctx context.Context, w http.ResponseWriter, doc tenant.GuideCraftDocument, runID, branch string, seq int, boxes []auditplugins.NormalizedBox) {
	if s.store == nil {
		w.WriteHeader(http.StatusNotFound)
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
	objKey := auditplugins.RedactedObjectKey(tenant.PluginGuideCraft, doc.OrgID, doc.SessionID, doc.SessionRevision, runID, branch, seq)
	if perr := s.store.PutBytes(ctx, objKey, baked); perr == nil {
		redMap[refKey] = objKey
		if rawJSON, merr := json.Marshal(redMap); merr == nil {
			_ = s.accounts.UpdateGuideCraftRedactedFrames(ctx, doc.OrgID, doc.SessionID, string(rawJSON))
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("X-23step-Redacted", "baked")
	_, _ = w.Write(baked)
}

func (s *Server) guidecraftDocThumb(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveGuideCraftDocumentForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	boxes, allowed := guidecraftDocFrameBoxes(doc.SectionsJSON, runID, seq)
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
		s.serveBakedRedactedGuideCraftFrame(r.Context(), w, doc, runID, branch, seq, boxes)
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

func (s *Server) guidecraftDocFrame(w http.ResponseWriter, r *http.Request) {
	doc, _, _, _, ok := s.resolveGuideCraftDocumentForRead(w, r, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	boxes, allowed := guidecraftDocFrameBoxes(doc.SectionsJSON, runID, seq)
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
		s.serveBakedRedactedGuideCraftFrame(r.Context(), w, doc, runID, branch, seq, boxes)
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

func (s *Server) patchGuidecraftDoc(w http.ResponseWriter, r *http.Request) {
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

	updated, err := s.accounts.SetGuideCraftAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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
		s.ensureGuideCraftRedactionsBaked(r.Context(), &updated)
	}

	s.notifyLive(p.OrgID, "guidecraft_updated", updated.SessionID)
	shPath := guidecraftSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin_id":          tenant.PluginGuideCraft,
		"session_id":         updated.SessionID,
		"share_id":           updated.ShareID,
		"plugin_url":         baseURL + "/app/marketplace/guidecraft/" + url.PathEscape(updated.SessionID),
		"share_url":          baseURL + shPath,
		"embed_url":          baseURL + shPath + ".embed.html",
		"visibility":         updated.Visibility,
		"discoverability":    updated.Discoverability,
		"enforced_redaction": updated.Visibility != contract.VisPrivate,
	})
}

func (s *Server) guidecraftRequestOnDemand(w http.ResponseWriter, r *http.Request) {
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
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginGuideCraft)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "GuideCraft subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginGuideCraft, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginGuideCraft, creditMsg)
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
	if allowed, reason := s.checkPluginRequestAllowed(r.Context(), p, tenant.PluginGuideCraft, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertGuideCraftDocument(r.Context(), tenant.GuideCraftDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.GuideCraftStatusQueued,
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
	s.notifyLive(p.OrgID, "guidecraft_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	go func() {
		time.Sleep(120 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionNow(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, tenant.PluginGuideCraft, true)
		}
	}()

	targetHref := "/app/marketplace/guidecraft/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"plugin_id":  tenant.PluginGuideCraft,
			"session_id": sessionID,
			"status":     tenant.GuideCraftStatusQueued,
			"url":        targetHref,
			"message":    "GuideCraft queued — your product guide will be ready soon.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) guidecraftGenerateNow(w http.ResponseWriter, r *http.Request) {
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
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginGuideCraft, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginGuideCraft)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "GuideCraft subscription required")
		return
	}
	if okCredits, creditMsg := s.checkOrgAICredits(r.Context(), p.OrgID, tenant.PluginGuideCraft, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginGuideCraft, creditMsg)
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
	if allowed, reason := s.checkPluginRequestAllowed(r.Context(), p, tenant.PluginGuideCraft, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertGuideCraftDocument(r.Context(), tenant.GuideCraftDocument{
		OrgID:           p.OrgID,
		SessionID:       sessionID,
		Status:          tenant.GuideCraftStatusQueued,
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
	s.notifyLive(p.OrgID, "guidecraft_queued", sessionID)

	rev, _, err := s.mpEngine.DispatchSessionNow(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, tenant.PluginGuideCraft, true)
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetGuideCraftDocument(r.Context(), p, sessionID); derr == nil {
			if doc.Status == tenant.GuideCraftStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/guidecraft/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetGuideCraftDocument(r.Context(), p, sessionID)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"plugin_id":        tenant.PluginGuideCraft,
			"session_id":       sessionID,
			"revision":         rev,
			"status":           doc.Status,
			"readiness_score":  doc.ReadinessScore,
			"guide_step_count": doc.GuideStepCount,
			"verdict":          doc.Verdict,
			"url":              targetHref,
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) populateListedSessionsGuideCraft(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	sub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginGuideCraft)
	if err != nil || !sub.Active(now) {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}
	gMap := s.accounts.GuideCraftStatusMap(ctx, p, sids)
	callerAllowed := true
	if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginGuideCraft, p.Email, now)
	}
	ownerCache := map[string]bool{}
	for i := range sessions {
		sid := sessions[i].SessionID
		owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
		ownerEn, seen := ownerCache[owner]
		if !seen {
			ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, tenant.PluginGuideCraft, owner, now)
			ownerCache[owner] = ownerEn
		}
		sessions[i].GuideCraftSubscribed = true
		sessions[i].GuideCraftEnabled = ownerEn && callerAllowed
		sessions[i].GuideCraftHref = "/app/marketplace/guidecraft/" + url.PathEscape(sid)
		if doc, ok := gMap[sid]; ok {
			sessions[i].GuideCraftStatus = doc.Status
			sessions[i].GuideCraftVerdict = doc.Verdict
			sessions[i].GuideCraftScore = doc.ReadinessScore
			sessions[i].GuideCraftStepCount = doc.GuideStepCount
		}
	}
}

var guidecraftTemplateFuncs = template.FuncMap{
	"upper": strings.ToUpper,
	"pct": func(v float64) string {
		return fmt.Sprintf("%.1f", v*100.0)
	},
}

const guidecraftReaderScript = `<script>
(function () {
  // Visibility + Discoverability PATCH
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
  document.querySelectorAll("[data-gc-access]").forEach(function (box) {
    var patchURL = box.getAttribute("data-gc-patch-url") || "";
    var vSel = box.querySelector(".js-gc-vis");
    var dSel = box.querySelector(".js-gc-disc");
    var noteEl = box.querySelector("[data-gc-access-status]");
    var redactBanner = document.querySelector("[data-redact-enforced-note]");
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
          noteEl.textContent = resp.enforced_redaction ? "Saved · Share-safe redaction active" : "Saved";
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

  // Audience mode toggle (Customer Help-Center vs Internal Product & Support)
  var audBtns = document.querySelectorAll("[data-gc-audience]");
  audBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-gc-audience") || "customer";
      audBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-gc-internal-only]").forEach(function (el) {
        el.hidden = mode !== "internal";
      });
    });
  });

  // Walkthrough View Mode (All Steps vs Interactive Spotlight Stepper)
  var stepCards = Array.prototype.slice.call(document.querySelectorAll("[data-gc-step-card]"));
  var viewBtns = document.querySelectorAll("[data-gc-view-mode]");
  var spotControls = document.getElementById("gc-spotlight-controls");
  var spotStatus = document.getElementById("gc-spotlight-status");
  var prevBtn = document.getElementById("gc-step-prev");
  var nextBtn = document.getElementById("gc-step-next");
  var currentMode = "all";
  var activeIdx = 0;

  function renderSpotlight() {
    if (!stepCards.length) return;
    if (activeIdx < 0) activeIdx = 0;
    if (activeIdx >= stepCards.length) activeIdx = stepCards.length - 1;
    stepCards.forEach(function (card, idx) {
      if (currentMode === "spotlight") {
        card.hidden = idx !== activeIdx;
      } else {
        card.hidden = false;
      }
    });
    if (spotControls) spotControls.hidden = currentMode !== "spotlight" || stepCards.length < 2;
    if (spotStatus) spotStatus.textContent = "Step " + (activeIdx + 1) + " of " + stepCards.length;
    if (prevBtn) prevBtn.disabled = activeIdx === 0;
    if (nextBtn) nextBtn.disabled = activeIdx === stepCards.length - 1;
  }

  viewBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      currentMode = btn.getAttribute("data-gc-view-mode") || "all";
      viewBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      renderSpotlight();
    });
  });
  if (prevBtn) prevBtn.addEventListener("click", function () { activeIdx--; renderSpotlight(); });
  if (nextBtn) nextBtn.addEventListener("click", function () { activeIdx++; renderSpotlight(); });

  // Private owner toggle between Share-Safe Baked Redaction and Raw Private capture
  var redactBtns = document.querySelectorAll("[data-gc-redact-mode]");
  redactBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-gc-redact-mode") || "redacted";
      redactBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-gc-frame-img]").forEach(function (img) {
        var nextSrc = mode === "raw" ? img.getAttribute("data-raw-src") : img.getAttribute("data-redacted-src");
        if (nextSrc) img.src = nextSrc;
      });
      document.querySelectorAll("[data-gc-frame-link]").forEach(function (a) {
        var nextHref = mode === "raw" ? a.getAttribute("data-raw-href") : a.getAttribute("data-redacted-href");
        if (nextHref) a.href = nextHref;
      });
    });
  });

  // Hotspot visibility toggle
  var hsToggle = document.getElementById("gc-toggle-hotspots");
  if (hsToggle) {
    hsToggle.addEventListener("click", function () {
      var pressed = hsToggle.classList.toggle("is-on");
      document.querySelectorAll("[data-gc-hotspot]").forEach(function (pin) {
        pin.hidden = !pressed;
      });
    });
  }

  // Interactive User Journey Flow SVG click -> jump to step card
  var nodeInspector = document.getElementById("gc-node-inspector");
  document.querySelectorAll("[data-guide-node]").forEach(function (g) {
    g.style.cursor = "pointer";
    g.addEventListener("click", function () {
      var stepNum = parseInt(g.getAttribute("data-guide-node") || "1", 10);
      var title = g.getAttribute("data-node-title") || "";
      var detail = g.getAttribute("data-node-detail") || "";
      if (nodeInspector) {
        nodeInspector.textContent = "Step " + stepNum + ": " + title + (detail ? " · " + detail : "");
        nodeInspector.hidden = false;
      }
      if (currentMode === "spotlight") {
        activeIdx = stepNum - 1;
        renderSpotlight();
      }
      var target = document.getElementById("gc-step-" + stepNum);
      if (target) {
        stepCards.forEach(function (c) { c.classList.remove("is-highlighted"); });
        target.classList.add("is-highlighted");
        if (target.scrollIntoView) target.scrollIntoView({behavior: "smooth", block: "center"});
      }
    });
  });

  // Copy Embed HTML button(s)
  document.querySelectorAll(".js-copy-gc-embed").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var src = document.getElementById("gc-raw-embed-html");
      if (!src || !navigator.clipboard || !navigator.clipboard.writeText) return;
      var orig = btn.textContent;
      navigator.clipboard.writeText(src.value || src.textContent || "").then(function () {
        btn.textContent = "Copied Embed HTML!";
        setTimeout(function () { btn.textContent = orig; }, 1800);
      });
    });
  });

  // Copy Markdown button(s)
  document.querySelectorAll(".js-copy-gc-md").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var src = document.getElementById("lastlook-raw-markdown");
      if (!src || !navigator.clipboard || !navigator.clipboard.writeText) return;
      var orig = btn.textContent;
      navigator.clipboard.writeText(src.value || src.textContent || "").then(function () {
        btn.textContent = "Copied Markdown!";
        setTimeout(function () { btn.textContent = orig; }, 1800);
      });
    });
  });
})();
</script>`

var guidecraftFeedTmpl = template.Must(template.New("guidecraft_feed").Funcs(guidecraftTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>GuideCraft · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>GuideCraft Product Guides</span></h1>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">Annotated step-by-step product walkthroughs, customer help-center tutorials, and internal support playbooks—exportable as clean Markdown or standalone embeddable HTML.</span>
      </div>
    </div>
    <nav class="steps-views" aria-label="GuideCraft feed scope">
      <div class="seg" role="group">
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </nav>
  </div>
  <form class="steps-search" method="GET" action="/app/marketplace/guidecraft" role="search">
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search GuideCraft walkthroughs by title, route, audience, repo, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Visibility}} is-active{{end}}"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (share-safe redacted)</option></select></label>
      <label class="facet-pill{{if .Discoverability}} is-active{{end}}"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-lastlook-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="gc-authors" placeholder="Owner email" autocomplete="off" aria-label="Author"></label>
      <datalist id="gc-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
    </div>
  </form>
</section>

{{if .Candidates}}
<section class="card mp-candidates-card">
  <div class="mp-candidates-head">
    <strong>Completed sessions ready for GuideCraft</strong>
    <span class="muted">Generate an annotated step-by-step product guide on demand across your 7-day session stream</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/guidecraft/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="GuideCraft — Convert verified browser and app flows in this session into an annotated step-by-step product guide (0–100)" data-plugin-tip="GuideCraft — Convert verified browser and app flows in this session into an annotated step-by-step product guide (0–100)">🧭 Craft guide</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if not .Items}}
<section class="card empty">
  <h2>No GuideCraft product guides yet</h2>
  <p class="muted">Completed sessions appear here automatically based on your trigger mode, or click <strong>🧭 GuideCraft</strong> on any session in <a href="/app/sessions">Sessions</a>.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          {{if eq .Status "ready"}}<span class="audit-score-pill {{.ScoreClass}}" title="GuideCraft Readiness Score (0–100)">{{.ReadinessScore}} / 100</span>{{end}}
          <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Status "ready"}}{{.Verdict}}{{else if eq .Status "failed"}}Failed{{else}}⟳ Crafting guide…{{end}}</span>
          {{if gt .GuideStepCount 0}}<span class="chip chip-fw">{{.GuideStepCount}} steps</span>{{end}}
          {{if .Audience}}<span class="chip">{{.Audience}}</span>{{end}}
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          <span class="chip chip-vis chip-vis-{{.Visibility}}">{{.Visibility}}{{if ne .Visibility "private"}} · PII redacted{{end}}</span>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if .CanManage}}
        <div class="session-access-controls lastlook-access-controls" data-gc-access="{{.SessionID}}" data-gc-patch-url="/app/marketplace/guidecraft/{{.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="GuideCraft link access — sharing beyond Private enforces baked pixel PII masking">
            <span class="ctrl-label">Visibility</span>
            <select class="js-gc-vis" aria-label="GuideCraft visibility">
              <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm">
            <span class="ctrl-label">Discoverability</span>
            <select class="js-gc-disc" aria-label="GuideCraft discoverability">
              <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-gc-access-status hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-xs js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable GuideCraft product guide URL" data-plugin-tip="Copy Link — Copy shareable GuideCraft product guide URL">Copy Link</button>
        <a class="ghost btn btn-xs" href="{{.EmbedHref}}" target="_blank" rel="noopener" title="Embed Preview — Open standalone embeddable product guide view" data-plugin-tip="Embed Preview — Open standalone embeddable product guide view">Embed ↗</a>
        <a class="btn btn-xs" href="{{.Href}}" title="GuideCraft Guide — Open annotated step-by-step product guide crafted from this session" data-plugin-tip="GuideCraft Guide — Open annotated step-by-step product guide crafted from this session">Open Guide →</a>
        <a class="ghost btn btn-xs" href="{{.SessionHref}}" title="Source Session — Open recorded 23step session runs and timeline" data-plugin-tip="Source Session — Open recorded 23step session runs and timeline">Session</a>
      </div>
    </div>
    {{if .Summary}}<p class="mp-lastlook-tldr">{{.Summary}}</p>{{end}}
    <p class="muted mp-lastlook-meta"><code>{{.SessionID}}</code> · {{.OwnerEmail}} · r{{.SessionRevision}} · {{.UpdatedDisplay}}</p>
  </li>
  {{end}}
</ul>
{{end}}
</main>
`+marketplaceModalScript+guidecraftReaderScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var guidecraftDocTmpl = template.Must(template.New("guidecraft_doc").Funcs(guidecraftTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Doc.Title}} · GuideCraft Product Guide</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/guidecraft">← All GuideCraft Guides</a> · {{else}}<span>🧭 23step GuideCraft Product Guide · </span>{{end}}<code>{{.Doc.SessionID}}</code> · revision r{{.Doc.SessionRevision}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        {{if eq .Doc.Status "ready"}}<span class="audit-score-pill {{.ScoreClass}}" title="Guide Readiness Score (0–100)">{{.Doc.ReadinessScore}} / 100</span>{{end}}
        <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Doc.Status "ready"}}{{.Doc.Verdict}}{{else if eq .Doc.Status "failed"}}Synthesis failed{{else}}⟳ Crafting guide…{{end}}</span>
        {{if gt .Doc.GuideStepCount 0}}<span class="chip chip-fw">{{.Doc.GuideStepCount}} annotated steps</span>{{end}}
        {{if .SG.EstimatedTime}}<span class="chip">{{.SG.EstimatedTime}}</span>{{end}}
        {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        <span class="chip chip-vis chip-vis-{{.Doc.Visibility}}">{{.Doc.Visibility}}</span>
      </div>
      <h1 style="margin:0">{{if .SG.GuideTitle}}{{.SG.GuideTitle}}{{else}}{{.Doc.Title}}{{end}}</h1>
      {{if .SG.VerdictReason}}<p class="lastlook-verdict-reason">{{.SG.VerdictReason}}</p>{{end}}
      <p class="audit-redact-banner"{{if not .EnforcedRedaction}} hidden{{end}} data-redact-enforced-note>🔒 <strong>Share-Safe Visual Masking Enforced:</strong> Because this guide is shared beyond <code>Private</code>, all walkthrough frames serve irreversible baked pixel-masked, EXIF-stripped copies.</p>
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-gc-access="{{.Doc.SessionID}}" data-gc-patch-url="{{.PatchHref}}">
        <label class="ctrl-pill ctrl-pill-sm" title="Sharing beyond Private automatically enforces baked pixel PII masking on all walkthrough images">
          <span class="ctrl-label">Visibility</span>
          <select class="js-gc-vis" aria-label="GuideCraft visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm">
          <span class="ctrl-label">Discoverability</span>
          <select class="js-gc-disc" aria-label="GuideCraft discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-gc-access-status hidden></span>
      </div>
      {{end}}
      <button type="button" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable GuideCraft product guide URL" data-plugin-tip="Copy Link — Copy shareable GuideCraft product guide URL">Copy Link</button>
      <button type="button" class="ghost btn btn-sm js-copy-gc-md" title="Copy Markdown — Copy step-by-step product guide as Markdown" data-plugin-tip="Copy Markdown — Copy step-by-step product guide as Markdown">Copy Markdown</button>
      <button type="button" class="ghost btn btn-sm js-copy-gc-embed" title="Copy Embed HTML — Copy iframe snippet to embed this product guide in docs or help centers" data-plugin-tip="Copy Embed HTML — Copy iframe snippet to embed this product guide in docs or help centers">Copy Embed HTML</button>
      <a class="ghost btn btn-sm" href="{{.EmbedHref}}" target="_blank" rel="noopener" title="Embed Preview — Preview standalone embeddable product guide" data-plugin-tip="Embed Preview — Preview standalone embeddable product guide">Embed Preview ↗</a>
      {{if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="ghost btn btn-sm" title="Re-craft — Regenerate GuideCraft product guide from the latest session steps" data-plugin-tip="Re-craft — Regenerate GuideCraft product guide from the latest session steps">↻ Re-craft</button>
      </form>
      <a class="btn btn-sm" href="{{.SessionHref}}" title="Session Replay — Open the underlying 23step session runs and timeline" data-plugin-tip="Session Replay — Open the underlying 23step session runs and timeline">Session Replay →</a>
      {{end}}
    </div>
  </div>
</section>

{{if ne .Doc.Status "ready"}}
<section class="card empty">
  {{if eq .Doc.Status "failed"}}
    <h2>GuideCraft synthesis failed</h2>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  {{else}}
    <h2>Crafting annotated product guide…</h2>
    <p class="muted">Extracting verified browser moments, normalizing hotspot callouts, and baking share-safe walkthrough images. This page refreshes automatically.</p>
  {{end}}
</section>
{{else}}
<div class="lastlook-reader-layout">
  <aside class="lastlook-toc card" aria-label="Guide sections">
    <div class="lastlook-toc-head">
      <span class="kicker">Guide Outline</span>
      <div class="lastlook-toc-actions">
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-expand-all">Expand</button>
        <span class="muted">·</span>
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-collapse-all">Collapse</button>
      </div>
    </div>
    <a href="#sec-overview" data-toc-link="sec-overview"><span>1. Overview &amp; Setup</span><small>{{.Doc.ReadinessScore}}/100</small></a>
    <a href="#sec-walkthrough" data-toc-link="sec-walkthrough"><span>2. Annotated Steps</span><small>{{len .SG.Steps}}</small></a>
    <a href="#sec-journey" data-toc-link="sec-journey"><span>3. User Journey Map</span></a>
    <a href="#sec-exports" data-toc-link="sec-exports"><span>4. Markdown &amp; HTML</span><small>Export</small></a>
    <a href="#sec-troubleshooting" data-toc-link="sec-troubleshooting"><span>5. Troubleshooting</span><small>{{len .SG.Troubleshooting}}</small></a>
    <a href="#sec-verification" data-toc-link="sec-verification"><span>6. Verified Proof</span><small>{{len .SG.VerificationReceipts}}</small></a>
  </aside>

  <div class="lastlook-sections stack">
    <section id="sec-overview" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>1. Guide Overview &amp; Prerequisites</h2></div>
        <span class="lastlook-sec-summary">{{.SG.Audience}} · {{.SG.EstimatedTime}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p class="lastlook-lead">{{.SG.Summary}}</p>
        {{if .SG.TargetPersonas}}
        <div class="chips">
          {{range .SG.TargetPersonas}}<span class="chip chip-fw">{{.}}</span>{{end}}
        </div>
        {{end}}
        {{if .SG.KPIs}}
        <div class="audit-kpi-grid">
          {{range .SG.KPIs}}
          <a class="audit-kpi-card is-{{.Severity}}" href="#{{.JumpSec}}">
            <div class="audit-kpi-top"><span class="kicker">{{.Label}}</span><span class="lastlook-sev-badge">{{.Badge}}</span></div>
            <strong>{{.Headline}}</strong>
            <span class="muted">{{.Detail}}</span>
          </a>
          {{end}}
        </div>
        {{end}}
        {{if .SG.Prerequisites}}
        <h3 style="margin:10px 0 4px">Before You Begin</h3>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Requirement</th><th>Details</th></tr></thead>
            <tbody>
              {{range .SG.Prerequisites}}
              <tr>
                <td><strong>{{.Label}}</strong></td>
                <td>{{.Detail}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-walkthrough" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>2. Annotated Step-by-Step Walkthrough</h2></div>
        <span class="lastlook-sec-summary">{{len .SG.Steps}} step(s)</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <div class="lastlook-subtoolbar">
          <div class="lastlook-diff-filters" role="group" aria-label="Audience mode">
            <button type="button" class="lastlook-pill-btn is-on" data-gc-audience="customer">Customer Help-Center</button>
            <button type="button" class="lastlook-pill-btn" data-gc-audience="internal">Internal Product &amp; Support</button>
          </div>
          <div class="lastlook-diff-filters" role="group" aria-label="Walkthrough playback mode">
            <button type="button" class="lastlook-pill-btn is-on" data-gc-view-mode="all">All Steps ({{len .SG.Steps}})</button>
            {{if gt (len .SG.Steps) 1}}<button type="button" class="lastlook-pill-btn" data-gc-view-mode="spotlight">Interactive Spotlight</button>{{end}}
            {{if .HasVisualSteps}}<button type="button" class="lastlook-pill-btn is-on" id="gc-toggle-hotspots">Callout Pins</button>{{end}}
          </div>
          {{if and .HasVisualSteps (not .EnforcedRedaction)}}
          <div class="lastlook-diff-filters" role="group" aria-label="Redaction preview">
            <button type="button" class="lastlook-pill-btn is-on" data-gc-redact-mode="redacted">🔒 Share-Safe Masked</button>
            <button type="button" class="lastlook-pill-btn" data-gc-redact-mode="raw">Raw Private View</button>
          </div>
          {{end}}
        </div>

        <div id="gc-spotlight-controls" class="gc-spotlight-bar" hidden>
          <button type="button" class="ghost btn btn-xs" id="gc-step-prev">◀ Previous Step</button>
          <strong id="gc-spotlight-status">Step 1 of {{len .SG.Steps}}</strong>
          <button type="button" class="btn btn-xs" id="gc-step-next">Next Step ▶</button>
        </div>

        <div class="stack-sm">
          {{range .SG.Steps}}
          <article id="gc-step-{{.StepNumber}}" class="gc-step-card" data-gc-step-card="{{.StepNumber}}">
            <div class="gc-step-head">
              <span class="gc-step-num">{{.StepNumber}}</span>
              <h3 class="gc-step-title">{{.Title}}</h3>
              <span class="chip">{{upper .ActionType}}</span>
              {{if .PageURL}}<code class="chip chip-repo">{{.PageURL}}</code>{{end}}
              {{if and $.InSameOrg .StepHref}}<a class="ghost btn btn-xs" style="margin-left:auto" href="{{.StepHref}}" data-gc-internal-only hidden>Step Replay →</a>{{end}}
            </div>
            <p class="gc-step-instruction">{{.CustomerInstruction}}</p>
            {{if .CommandSnippet}}<pre class="lastlook-diff-pre"><code>$ {{.CommandSnippet}}</code></pre>{{end}}
            {{if .ThumbPath}}
            <div class="gc-frame-stage">
              <a href="{{.RedactedFull}}" data-gc-frame-link data-redacted-href="{{.RedactedFull}}" data-raw-href="{{.FullPath}}" target="_blank" rel="noopener">
                <img src="{{.RedactedThumb}}" data-gc-frame-img data-redacted-src="{{.RedactedThumb}}" data-raw-src="{{.ThumbPath}}" alt="Step {{.StepNumber}}: {{.Title}}" loading="lazy" width="760">
              </a>
              {{if .HasHotspot}}
              <span class="gc-hotspot-pin{{if gt .HotspotX 0.55}} is-flip-x{{end}}" data-gc-hotspot style="left:{{pct .HotspotX}}%;top:{{pct .HotspotY}}%">
                <span class="gc-hotspot-dot">{{.StepNumber}}</span>
                <span class="gc-hotspot-tag">{{if .CalloutLabel}}{{.CalloutLabel}}{{else}}{{.Title}}{{end}}</span>
              </span>
              {{end}}
            </div>
            {{end}}
            {{if .ExpectedResult}}<p class="gc-expected-box"><strong>Expected outcome:</strong> {{.ExpectedResult}}</p>{{end}}
            {{if .InternalNote}}<p class="gc-internal-note" data-gc-internal-only hidden><strong>Internal Support &amp; Engineering Note:</strong> {{.InternalNote}}</p>{{end}}
          </article>
          {{end}}
        </div>
      </div>
    </section>

    <section id="sec-journey" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>3. {{.SG.Flow.Title}}</h2></div>
        <span class="lastlook-sec-summary">Interactive SVG</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-diagram-bar">
          <p class="muted" style="margin:0">{{.SG.Flow.Caption}}</p>
          {{if .FlowSVG}}
          <div class="lastlook-zoom-ctrls" role="group">
            <button type="button" class="ghost btn btn-xs" data-diag-zoom="-0.2">−</button>
            <button type="button" class="ghost btn btn-xs" data-diag-reset>100%</button>
            <button type="button" class="ghost btn btn-xs" data-diag-zoom="0.2">+</button>
          </div>
          {{end}}
        </div>
        {{if .FlowSVG}}
        <div class="lastlook-diagram-wrap"><div class="lastlook-diagram-inner" data-diagram-canvas>{{.FlowSVG}}</div></div>
        <p id="gc-node-inspector" class="audit-node-note" hidden></p>
        {{end}}
      </div>
    </section>

    <section id="sec-exports" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>4. Help-Center Markdown &amp; Embeddable HTML Export</h2></div>
        <span class="lastlook-sec-summary">Markdown + Standalone HTML</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <div class="gc-export-grid">
          <div class="gc-export-box">
            <div class="subgroup-head">
              <strong>Help-Center Markdown (<code>.md</code>)</strong>
              <div class="row">
                <button type="button" class="ghost btn btn-xs js-copy-gc-md">Copy Markdown</button>
                <a class="ghost btn btn-xs" href="{{.MarkdownHref}}" target="_blank" rel="noopener">Raw .md ↗</a>
              </div>
            </div>
            <span class="muted" style="font-size:0.8rem">Ready for Zendesk, Intercom, Mintlify, Docusaurus, Notion, or GitHub Docs.</span>
            <pre class="lastlook-diff-pre" style="max-height:220px;overflow:auto"><code>{{.RenderedMarkdown}}</code></pre>
          </div>
          <div class="gc-export-box">
            <div class="subgroup-head">
              <strong>Embeddable Interactive HTML (<code>.embed.html</code>)</strong>
              <div class="row">
                <button type="button" class="ghost btn btn-xs js-copy-gc-embed">Copy Embed HTML</button>
                <a class="ghost btn btn-xs" href="{{.EmbedHref}}" target="_blank" rel="noopener">Live Embed ↗</a>
              </div>
            </div>
            <span class="muted" style="font-size:0.8rem">Self-contained HTML walkthrough with step tabs, hotspot pins, and share-safe image URLs.</span>
            <pre class="lastlook-diff-pre" style="max-height:220px;overflow:auto"><code>{{.RenderedEmbedHTML}}</code></pre>
          </div>
        </div>
      </div>
    </section>

    <section id="sec-troubleshooting" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>5. Troubleshooting &amp; Support Playbook</h2></div>
        <span class="lastlook-sec-summary">{{len .SG.Troubleshooting}} FAQ(s)</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-findings-grid">
          {{range .SG.Troubleshooting}}
          <div class="lastlook-finding-card is-low">
            <h3>{{.Symptom}}</h3>
            <p><strong>Cause:</strong> {{.Cause}}</p>
            <p class="audit-remediation"><strong>Resolution:</strong> {{.Resolution}}</p>
          </div>
          {{end}}
        </div>
      </div>
    </section>

    <section id="sec-verification" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>6. Verification Proof &amp; Implementation Traceability</h2></div>
        <span class="lastlook-sec-summary">{{len .SG.VerificationReceipts}} check(s)</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Verification Check</th><th>Status</th><th>Evidence</th></tr></thead>
            <tbody>
              {{range .SG.VerificationReceipts}}
              <tr>
                <td><strong>{{.Check}}</strong>{{if .Command}}<br><code>{{.Command}}</code>{{end}}</td>
                <td><span class="lastlook-verdict-pill is-safe">{{.Status}}</span></td>
                <td>{{.Detail}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>

        {{if .SG.ImplementationLinks}}
        <div data-gc-internal-only hidden>
          <h3 style="margin:12px 0 4px">Underlying UI &amp; Route Files (Internal Reference)</h3>
          <div class="lastlook-table-wrap">
            <table class="lastlook-table">
              <thead><tr><th>File</th><th>Surface</th><th>Summary</th></tr></thead>
              <tbody>
                {{range .SG.ImplementationLinks}}
                <tr>
                  <td><code>{{.File}}</code></td>
                  <td><span class="chip">{{.Role}}</span></td>
                  <td>{{.Summary}}</td>
                </tr>
                {{end}}
              </tbody>
            </table>
          </div>
        </div>
        {{end}}
      </div>
    </section>
    `+pluginCollabSectionPartial+`
  </div>
</div>
<textarea id="lastlook-raw-markdown" hidden readonly>{{.RenderedMarkdown}}</textarea>
<textarea id="gc-raw-embed-html" hidden readonly>{{.RenderedEmbedHTML}}</textarea>
{{end}}
</main>
`+marketplaceModalScript+guidecraftReaderScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
