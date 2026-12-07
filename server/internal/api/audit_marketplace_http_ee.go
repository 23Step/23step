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
	"github.com/23Step/23step/server/internal/tenant"
)

type auditPluginMeta struct {
	ID            string
	Name          string
	Icon          string
	SharePrefix   string
	SingularTitle string
	PluralTitle   string
	ActionVerb    string
	HeroSub       string
	TriggerTip    string
	OpenTip       string
}

func metaForAuditPlugin(pluginID string) auditPluginMeta {
	if pluginID == tenant.PluginAttest {
		return auditPluginMeta{
			ID:            tenant.PluginAttest,
			Name:          "Attest",
			Icon:          "✓",
			SharePrefix:   "/t/",
			SingularTitle: "Attest Compliance Attestation",
			PluralTitle:   "Attest Compliance Attestations",
			ActionVerb:    "Attest session",
			HeroSub:       "SOC 2 Type II, GDPR, ISO/IEC 27001:2022 & OWASP ASVS compliance attestations, 5-channel DLP, baked share-safe pixel PII masking, and SHA-256 custody packages.",
			TriggerTip:    "Attest — Generate a SOC 2 Type II, GDPR, ISO 27001:2022 & OWASP ASVS compliance attestation and PII boundary audit (0–100)",
			OpenTip:       "Attest Report — Open SOC 2 Type II, GDPR, ISO 27001:2022 & OWASP ASVS compliance attestation, DLP check, and custody package",
		}
	}
	return auditPluginMeta{
		ID:            tenant.PluginAegis,
		Name:          "Aegis",
		Icon:          "🛡",
		SharePrefix:   "/a/",
		SingularTitle: "Aegis Security & Compliance Scan",
		PluralTitle:   "Aegis Security & Compliance Scans",
		ActionVerb:    "Scan with Aegis",
		HeroSub:       "OWASP ASVS, SOC 2 Type II, GDPR & ISO/IEC 27001:2022 security and compliance scans, 0–100 Security & Compliance Score, secret-leak guard, and share-safe pixel PII masking.",
		TriggerTip:    "Aegis — Scan session for security vulnerabilities, secret leaks, and OWASP ASVS, SOC 2, GDPR & ISO 27001:2022 controls (0–100)",
		OpenTip:       "Aegis Scan — Open security & compliance score, secret-leak guard, and OWASP ASVS, SOC 2, GDPR & ISO 27001:2022 controls",
	}
}

func auditVerdictClass(verdict, status string) string {
	if status != tenant.LastLookStatusReady {
		if status == tenant.LastLookStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case "pass", "compliant":
		return "is-safe"
	case "blocked", "non-compliant":
		return "is-blocked"
	case "conditional", "action required":
		return "is-warn"
	default:
		return "is-review"
	}
}

func auditScoreClass(score int, status string) string {
	if status != tenant.LastLookStatusReady {
		return "is-pending"
	}
	switch {
	case score >= 94:
		return "is-safe"
	case score >= 80:
		return "is-review"
	case score >= 50:
		return "is-warn"
	default:
		return "is-blocked"
	}
}

func auditSharePath(doc tenant.AuditDocument) string {
	meta := metaForAuditPlugin(doc.PluginID)
	if strings.TrimSpace(doc.ShareID) != "" {
		return meta.SharePrefix + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/" + meta.ID + "/" + url.PathEscape(doc.SessionID)
}

func appendQueryFlag(rawURL, kv string) string {
	if strings.Contains(rawURL, "?") {
		return rawURL + "&" + kv
	}
	return rawURL + "?" + kv
}

func rewriteAuditVisualURLs(doc tenant.AuditDocument, sa *auditplugins.StructuredAudit) {
	if sa == nil || len(sa.VisualEvidence) == 0 {
		return
	}
	meta := metaForAuditPlugin(doc.PluginID)
	key := strings.TrimSpace(doc.ShareID)
	prefix := meta.SharePrefix
	if key == "" {
		key = url.PathEscape(doc.SessionID)
		prefix = "/app/marketplace/" + meta.ID + "/"
	}
	for i := range sa.VisualEvidence {
		vf := &sa.VisualEvidence[i]
		if !contract.ValidRunID(vf.RunID) || vf.Seq < 1 {
			continue
		}
		bq := extractBranchQuery(vf.ThumbPath)
		if bq == "" && vf.BranchID != "" && vf.BranchID != "main" {
			bq = "?branch=" + url.QueryEscape(contract.NormalizeBranch(vf.BranchID))
		}
		baseThumb := fmt.Sprintf("%s%s/thumb/%s/%d%s", prefix, key, vf.RunID, vf.Seq, bq)
		baseFull := fmt.Sprintf("%s%s/frames/%s/%d%s", prefix, key, vf.RunID, vf.Seq, bq)
		vf.ThumbPath = baseThumb
		vf.FullPath = baseFull
		vf.RedactedThumb = appendQueryFlag(baseThumb, "redacted=1")
		vf.RedactedFull = appendQueryFlag(baseFull, "redacted=1")
	}
}

func auditDocFrameBoxes(sectionsJSON, runID string, seq int) ([]auditplugins.NormalizedBox, bool) {
	if !contract.ValidRunID(runID) || seq < 1 {
		return nil, false
	}
	var sa auditplugins.StructuredAudit
	if err := json.Unmarshal([]byte(sectionsJSON), &sa); err != nil {
		return nil, false
	}
	for _, vf := range sa.VisualEvidence {
		if vf.RunID == runID && vf.Seq == seq {
			boxes := vf.PIIBoxes
			if len(boxes) == 0 {
				boxes = []auditplugins.NormalizedBox{{X: 0.91, Y: 0.005, W: 0.085, H: 0.068, Tag: "Account chrome"}}
			}
			return boxes, true
		}
	}
	return nil, false
}

type auditFilterState struct {
	PluginID        string
	View            string
	Query           string
	Visibility      string
	Discoverability string
	Author          string
}

func (f auditFilterState) Href() string {
	v := url.Values{}
	if f.View != "" {
		v.Set("view", f.View)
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
	base := "/app/marketplace/" + f.PluginID
	if len(v) == 0 {
		return base
	}
	return base + "?" + v.Encode()
}

func (f auditFilterState) WithView(v string) string {
	f.View = v
	if v == "mine" {
		f.Author = ""
	}
	return f.Href()
}

func (f auditFilterState) WithVisibility(vis string) string {
	if strings.EqualFold(f.Visibility, vis) {
		f.Visibility = ""
	} else {
		f.Visibility = vis
	}
	return f.Href()
}

func (f auditFilterState) WithDiscoverability(disc string) string {
	if strings.EqualFold(f.Discoverability, disc) {
		f.Discoverability = ""
	} else {
		f.Discoverability = disc
	}
	return f.Href()
}

func (f auditFilterState) WithoutQuery() string {
	f.Query = ""
	return f.Href()
}

func (f auditFilterState) WithoutAuthor() string {
	f.Author = ""
	if f.View == "shared" {
		f.View = "mine"
	}
	return f.Href()
}

func (f auditFilterState) HasActiveFilters() bool {
	return f.Query != "" || f.Visibility != "" || f.Discoverability != "" || f.Author != ""
}

func (f auditFilterState) Clear() string {
	nextView := f.View
	if nextView == "shared" || nextView == "" {
		nextView = "mine"
	}
	return (auditFilterState{PluginID: f.PluginID, View: nextView}).Href()
}

type auditFeedItem struct {
	tenant.AuditDocument
	Href           string
	ShareHref      string
	ShareURL       string
	SessionHref    string
	VerdictClass   string
	ScoreClass     string
	CriticalCount  int
	Frameworks     []string
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
}

// Route adapters for Aegis and Attest.
func (s *Server) aegisFeedPage(w http.ResponseWriter, r *http.Request) {
	s.auditFeedPage(w, r, tenant.PluginAegis)
}
func (s *Server) attestFeedPage(w http.ResponseWriter, r *http.Request) {
	s.auditFeedPage(w, r, tenant.PluginAttest)
}
func (s *Server) aegisSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.auditSettingsPage(w, r, tenant.PluginAegis)
}
func (s *Server) attestSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.auditSettingsPage(w, r, tenant.PluginAttest)
}
func (s *Server) aegisDocPage(w http.ResponseWriter, r *http.Request) {
	s.auditDocPage(w, r, tenant.PluginAegis)
}
func (s *Server) attestDocPage(w http.ResponseWriter, r *http.Request) {
	s.auditDocPage(w, r, tenant.PluginAttest)
}
func (s *Server) patchAegisDoc(w http.ResponseWriter, r *http.Request) {
	s.patchAuditDoc(w, r, tenant.PluginAegis)
}
func (s *Server) patchAttestDoc(w http.ResponseWriter, r *http.Request) {
	s.patchAuditDoc(w, r, tenant.PluginAttest)
}
func (s *Server) aegisDocThumb(w http.ResponseWriter, r *http.Request) {
	s.auditDocThumb(w, r, tenant.PluginAegis)
}
func (s *Server) attestDocThumb(w http.ResponseWriter, r *http.Request) {
	s.auditDocThumb(w, r, tenant.PluginAttest)
}
func (s *Server) aegisDocFrame(w http.ResponseWriter, r *http.Request) {
	s.auditDocFrame(w, r, tenant.PluginAegis)
}
func (s *Server) attestDocFrame(w http.ResponseWriter, r *http.Request) {
	s.auditDocFrame(w, r, tenant.PluginAttest)
}
func (s *Server) aegisRequestOnDemand(w http.ResponseWriter, r *http.Request) {
	s.auditRequestOnDemand(w, r, tenant.PluginAegis)
}
func (s *Server) attestRequestOnDemand(w http.ResponseWriter, r *http.Request) {
	s.auditRequestOnDemand(w, r, tenant.PluginAttest)
}
func (s *Server) aegisGenerateNow(w http.ResponseWriter, r *http.Request) {
	s.auditGenerateNow(w, r, tenant.PluginAegis)
}
func (s *Server) attestGenerateNow(w http.ResponseWriter, r *http.Request) {
	s.auditGenerateNow(w, r, tenant.PluginAttest)
}

func (s *Server) auditFeedPage(w http.ResponseWriter, r *http.Request, pluginID string) {
	meta := metaForAuditPlugin(pluginID)
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/"+meta.ID)
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, meta.ID)
	plugSub, hasSub := subMap[meta.ID]
	if !hasSub || !plugSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to "+meta.Name+" in Session Marketplace to access this plugin")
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

	var docs []tenant.AuditDocument
	extras, err := s.fetchPluginFeedConcurrent(r.Context(), p, meta.ID, wantCandidates, !isJSON, func() error {
		var lerr error
		docs, lerr = s.accounts.ListAuditDocuments(r.Context(), p, tenant.AuditFilter{
			PluginID:        meta.ID,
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

	items := make([]auditFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for _, d := range docs {
		docSessionSet[d.SessionID] = true
		var sa auditplugins.StructuredAudit
		_ = json.Unmarshal([]byte(d.SectionsJSON), &sa)
		critCnt := 0
		for _, ti := range sa.DiffTriage {
			if ti.Tier == auditplugins.TierCritical {
				critCnt++
			}
		}
		var fws []string
		_ = json.Unmarshal([]byte(d.FrameworksJSON), &fws)
		shPath := auditSharePath(d)
		items = append(items, auditFeedItem{
			AuditDocument:  d,
			Href:           "/app/marketplace/" + meta.ID + "/" + url.PathEscape(d.SessionID),
			ShareHref:      shPath,
			ShareURL:       baseURL + shPath,
			SessionHref:    tenant.SessionHrefForID(d.SessionID),
			VerdictClass:   auditVerdictClass(d.Verdict, d.Status),
			ScoreClass:     auditScoreClass(d.Score, d.Status),
			CriticalCount:  critCnt,
			Frameworks:     fws,
			RepoDisplay:    formatRepoBranch(d.GitRepo, d.GitBranch),
			UpdatedDisplay: formatShortDate(d.UpdatedAt),
			CanManage:      callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
		})
	}

	var candidates []unreviewedSessionCandidate
	if wantCandidates {
		candidates = buildUnreviewedCandidates(extras.sessionGroups, docSessionSet)
	}

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"plugin_id":       meta.ID,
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
		PluginID:        meta.ID,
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
	if err := auditFeedTmpl.Execute(w, map[string]any{
		"Meta":            meta,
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
		log.Printf("%s feed page: %v", meta.ID, err)
	}
}

func (s *Server) auditSettingsPage(w http.ResponseWriter, r *http.Request, pluginID string) {
	meta := metaForAuditPlugin(pluginID)
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/"+meta.ID+"/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, meta.ID+"_settings")
	plugSub, hasSub := subMap[meta.ID]
	if !hasSub || !plugSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "subscribe to "+meta.Name+" in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, meta.ID, plugSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, meta.ID, p.Email, now)

	if wantsJSON(r) {
		effDepth := plugSub.EffectiveAnalysisDepth()
		writeJSON(w, http.StatusOK, map[string]any{
			"plugin_id":        meta.ID,
			"subscription":     plugSub,
			"org_enabled":      plugSub.Enabled,
			"trigger_mode":     plugSub.TriggerMode,
			"analysis_depth":   effDepth,
			"credit_cost":      tenant.PluginCreditCostForDepth(meta.ID, effDepth),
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
	effDepth := plugSub.EffectiveAnalysisDepth()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := auditSettingsTmpl.Execute(w, map[string]any{
		"Meta":               meta,
		"Org":                org,
		"PlanName":           s.effectivePlan(org).Name,
		"Subbar":             subbar,
		"Sub":                plugSub,
		"TriggerModeLabel":   triggerModeLabel(plugSub.TriggerMode),
		"AnalysisDepth":      effDepth,
		"AnalysisDepthLabel": analysisDepthLabel(effDepth),
		"StandardCredits":    tenant.PluginCreditCost(meta.ID),
		"DeepCredits":        tenant.PluginCreditCostForDepth(meta.ID, tenant.AnalysisDepthDeep),
		"CanManageOrg":       canManageOrg,
		"IsTeamAdmin":        isTeamAdmin,
		"Teams":              teamsView,
		"Squads":             squadsView,
		"EffectiveForMe":     effMe,
		"BlockedReason":      blockedReason,
		"Notice":             marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":             s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("%s settings page: %v", meta.ID, err)
	}
}

func (s *Server) resolveAuditDocumentForRead(w http.ResponseWriter, r *http.Request, pluginID, id string, isHTML bool) (doc tenant.AuditDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	meta := metaForAuditPlugin(pluginID)
	if s.checkDisabledSession(w, r) {
		return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetAuditDocument(r.Context(), p, meta.ID, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, meta.ID)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "subscribe to "+meta.Name+" in Session Marketplace")
				}
				return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This "+meta.Name+" report is not shared with you")
			}
			return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicAuditDocument(r.Context(), meta.ID, id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, meta.ID); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This "+meta.Name+" report is not shared with you")
			}
			return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this "+meta.Name+" report")
			return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, meta.ID)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "subscribe to "+meta.Name+" in Session Marketplace")
		}
		return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.AuditDocExistsInOrg(r.Context(), p.OrgID, meta.ID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This "+meta.Name+" report is not shared with you")
		}
		return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
	}
	if _, quotaMsg, lazyOK := s.tryLazyQueuePluginLink(r.Context(), p, meta.ID, id, now); lazyOK {
		if got, gerr := s.accounts.GetAuditDocument(r.Context(), p, meta.ID, id); gerr == nil {
			return got, p, true, true, true
		}
	} else if quotaMsg != "" {
		s.writePluginQuotaExceeded(w, r, meta.ID, quotaMsg)
		return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.AuditDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) auditDocPage(w http.ResponseWriter, r *http.Request, pluginID string) {
	meta := metaForAuditPlugin(pluginID)
	raw := strings.TrimSpace(r.PathValue("id"))
	format := "html"
	id := raw
	switch {
	case strings.HasSuffix(raw, ".attestation.json"):
		format = "attestation"
		id = strings.TrimSuffix(raw, ".attestation.json")
	case strings.HasSuffix(raw, ".json"):
		format = "json"
		id = strings.TrimSuffix(raw, ".json")
	case strings.HasSuffix(raw, ".md"):
		format = "md"
		id = strings.TrimSuffix(raw, ".md")
	case wantsJSON(r):
		format = "json"
	}

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveAuditDocumentForRead(w, r, meta.ID, id, format == "html")
	if !ok {
		return
	}

	var sa auditplugins.StructuredAudit
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sa)
	rewriteAuditVisualURLs(doc, &sa)
	diagramSVG := template.HTML(auditplugins.RenderDiagramSVG(sa.Diagram))

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	shPath := auditSharePath(doc)
	shareURL := strings.TrimRight(s.base(r), "/") + shPath
	enforcedRedaction := doc.Visibility != contract.VisPrivate
	collab, hyd := s.collabForAudit(r, p, hasPrincipal, inSameOrg, doc)

	switch format {
	case "attestation":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, nonEmptyStr(doc.AttestationJSON, "{}"))
		return
	case "json":
		writeJSON(w, http.StatusOK, map[string]any{
			"document":           doc,
			"structured":         sa,
			"share_url":          shareURL,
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
		_, _ = io.WriteString(w, doc.Markdown)
		return
	}

	var subbar marketplaceSubbarData
	var org tenant.Org
	planName := ""
	headerSection := ""
	if inSameOrg && sameOrgSub {
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, meta.ID)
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
	if err := auditDocTmpl.Execute(w, map[string]any{
		"SEOHead":             buildPluginDocSEO(w, doc.Visibility, doc.Title, meta.SingularTitle, doc.Verdict, shareURL),
		"Meta":                meta,
		"Org":                 org,
		"PlanName":            planName,
		"ShowSubbar":          inSameOrg && sameOrgSub,
		"InSameOrg":           inSameOrg,
		"CanManage":           canManage,
		"EnforcedRedaction":   enforcedRedaction,
		"Subbar":              subbar,
		"Collab":              collab,
		"Doc":                 doc,
		"DocIsDeep":           s.isDeepVertexModel(doc.VertexModel),
		"DefaultDepth":        defaultDepth,
		"DefaultDepthCredits": tenant.PluginCreditCostForDepth(meta.ID, defaultDepth),
		"AltDepth":            altDepth,
		"AltDepthCredits":     tenant.PluginCreditCostForDepth(meta.ID, altDepth),
		"SA":                  sa,
		"DiagramSVG":          diagramSVG,
		"VerdictClass":        auditVerdictClass(doc.Verdict, doc.Status),
		"ScoreClass":          auditScoreClass(doc.Score, doc.Status),
		"RepoDisplay":         formatRepoBranch(doc.GitRepo, doc.GitBranch),
		"ShareURL":            shareURL,
		"AttestHref":          shPath + ".attestation.json",
		"SessionHref":         tenant.SessionHrefForID(doc.SessionID),
		"GenerateHref":        "/app/marketplace/" + meta.ID + "/" + url.PathEscape(doc.SessionID) + "/generate",
		"PatchHref":           "/app/marketplace/" + meta.ID + "/" + url.PathEscape(doc.SessionID),
		"Header":              s.publicPluginHeader(r, headerSection, meta.ID, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("%s doc page: %v", meta.ID, err)
	}
}

func (s *Server) ensureAuditDocRedactionsBaked(ctx context.Context, doc *tenant.AuditDocument) {
	if s == nil || s.store == nil || doc == nil {
		return
	}
	var sa auditplugins.StructuredAudit
	if err := json.Unmarshal([]byte(doc.SectionsJSON), &sa); err != nil || len(sa.VisualEvidence) == 0 {
		return
	}
	var redMap map[string]string
	_ = json.Unmarshal([]byte(doc.RedactedFramesJSON), &redMap)
	if redMap == nil {
		redMap = map[string]string{}
	}
	changed := false
	for _, vf := range sa.VisualEvidence {
		refKey := auditplugins.FrameRefKey(vf.RunID, vf.BranchID, vf.Seq)
		if existingKey := redMap[refKey]; existingKey != "" {
			if b, err := s.store.GetBytes(ctx, existingKey); err == nil && len(b) > 0 {
				continue
			}
		}
		rawBytes, _, err := s.ensureFrameThumb(ctx, vf.RunID, vf.BranchID, vf.Seq)
		if err != nil || len(rawBytes) == 0 {
			continue
		}
		boxes := vf.PIIBoxes
		if len(boxes) == 0 {
			boxes = []auditplugins.NormalizedBox{{X: 0.91, Y: 0.005, W: 0.085, H: 0.068, Tag: "Account chrome"}}
		}
		baked, berr := auditplugins.BakeRedactedJPEG(rawBytes, boxes)
		if berr != nil || len(baked) == 0 {
			continue
		}
		objKey := auditplugins.RedactedObjectKey(doc.PluginID, doc.OrgID, doc.SessionID, doc.SessionRevision, vf.RunID, vf.BranchID, vf.Seq)
		if perr := s.store.PutBytes(ctx, objKey, baked); perr == nil {
			redMap[refKey] = objKey
			changed = true
		}
	}
	if changed {
		if rawJSON, merr := json.Marshal(redMap); merr == nil {
			doc.RedactedFramesJSON = string(rawJSON)
			_ = s.accounts.UpdateAuditRedactedFrames(ctx, doc.OrgID, doc.PluginID, doc.SessionID, doc.RedactedFramesJSON)
		}
	}
}

func (s *Server) serveBakedRedactedAuditFrame(ctx context.Context, w http.ResponseWriter, doc tenant.AuditDocument, runID, branch string, seq int, boxes []auditplugins.NormalizedBox) {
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

	// Bake on-demand if missing from storage, then persist. Never fall back to raw pixels!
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
	objKey := auditplugins.RedactedObjectKey(doc.PluginID, doc.OrgID, doc.SessionID, doc.SessionRevision, runID, branch, seq)
	if perr := s.store.PutBytes(ctx, objKey, baked); perr == nil {
		redMap[refKey] = objKey
		if rawJSON, merr := json.Marshal(redMap); merr == nil {
			_ = s.accounts.UpdateAuditRedactedFrames(ctx, doc.OrgID, doc.PluginID, doc.SessionID, string(rawJSON))
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("X-23step-Redacted", "baked")
	_, _ = w.Write(baked)
}

func (s *Server) auditDocThumb(w http.ResponseWriter, r *http.Request, pluginID string) {
	doc, _, _, _, ok := s.resolveAuditDocumentForRead(w, r, pluginID, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	boxes, allowed := auditDocFrameBoxes(doc.SectionsJSON, runID, seq)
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
		s.serveBakedRedactedAuditFrame(r.Context(), w, doc, runID, branch, seq, boxes)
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

func (s *Server) auditDocFrame(w http.ResponseWriter, r *http.Request, pluginID string) {
	doc, _, _, _, ok := s.resolveAuditDocumentForRead(w, r, pluginID, r.PathValue("id"), false)
	if !ok {
		return
	}
	runID := strings.TrimSpace(r.PathValue("run"))
	seq, err := strconv.Atoi(r.PathValue("seq"))
	boxes, allowed := auditDocFrameBoxes(doc.SectionsJSON, runID, seq)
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
		s.serveBakedRedactedAuditFrame(r.Context(), w, doc, runID, branch, seq, boxes)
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

func (s *Server) patchAuditDoc(w http.ResponseWriter, r *http.Request, pluginID string) {
	meta := metaForAuditPlugin(pluginID)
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

	updated, err := s.accounts.SetAuditAccess(r.Context(), p, meta.ID, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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
		s.ensureAuditDocRedactionsBaked(r.Context(), &updated)
	}

	s.notifyLive(p.OrgID, meta.ID+"_updated", updated.SessionID)
	shPath := auditSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin_id":          meta.ID,
		"session_id":         updated.SessionID,
		"share_id":           updated.ShareID,
		"plugin_url":         baseURL + "/app/marketplace/" + meta.ID + "/" + url.PathEscape(updated.SessionID),
		"share_url":          baseURL + shPath,
		"visibility":         updated.Visibility,
		"discoverability":    updated.Discoverability,
		"enforced_redaction": updated.Visibility != contract.VisPrivate,
	})
}

func (s *Server) checkPluginRequestAllowed(ctx context.Context, p tenant.Principal, pluginID, ownerEmail string, now time.Time) (bool, string) {
	en, reason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, pluginID, ownerEmail, now)
	if !en {
		return false, reason
	}
	if p.Email != "" && !strings.EqualFold(p.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
		if callerEn, callerReason := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, pluginID, p.Email, now); !callerEn {
			return false, callerReason
		}
	}
	return true, ""
}

func (s *Server) auditRequestOnDemand(w http.ResponseWriter, r *http.Request, pluginID string) {
	meta := metaForAuditPlugin(pluginID)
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
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, meta.ID)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, meta.Name+" subscription required")
		return
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(meta.ID, reqDepth, sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, meta.ID, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, meta.ID, creditMsg)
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
	if allowed, reason := s.checkPluginRequestAllowed(r.Context(), p, meta.ID, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertAuditDocument(r.Context(), tenant.AuditDocument{
		OrgID:           p.OrgID,
		PluginID:        meta.ID,
		SessionID:       sessionID,
		Status:          tenant.LastLookStatusQueued,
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
	s.notifyLive(p.OrgID, meta.ID+"_queued", sessionID)

	orgID := p.OrgID
	sidCopy := sessionID
	depthCopy := effectiveDepth
	go func() {
		time.Sleep(120 * time.Millisecond)
		bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if s.mpEngine != nil {
			_, _, _ = s.mpEngine.DispatchSessionWithDepth(bgCtx, orgID, sidCopy, marketplace.TriggerOnDemand, meta.ID, depthCopy, true)
		}
	}()

	targetHref := "/app/marketplace/" + meta.ID + "/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"plugin_id":  meta.ID,
			"session_id": sessionID,
			"status":     tenant.LastLookStatusQueued,
			"url":        targetHref,
			"message":    meta.Name + " queued — your report will be ready soon.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) auditGenerateNow(w http.ResponseWriter, r *http.Request, pluginID string) {
	meta := metaForAuditPlugin(pluginID)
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
	if s.handleExternalPluginGenerate(w, r, p, meta.ID, sessionID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, meta.ID)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, meta.Name+" subscription required")
		return
	}
	effectiveDepth := tenant.ResolveAnalysisDepth(meta.ID, parseRequestedAnalysisDepth(r), sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, meta.ID, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, meta.ID, creditMsg)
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
	if allowed, reason := s.checkPluginRequestAllowed(r.Context(), p, meta.ID, sg.OwnerEmail, now); !allowed {
		writeErr(w, http.StatusForbidden, reason)
		return
	}

	_ = s.accounts.UpsertAuditDocument(r.Context(), tenant.AuditDocument{
		OrgID:           p.OrgID,
		PluginID:        meta.ID,
		SessionID:       sessionID,
		Status:          tenant.LastLookStatusQueued,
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
	s.notifyLive(p.OrgID, meta.ID+"_queued", sessionID)

	rev, _, err := s.mpEngine.DispatchSessionWithDepth(r.Context(), p.OrgID, sessionID, marketplace.TriggerOnDemand, meta.ID, effectiveDepth, true)
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetAuditDocument(r.Context(), p, meta.ID, sessionID); derr == nil {
			if doc.Status == tenant.LastLookStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/" + meta.ID + "/" + url.PathEscape(sessionID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetAuditDocument(r.Context(), p, meta.ID, sessionID)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"plugin_id":  meta.ID,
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

func (s *Server) populateListedSessionsAudit(ctx context.Context, p tenant.Principal, sessions []listedSession, now time.Time) {
	if s == nil || s.accounts == nil || p.OrgID == "" || len(sessions) == 0 {
		return
	}
	sids := make([]string, len(sessions))
	for i := range sessions {
		sids[i] = sessions[i].SessionID
	}

	populateOne := func(pluginID string) {
		sub, err := s.accounts.GetPluginSubscription(ctx, p.OrgID, pluginID)
		if err != nil || !sub.Active(now) {
			return
		}
		aMap := s.accounts.AuditStatusMap(ctx, p, pluginID, sids)
		callerAllowed := true
		if p.Email != "" && !s.accounts.CanManageAnyTeam(ctx, p.OrgID, p.Email) {
			callerAllowed, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, pluginID, p.Email, now)
		}
		ownerCache := map[string]bool{}
		for i := range sessions {
			sid := sessions[i].SessionID
			owner := strings.ToLower(strings.TrimSpace(sessions[i].OwnerEmail))
			ownerEn, seen := ownerCache[owner]
			if !seen {
				ownerEn, _ = s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, pluginID, owner, now)
				ownerCache[owner] = ownerEn
			}
			href := "/app/marketplace/" + pluginID + "/" + url.PathEscape(sid)
			if pluginID == tenant.PluginAegis {
				sessions[i].AegisSubscribed = true
				sessions[i].AegisEnabled = ownerEn && callerAllowed
				sessions[i].AegisHref = href
				if doc, ok := aMap[sid]; ok {
					sessions[i].AegisStatus = doc.Status
					sessions[i].AegisVerdict = doc.Verdict
					sessions[i].AegisScore = doc.Score
				}
			} else {
				sessions[i].AttestSubscribed = true
				sessions[i].AttestEnabled = ownerEn && callerAllowed
				sessions[i].AttestHref = href
				if doc, ok := aMap[sid]; ok {
					sessions[i].AttestStatus = doc.Status
					sessions[i].AttestVerdict = doc.Verdict
					sessions[i].AttestScore = doc.Score
				}
			}
		}
	}
	populateOne(tenant.PluginAegis)
	populateOne(tenant.PluginAttest)
}

var auditTemplateFuncs = template.FuncMap{
	"formatDiff": formatDiffHTML,
	"upper":      strings.ToUpper,
	"joinFW":     func(fws []string) string { return strings.Join(fws, ",") },
	"fwDisplay": func(code string) string {
		switch strings.ToUpper(strings.TrimSpace(code)) {
		case "OWASP":
			return "OWASP ASVS"
		case "ISO27001":
			return "ISO 27001:2022"
		case "SOC2":
			return "SOC 2 Type II"
		case "GDPR":
			return "GDPR"
		default:
			return code
		}
	},
	"auditTierLabel": func(t string) string {
		switch t {
		case auditplugins.TierCritical:
			return "Critical Surface"
		case auditplugins.TierUI:
			return "UI Surface"
		case auditplugins.TierTests:
			return "Tests / Docs"
		default:
			return t
		}
	},
}

const auditReaderScript = `<script>
(function () {
  // Audit access PATCH (Visibility + Discoverability)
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
  document.querySelectorAll("[data-audit-access]").forEach(function (box) {
    var patchURL = box.getAttribute("data-audit-patch-url") || "";
    var vSel = box.querySelector(".js-audit-vis");
    var dSel = box.querySelector(".js-audit-disc");
    var noteEl = box.querySelector("[data-audit-access-status]");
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

  // Policy Framework Lens filter (filters both Controls and Findings!)
  var fwBtns = document.querySelectorAll("[data-fw-lens]");
  fwBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var fw = (btn.getAttribute("data-fw-lens") || "ALL").toUpperCase();
      fwBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-control-fw]").forEach(function (row) {
        var rfw = (row.getAttribute("data-control-fw") || "").toUpperCase();
        row.hidden = !(fw === "ALL" || rfw === fw);
      });
      document.querySelectorAll("[data-finding-fws]").forEach(function (card) {
        var list = (card.getAttribute("data-finding-fws") || "").toUpperCase().split(",");
        card.hidden = !(fw === "ALL" || list.indexOf(fw) >= 0);
      });
    });
  });

  // Command category filter
  var cmdBtns = document.querySelectorAll("[data-cmd-filter]");
  cmdBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var cat = btn.getAttribute("data-cmd-filter") || "all";
      cmdBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-cmd-cat]").forEach(function (row) {
        row.hidden = !(cat === "all" || row.getAttribute("data-cmd-cat") === cat);
      });
    });
  });

  // Private owner toggle between Share-Safe Baked Redaction (?redacted=1) and Raw Private capture
  var redactToggleBtns = document.querySelectorAll("[data-visual-redact-mode]");
  redactToggleBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      var mode = btn.getAttribute("data-visual-redact-mode") || "redacted";
      redactToggleBtns.forEach(function (b) { b.classList.toggle("is-on", b === btn); });
      document.querySelectorAll("[data-audit-frame-img]").forEach(function (img) {
        var nextSrc = mode === "raw" ? img.getAttribute("data-raw-src") : img.getAttribute("data-redacted-src");
        if (nextSrc) img.src = nextSrc;
      });
      document.querySelectorAll("[data-audit-frame-link]").forEach(function (a) {
        var nextHref = mode === "raw" ? a.getAttribute("data-raw-href") : a.getAttribute("data-redacted-href");
        if (nextHref) a.href = nextHref;
      });
    });
  });

  // Interactive SVG Threat Model / Data-Flow node inspector
  var nodeBar = document.getElementById("audit-node-inspector");
  document.querySelectorAll("[data-audit-node]").forEach(function (g) {
    g.style.cursor = "pointer";
    g.addEventListener("click", function () {
      if (!nodeBar) return;
      var t = g.getAttribute("data-node-title") || "";
      var d = g.getAttribute("data-node-detail") || "";
      nodeBar.textContent = t + " · " + d;
      nodeBar.hidden = false;
    });
  });

  // Copy Attestation JSON
  var copyAttBtn = document.getElementById("copy-attestation-json-btn");
  var attSrc = document.getElementById("audit-raw-attestation");
  if (copyAttBtn && attSrc) {
    copyAttBtn.addEventListener("click", function () {
      var txt = attSrc.value || attSrc.textContent || "";
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(txt).then(function () {
          copyAttBtn.textContent = "Copied JSON!";
          setTimeout(function () { copyAttBtn.textContent = "Copy Attestation JSON"; }, 1800);
        });
      }
    });
  }
})();
</script>`

var auditFeedTmpl = template.Must(template.New("audit_feed").Funcs(auditTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Meta.Name}} · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>{{.Meta.PluralTitle}}</span></h1>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">{{.Meta.HeroSub}}</span>
      </div>
    </div>
    <nav class="steps-views" aria-label="{{.Meta.Name}} feed scope">
      <div class="seg" role="group">
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </nav>
  </div>
  <form class="steps-search" method="GET" action="/app/marketplace/{{.Meta.ID}}" role="search">
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search {{.Meta.Name}} reports by title, verdict, framework (SOC 2, GDPR, OWASP, ISO 27001), repo, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Visibility}} is-active{{end}}"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public (share-safe redacted)</option></select></label>
      <label class="facet-pill{{if .Discoverability}} is-active{{end}}"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-lastlook-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="audit-authors" placeholder="Owner email" autocomplete="off" aria-label="Author"></label>
      <datalist id="audit-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
    </div>
  </form>
</section>

{{if .Candidates}}
<section class="card mp-candidates-card">
  <div class="mp-candidates-head">
    <strong>Completed sessions ready for {{.Meta.Name}}</strong>
    <span class="muted">Run {{.Meta.Name}} on demand across your 7-day completed-session stream</span>
  </div>
  <div class="mp-candidates-list">
    {{range .Candidates}}
    <div class="mp-candidate-row">
      <div class="mp-candidate-info">
        <a href="/app/sessions/{{.SessionID}}"><strong>{{.Title}}</strong></a>
        <span class="muted"><code>{{.SessionID}}</code>{{if .RepoLabel}} · {{.RepoLabel}}{{end}} · {{.RunCount}} run(s) · {{.UpdatedAt}}</span>
      </div>
      <form method="POST" action="/app/marketplace/{{$.Meta.ID}}/{{.SessionID}}/generate">
        <button class="ghost btn btn-xs lastlook-trigger-btn" type="submit" title="{{$.Meta.TriggerTip}}" data-plugin-tip="{{$.Meta.TriggerTip}}">{{$.Meta.Icon}} {{$.Meta.ActionVerb}}</button>
      </form>
    </div>
    {{end}}
  </div>
</section>
{{end}}

{{if not .Items}}
<section class="card empty">
  <h2>No {{.Meta.Name}} reports yet</h2>
  <p class="muted">Completed sessions appear here automatically based on your trigger mode, or click <strong>{{.Meta.Icon}} {{.Meta.ActionVerb}}</strong> on any session in <a href="/app/sessions">Sessions</a>.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          {{if eq .Status "ready"}}<span class="audit-score-pill {{.ScoreClass}}" title="Numeric {{$.Meta.Name}} score (0–100)">{{.Score}} / 100</span>{{end}}
          <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Status "ready"}}{{.Verdict}}{{else if eq .Status "failed"}}Failed{{else}}⟳ Analyzing…{{end}}</span>
          {{range .Frameworks}}<span class="chip chip-fw">{{fwDisplay .}}</span>{{end}}
          {{if gt .CriticalCount 0}}<span class="chip chip-must-read">{{.CriticalCount}} critical diff(s)</span>{{end}}
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          <span class="chip chip-vis chip-vis-{{.Visibility}}">{{.Visibility}}{{if ne .Visibility "private"}} · PII redacted{{end}}</span>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if .CanManage}}
        <div class="session-access-controls lastlook-access-controls" data-audit-access="{{.SessionID}}" data-audit-patch-url="/app/marketplace/{{$.Meta.ID}}/{{.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm" title="{{$.Meta.Name}} link access — sharing beyond Private enforces baked pixel PII redaction">
            <span class="ctrl-label">Visibility</span>
            <select class="js-audit-vis" aria-label="{{$.Meta.Name}} visibility">
              <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm">
            <span class="ctrl-label">Discoverability</span>
            <select class="js-audit-disc" aria-label="{{$.Meta.Name}} discoverability">
              <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-audit-access-status hidden></span>
        </div>
        {{end}}
        <button type="button" class="ghost btn btn-xs js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy share-safe {{$.Meta.Name}} report URL" data-plugin-tip="Copy Link — Copy share-safe {{$.Meta.Name}} report URL">Copy Link</button>
        <a class="btn btn-xs" href="{{.Href}}" title="{{$.Meta.OpenTip}}" data-plugin-tip="{{$.Meta.OpenTip}}">Open {{$.Meta.Name}} →</a>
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
`+marketplaceModalScript+auditReaderScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var auditSettingsTmpl = template.Must(template.New("audit_settings").Funcs(auditTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Meta.Name}} Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/{{.Meta.ID}}">← Back to {{.Meta.PluralTitle}}</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>{{.Meta.Name}} Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure automatic session triggers and per-team / per-squad RBAC for {{.Meta.Name}}. Whenever a report is shared beyond <code>Private</code>, baked pixel PII redaction is enforced automatically on visual evidence.</p>
</section>

<section class="card stack-sm">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">Current: {{.TriggerModeLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/{{.Meta.ID}}/settings" class="stack-sm">
    <input type="hidden" name="action" value="trigger_mode">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "smart_auto"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="smart_auto"{{if eq .Sub.TriggerMode "smart_auto"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Smart Auto</strong>
          <span>Automatically run {{.Meta.Name}} on substantive completed sessions (multi-step runs, token usage, or visual captures).</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "push_or_pr"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="push_or_pr"{{if eq .Sub.TriggerMode "push_or_pr"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Push or Pull Request only</strong>
          <span>Only auto-run {{.Meta.Name}} when a session's concluding run executes <code>git push</code> or creates/merges a pull request.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "on_demand"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="on_demand"{{if eq .Sub.TriggerMode "on_demand"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>On-demand only</strong>
          <span>Never auto-trigger on completion; run {{.Meta.Name}} only when explicitly requested from Sessions or the Marketplace feed.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .Sub.TriggerMode "all_sessions"}} is-selected{{end}}">
        <input type="radio" name="trigger_mode" value="all_sessions"{{if eq .Sub.TriggerMode "all_sessions"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>All sessions</strong>
          <span>Run {{.Meta.Name}} on every completed session routed to your organization.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save trigger mode</button></div>
  </form>
  {{else}}
  <p class="muted">Trigger mode is currently <strong>{{.TriggerModeLabel}}</strong> (managed by organization admins).</p>
  {{end}}
</section>

<section class="card stack-sm" id="audit-depth-settings">
  <div class="subgroup-head">
    <h2>Analysis Depth</h2>
    <span class="badge">Current: {{.AnalysisDepthLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/{{.Meta.ID}}/settings" class="stack-sm">
    <input type="hidden" name="action" value="analysis_depth">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if ne .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="standard"{{if ne .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Standard ({{.StandardCredits}} credits)</strong>
          <span>Fast, balanced security and compliance evaluation for everyday sessions.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="deep"{{if eq .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Deep ({{.DeepCredits}} credits · 2× credits)</strong>
          <span>Deeper multi-file security reasoning for subtle authorization, injection, and boundary findings.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save analysis depth</button></div>
  </form>
  {{else}}
  <p class="muted">Analysis depth is currently <strong>{{.AnalysisDepthLabel}}</strong> (managed by organization admins).</p>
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
        <div class="muted" style="font-size:0.8rem">Master switch for {{.Meta.Name}} across the organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/{{.Meta.ID}}/settings">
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
        <form method="POST" action="/app/marketplace/plugins/{{$.Meta.ID}}/settings">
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
        <form method="POST" action="/app/marketplace/plugins/{{$.Meta.ID}}/settings">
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

var auditDocTmpl = template.Must(template.New("audit_doc").Funcs(auditTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Doc.Title}} · {{.Meta.SingularTitle}}</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/{{.Meta.ID}}">← All {{.Meta.PluralTitle}}</a> · {{else}}<span>{{.Meta.Icon}} 23step {{.Meta.SingularTitle}} · </span>{{end}}<code>{{.Doc.SessionID}}</code> · revision r{{.Doc.SessionRevision}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        {{if eq .Doc.Status "ready"}}<span class="audit-score-pill {{.ScoreClass}}" title="Numeric {{.Meta.Name}} score (0–100)">{{.Doc.Score}} / 100</span>{{end}}
        <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Doc.Status "ready"}}{{.Doc.Verdict}}{{else if eq .Doc.Status "failed"}}Analysis failed{{else}}⟳ Analyzing session…{{end}}</span>
        {{range .SA.Frameworks}}<span class="chip chip-fw">{{fwDisplay .}}</span>{{end}}
        {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        <span class="chip">{{.Doc.RunCount}} run(s) · {{.Doc.StepCount}} steps · {{.Doc.ScreenshotCount}} frames</span>
        <span class="chip chip-vis chip-vis-{{.Doc.Visibility}}">{{.Doc.Visibility}}</span>
      </div>
      <h1 style="margin:0">{{.Doc.Title}}</h1>
      {{if .SA.VerdictReason}}<p class="lastlook-verdict-reason">{{.SA.VerdictReason}}</p>{{end}}
      <p class="audit-redact-banner"{{if not .EnforcedRedaction}} hidden{{end}} data-redact-enforced-note>🔒 <strong>Share-Safe Pixel PII Redaction Enforced:</strong> Because this report is shared beyond <code>Private</code>, all visual captures serve irreversible baked pixel-masked, EXIF-stripped copies.</p>
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-audit-access="{{.Doc.SessionID}}" data-audit-patch-url="{{.PatchHref}}">
        <label class="ctrl-pill ctrl-pill-sm" title="Sharing beyond Private automatically enforces baked pixel PII masking on all visual captures">
          <span class="ctrl-label">Visibility</span>
          <select class="js-audit-vis" aria-label="{{.Meta.Name}} visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm">
          <span class="ctrl-label">Discoverability</span>
          <select class="js-audit-disc" aria-label="{{.Meta.Name}} discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-audit-access-status hidden></span>
      </div>
      {{end}}
      <button type="button" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy share-safe {{.Meta.Name}} report URL" data-plugin-tip="Copy Link — Copy share-safe {{.Meta.Name}} report URL">Copy Link</button>
      <button type="button" id="copy-lastlook-md-btn" class="ghost btn btn-sm" title="Copy Markdown — Copy full {{.Meta.Name}} report as Markdown" data-plugin-tip="Copy Markdown — Copy full {{.Meta.Name}} report as Markdown">Copy Markdown</button>
      <a class="ghost btn btn-sm" href="{{.AttestHref}}" target="_blank" rel="noopener" title="Attestation JSON — Export signed SHA-256 chain-of-custody JSON package" data-plugin-tip="Attestation JSON — Export signed SHA-256 chain-of-custody JSON package">Attestation JSON ↗</a>
      {{if .DocIsDeep}}<span class="badge" title="Generated with Deep analysis mode">✦ Deep</span>{{end}}
      {{if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}">
        <button type="submit" class="ghost btn btn-sm" title="Re-run — Re-evaluate {{.Meta.Name}} controls on the latest completed session steps ({{.DefaultDepthCredits}} cr)" data-plugin-tip="Re-run — Re-evaluate {{.Meta.Name}} controls on the latest completed session steps ({{.DefaultDepthCredits}} cr)">↻ Re-run</button>
      </form>
      <form method="POST" action="{{.GenerateHref}}">
        <input type="hidden" name="analysis_depth" value="{{.AltDepth}}">
        {{if eq .AltDepth "deep"}}
        <button type="submit" class="ghost btn btn-sm" title="Deep re-run — Re-run {{.Meta.Name}} with deeper multi-file security analysis ({{.AltDepthCredits}} credits)" data-plugin-tip="Deep re-run — Re-run {{.Meta.Name}} with deeper multi-file security analysis ({{.AltDepthCredits}} credits)">✦ Deep re-run ({{.AltDepthCredits}} cr)</button>
        {{else}}
        <button type="submit" class="ghost btn btn-sm" title="Standard re-run — Re-run {{.Meta.Name}} in fast Standard mode ({{.AltDepthCredits}} credits)" data-plugin-tip="Standard re-run — Re-run {{.Meta.Name}} in fast Standard mode ({{.AltDepthCredits}} credits)">Standard re-run ({{.AltDepthCredits}} cr)</button>
        {{end}}
      </form>
      <a class="btn btn-sm" href="{{.SessionHref}}" title="Session Replay — Open the underlying 23step session runs and timeline" data-plugin-tip="Session Replay — Open the underlying 23step session runs and timeline">Session Replay →</a>
      {{end}}
    </div>
  </div>
  {{if .SA.DiffTriage}}
  <div class="lastlook-triage-strip">
    <span class="lastlook-triage-kicker">Security Diff Triage</span>
    <div class="lastlook-triage-pills">
      {{range .SA.DiffTriage}}
      <a href="#sec-code-changes" class="lastlook-triage-pill is-{{.Tier}}" data-jump-diff-file="{{.File}}" title="{{.Summary}}">
        <span class="triage-tier-tag">{{.Badge}}</span>
        <code>{{.File}}</code>
        <span class="muted">+{{.LinesAdded}}/-{{.LinesRemoved}}</span>
      </a>
      {{end}}
    </div>
  </div>
  {{end}}
</section>

{{if ne .Doc.Status "ready"}}
<section class="card empty">
  {{if eq .Doc.Status "failed"}}
    <h2>{{.Meta.Name}} synthesis failed</h2>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  {{else}}
    <h2>Running {{.Meta.Name}} analysis…</h2>
    <p class="muted">Evaluating session telemetry and baking share-safe redacted keyframes. This page refreshes automatically.</p>
  {{end}}
</section>
{{else}}
<div class="lastlook-reader-layout">
  <aside class="lastlook-toc card" aria-label="Report sections">
    <div class="lastlook-toc-head">
      <span class="kicker">Contents</span>
      <div class="lastlook-toc-actions">
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-expand-all">Expand</button>
        <span class="muted">·</span>
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-collapse-all">Collapse</button>
      </div>
    </div>
    <a href="#sec-summary" data-toc-link="sec-summary"><span>1. Score &amp; Summary</span><small>{{.Doc.Score}}/100</small></a>
    <a href="#sec-controls" data-toc-link="sec-controls"><span>2. Framework Matrix</span><small>{{len .SA.Controls}}</small></a>
    <a href="#sec-findings" data-toc-link="sec-findings"><span>3. Findings &amp; Safeguards</span><small>{{len .SA.Findings}}</small></a>
    <a href="#sec-dlp" data-toc-link="sec-dlp"><span>4. 5-Channel DLP</span><small>{{len .SA.DLPChannels}}</small></a>
    <a href="#sec-visual" data-toc-link="sec-visual"><span>5. Redacted Visuals</span><small>{{len .SA.VisualEvidence}}</small></a>
    <a href="#sec-diagram" data-toc-link="sec-diagram"><span>6. Boundary Model</span></a>
    <a href="#sec-code-changes" data-toc-link="sec-code-changes"><span>7. Code Diffs</span><small>{{len .SA.CodeChanges}}</small></a>
    <a href="#sec-custody" data-toc-link="sec-custody"><span>8. Commands &amp; Custody</span><small>{{len .SA.Commands}}</small></a>
  </aside>

  <div class="lastlook-sections stack">
    <section id="sec-summary" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>1. Executive Summary &amp; Scorecards</h2></div>
        <span class="lastlook-sec-summary">{{.Doc.Score}} / 100 · {{.Doc.Verdict}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p class="lastlook-lead">{{.SA.Summary}}</p>
        {{if .SA.KPIs}}
        <div class="audit-kpi-grid">
          {{range .SA.KPIs}}
          <a class="audit-kpi-card is-{{.Severity}}" href="#{{.JumpSec}}">
            <div class="audit-kpi-top"><span class="kicker">{{.Label}}</span><span class="lastlook-sev-badge">{{.Badge}}</span></div>
            <strong>{{.Headline}}</strong>
            <span class="muted">{{.Detail}}</span>
          </a>
          {{end}}
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-controls" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>2. Policy Framework Lens &amp; Control Matrix</h2></div>
        <span class="lastlook-sec-summary">{{len .SA.Controls}} controls</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-subtoolbar" role="group" aria-label="Filter by framework">
          <div class="lastlook-diff-filters">
            <button type="button" class="lastlook-pill-btn is-on" data-fw-lens="ALL">All Frameworks</button>
            {{range .SA.Frameworks}}
            <button type="button" class="lastlook-pill-btn" data-fw-lens="{{.}}">{{fwDisplay .}}</button>
            {{end}}
          </div>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Framework</th><th>Control</th><th>Status</th><th>Requirement</th><th>Session Evidence</th></tr></thead>
            <tbody>
              {{range .SA.Controls}}
              <tr data-control-fw="{{.Framework}}">
                <td><span class="chip chip-fw">{{fwDisplay .Framework}}</span></td>
                <td><code>{{.ControlID}}</code></td>
                <td><span class="lastlook-verdict-pill {{if eq .Status "Pass"}}is-safe{{else if eq .Status "Fail"}}is-blocked{{else}}is-warn{{end}}">{{.Status}}</span></td>
                <td><strong>{{.Requirement}}</strong></td>
                <td>{{.Evidence}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
      </div>
    </section>

    <section id="sec-findings" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>3. Findings &amp; Verified Safeguards</h2></div>
        <span class="lastlook-sec-summary">{{len .SA.Findings}} items</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-subtoolbar" role="group">
          <div class="lastlook-diff-filters">
            <button type="button" class="lastlook-pill-btn is-on" data-finding-filter="all">All ({{len .SA.Findings}})</button>
            <button type="button" class="lastlook-pill-btn" data-finding-filter="risk">Advisories &amp; Risks</button>
            <button type="button" class="lastlook-pill-btn" data-finding-filter="verified">Verified Safeguards</button>
          </div>
        </div>
        <div class="lastlook-findings-grid">
          {{range .SA.Findings}}
          <div class="lastlook-finding-card is-{{.Severity}}" data-finding-sev="{{.Severity}}" data-finding-fws="{{joinFW .Frameworks}}">
            <div class="lastlook-finding-head">
              <span class="lastlook-sev-badge">{{upper .Severity}}</span>
              <span class="lastlook-finding-cat">{{.ControlRefs}}</span>
            </div>
            <h3>{{.Title}}</h3>
            <p>{{.Evidence}}</p>
            {{if and .Remediation (ne .Severity "verified")}}<p class="audit-remediation"><strong>Remediation:</strong> {{.Remediation}}</p>{{end}}
          </div>
          {{end}}
        </div>
      </div>
    </section>

    <section id="sec-dlp" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>4. 5-Channel DLP &amp; Confidentiality Audit</h2></div>
        <span class="lastlook-sec-summary">{{.SA.Attestation.LiveSecretsLeaked}} leaked secrets</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Telemetry Channel</th><th>Volume</th><th>DLP Status</th><th>Inspection Detail</th></tr></thead>
            <tbody>
              {{range .SA.DLPChannels}}
              <tr>
                <td><strong>{{.Channel}}</strong></td>
                <td><code>{{.Volume}}</code></td>
                <td><span class="lastlook-verdict-pill {{if eq .Severity "verified"}}is-safe{{else if eq .Severity "high"}}is-blocked{{else}}is-warn{{end}}">{{.Status}}</span></td>
                <td>{{.Detail}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
      </div>
    </section>

    <section id="sec-visual" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>5. Share-Safe Visual Evidence &amp; Baked Pixel Redaction</h2></div>
        <span class="lastlook-sec-summary">{{len .SA.VisualEvidence}} keyframe(s)</span>
      </div>
      <div class="lastlook-sec-body">
        {{if .SA.VisualEvidence}}
        <div class="lastlook-subtoolbar">
          <span class="muted" style="font-size:0.82rem">{{if .EnforcedRedaction}}🔒 Shared report — serving baked pixel-redacted, EXIF-stripped JPEGs only.{{else}}Previewing share-safe baked pixel redaction (toggle Raw Private View while Visibility is Private).{{end}}</span>
          {{if not .EnforcedRedaction}}
          <div class="lastlook-diff-filters" role="group" aria-label="Redaction preview mode">
            <button type="button" class="lastlook-pill-btn is-on" data-visual-redact-mode="redacted">🔒 Share-Safe Redacted</button>
            <button type="button" class="lastlook-pill-btn" data-visual-redact-mode="raw">Raw Private View</button>
          </div>
          {{end}}
        </div>
        <div class="lastlook-proof-grid">
          {{range .SA.VisualEvidence}}
          <figure class="lastlook-proof-card">
            <a href="{{.RedactedFull}}" data-audit-frame-link data-redacted-href="{{.RedactedFull}}" data-raw-href="{{.FullPath}}" target="_blank" rel="noopener">
              <img src="{{.RedactedThumb}}" data-audit-frame-img data-redacted-src="{{.RedactedThumb}}" data-raw-src="{{.ThumbPath}}" alt="{{.Label}}" loading="lazy" width="640">
            </a>
            <figcaption>
              <strong>{{.Label}}</strong>
              <span>{{.PIIStatus}}</span>
            </figcaption>
          </figure>
          {{end}}
        </div>
        {{else}}
        <p class="muted">No visual captures were recorded in this session; security &amp; compliance evaluation relied on OTLP traces, diffs, and shell logs.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-diagram" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>6. {{.SA.Diagram.Title}}</h2></div>
        <span class="lastlook-sec-summary">Interactive SVG</span>
      </div>
      <div class="lastlook-sec-body">
        <div class="lastlook-diagram-bar">
          <p class="muted" style="margin:0">{{.SA.Diagram.Caption}}</p>
          {{if .DiagramSVG}}
          <div class="lastlook-zoom-ctrls" role="group">
            <button type="button" class="ghost btn btn-xs" data-diag-zoom="-0.2">−</button>
            <button type="button" class="ghost btn btn-xs" data-diag-reset>100%</button>
            <button type="button" class="ghost btn btn-xs" data-diag-zoom="0.2">+</button>
          </div>
          {{end}}
        </div>
        {{if .DiagramSVG}}
        <div class="lastlook-diagram-wrap"><div class="lastlook-diagram-inner" data-diagram-canvas>{{.DiagramSVG}}</div></div>
        <p id="audit-node-inspector" class="audit-node-note" hidden></p>
        {{end}}
      </div>
    </section>

    <section id="sec-code-changes" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>7. Security-Triaged Code Diffs</h2></div>
        <span class="lastlook-sec-summary">{{len .SA.CodeChanges}} file(s)</span>
      </div>
      <div class="lastlook-sec-body">
        {{if .SA.CodeChanges}}
        <div class="lastlook-subtoolbar">
          <div class="lastlook-diff-filters" role="group">
            <button type="button" class="lastlook-pill-btn is-on" data-diff-filter="all">All ({{len .SA.CodeChanges}})</button>
            <button type="button" class="lastlook-pill-btn" data-diff-filter="critical">Critical Surface</button>
            <button type="button" class="lastlook-pill-btn" data-diff-filter="ui">UI Surface</button>
            <button type="button" class="lastlook-pill-btn" data-diff-filter="tests">Tests &amp; Docs</button>
          </div>
          <div class="row">
            <button type="button" class="ghost btn btn-xs" data-diffs-expand-all>Expand all</button>
            <button type="button" class="ghost btn btn-xs" data-diffs-collapse-all>Collapse all</button>
          </div>
        </div>
        <div class="stack-sm">
          {{range .SA.CodeChanges}}
          <div class="lastlook-diff-block{{if eq .Tier "tests"}} is-collapsed{{end}}" data-diff-card data-diff-tier="{{.Tier}}" data-diff-file="{{.File}}">
            <div class="lastlook-diff-filehead" data-diff-toggle role="button" tabindex="0" aria-expanded="{{if eq .Tier "tests"}}false{{else}}true{{end}}">
              <span class="lastlook-sec-caret">▾</span>
              <span class="triage-tier-tag is-{{.Tier}}">{{.Badge}}</span>
              <code>{{.File}}</code>
              <span class="muted">{{.Summary}}</span>
              <div class="lastlook-diff-actions" style="margin-left:auto">
                {{if .StepHref}}<a class="ghost btn btn-xs" href="{{.StepHref}}" data-stop-prop>Step →</a>{{end}}
              </div>
            </div>
            {{if .DiffHunk}}<div class="lastlook-diff-body"><pre class="lastlook-diff-pre"><code>{{formatDiff .DiffHunk}}</code></pre></div>{{end}}
          </div>
          {{end}}
        </div>
        {{else}}
        <p class="muted">No file-mutation tool calls were recorded in this session.</p>
        {{end}}
      </div>
    </section>

    <section id="sec-custody" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>8. Command Governance &amp; SHA-256 Chain of Custody</h2></div>
        <span class="lastlook-sec-summary">Digest {{.SA.Attestation.SessionDigestSHA}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if .SA.Commands}}
        <div class="lastlook-subtoolbar">
          <div class="lastlook-diff-filters" role="group">
            <button type="button" class="lastlook-pill-btn is-on" data-cmd-filter="all">All Cmds ({{len .SA.Commands}})</button>
            <button type="button" class="lastlook-pill-btn" data-cmd-filter="privileged">Privileged / Git</button>
            <button type="button" class="lastlook-pill-btn" data-cmd-filter="tests">Verification Suites</button>
            <button type="button" class="lastlook-pill-btn" data-cmd-filter="nonzero">Non-Zero Exits</button>
          </div>
        </div>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Run · Step</th><th>Classification</th><th>Command</th><th>Exit</th><th>Governance Assessment</th></tr></thead>
            <tbody>
              {{range .SA.Commands}}
              <tr data-cmd-cat="{{.Category}}">
                <td><code>{{.RunStep}}</code></td>
                <td><span class="chip">{{.Label}}</span></td>
                <td><code>{{.Command}}</code></td>
                <td><code>{{.ExitCode}}</code></td>
                <td>{{.Assessment}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}

        {{if .SA.RunMatrix}}
        <h3 style="margin:12px 0 4px">Session Run Custody Ledger</h3>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Run</th><th>Role</th><th>Model</th><th>Duration</th><th>Steps</th><th>Frames</th><th>Outcome</th></tr></thead>
            <tbody>
              {{range .SA.RunMatrix}}
              <tr>
                <td><a href="{{.StepHref}}"><strong>{{.RunLabel}}</strong></a></td>
                <td>{{.Role}}</td>
                <td><code>{{.Model}}</code></td>
                <td>{{.Duration}}</td>
                <td>{{.Steps}}</td>
                <td>{{.Frames}}</td>
                <td><code>{{.Outcome}}</code></td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}

        <div class="subgroup-head" style="margin-top:12px">
          <h3 style="margin:0">Cryptographic Attestation Package (<code>{{.SA.Attestation.Schema}}</code>)</h3>
          <button type="button" id="copy-attestation-json-btn" class="ghost btn btn-xs">Copy Attestation JSON</button>
        </div>
        <pre class="lastlook-diff-pre" style="border:1px solid var(--line);border-radius:8px"><code>{{.Doc.AttestationJSON}}</code></pre>
      </div>
    </section>
    `+pluginCollabSectionPartial+`
  </div>
</div>
<textarea id="lastlook-raw-markdown" hidden readonly>{{.Doc.Markdown}}</textarea>
<textarea id="audit-raw-attestation" hidden readonly>{{.Doc.AttestationJSON}}</textarea>
{{end}}
</main>
`+marketplaceModalScript+auditReaderScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
