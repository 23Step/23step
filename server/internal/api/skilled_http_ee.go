//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/23Step/23step/server/ee/skilled"
	"github.com/23Step/23step/server/internal/tenant"
)

func skilledVerdictClass(verdict, status string) string {
	if status != tenant.SkilledStatusReady {
		if status == tenant.SkilledStatusFailed {
			return "is-blocked"
		}
		return "is-pending"
	}
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case "ready to install":
		return "is-safe"
	case "repo-scoped skill":
		return "is-review"
	case "review inputs":
		return "is-warn"
	default:
		return "is-review"
	}
}

func skilledScoreClass(score int, status string) string {
	if status != tenant.SkilledStatusReady {
		return "is-pending"
	}
	switch {
	case score >= 85:
		return "is-safe"
	case score >= 70:
		return "is-review"
	case score >= 50:
		return "is-warn"
	default:
		return "is-blocked"
	}
}

func skilledSharePath(doc tenant.SkilledDocument) string {
	if strings.TrimSpace(doc.ShareID) != "" {
		return "/k/" + strings.TrimSpace(doc.ShareID)
	}
	return "/app/marketplace/skilled/" + url.PathEscape(doc.SessionID)
}

func newMultiSkillDocID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "skill_" + hex.EncodeToString(b[:])
}

type skilledPickerSession struct {
	SessionID        string `json:"session_id"`
	Title            string `json:"title"`
	RepoLabel        string `json:"repo_label,omitempty"`
	Harness          string `json:"harness,omitempty"`
	Model            string `json:"model,omitempty"`
	OwnerEmail       string `json:"owner_email,omitempty"`
	IsMine           bool   `json:"is_mine"`
	RunCount         int    `json:"run_count"`
	UpdatedAt        string `json:"updated_at"`
	HasExistingSkill bool   `json:"has_existing_skill,omitempty"`
	ExistingSkillURL string `json:"existing_skill_url,omitempty"`
	SearchText       string `json:"-"`
}

type skilledFeedItem struct {
	tenant.SkilledDocument
	Href           string
	ShareHref      string
	ShareURL       string
	MarkdownHref   string
	DownloadHref   string
	SessionHref    string
	VerdictClass   string
	ScoreClass     string
	ScopeLabel     string
	RepoDisplay    string
	UpdatedDisplay string
	CanManage      bool
	IsMultiSession bool
}

func (s *Server) skilledFeedPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/skilled")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginSkilled)
	plugSub, hasSub := subMap[tenant.PluginSkilled]
	if !hasSub || !plugSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "enable Skilled in Session Marketplace to access this plugin")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	q := r.URL.Query()
	author := strings.TrimSpace(q.Get("author"))
	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	switch view {
	case "squad", "team", "org", "mine", "all":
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

	var (
		docs           []tenant.SkilledDocument
		pickerGroups   []tenant.SessionGroup
		authors        []string
		org            tenant.Org
		listErr        error
		effMe          bool
		blockedReason  string
	)
	runConcurrent(
		func() {
			docs, listErr = s.accounts.ListSkilledDocuments(r.Context(), p, tenant.SkilledFilter{
				View:            view,
				Query:           query,
				Visibility:      visibility,
				Discoverability: discoverability,
				Author:          author,
				Limit:           80,
				SummaryOnly:     !isJSON,
			})
		},
		func() {
			pickerGroups, _ = s.accounts.ListAccessibleCompletedSessionsForSkilled(r.Context(), p, 60)
		},
		func() {
			effMe, blockedReason = s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginSkilled, p.Email, now)
		},
		func() {
			if !isJSON {
				authors, _ = s.accounts.ListPluginDocumentAuthors(r.Context(), p, tenant.PluginSkilled)
			}
		},
		func() {
			if !isJSON {
				org, _ = s.accounts.Org(r.Context(), p.OrgID)
			}
		},
	)
	if listErr != nil {
		s.failPage(w, r, listErr)
		return
	}

	callerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	canManageOrg := subbar.CanManageOrg
	baseURL := strings.TrimRight(s.base(r), "/")

	items := make([]skilledFeedItem, 0, len(docs))
	docSessionSet := make(map[string]bool, len(docs))
	for _, d := range docs {
		docSessionSet[d.SessionID] = true
		shPath := skilledSharePath(d)
		scopeLabel := "Repository"
		if d.RecommendedScope == skilled.ScopeGlobal {
			scopeLabel = "Global"
		}
		sessHref := ""
		if d.SourceSessionCount <= 1 && !strings.HasPrefix(d.SessionID, "skill_") {
			sessHref = tenant.SessionHrefForID(d.SessionID)
		} else if len(d.SourceSessionIDs) > 0 {
			sessHref = tenant.SessionHrefForID(d.SourceSessionIDs[0])
		}
		items = append(items, skilledFeedItem{
			SkilledDocument: d,
			Href:            "/app/marketplace/skilled/" + url.PathEscape(d.SessionID),
			ShareHref:       shPath,
			ShareURL:        baseURL + shPath,
			MarkdownHref:    shPath + ".md",
			DownloadHref:    shPath + ".md?download=1",
			SessionHref:     sessHref,
			VerdictClass:    skilledVerdictClass(d.Verdict, d.Status),
			ScoreClass:      skilledScoreClass(d.QualityScore, d.Status),
			ScopeLabel:      scopeLabel,
			RepoDisplay:     formatRepoBranch(d.GitRepo, d.GitBranch),
			UpdatedDisplay:  formatShortDate(d.UpdatedAt),
			CanManage:       callerEmail != "" && (strings.EqualFold(callerEmail, d.OwnerEmail) || canManageOrg),
			IsMultiSession:  d.SourceSessionCount > 1,
		})
	}

	pickerSessions := make([]skilledPickerSession, 0, len(pickerGroups))
	for _, sg := range pickerGroups {
		repoLabel := formatRepoBranch(sg.GitRepo, sg.GitBranch)
		hasExisting := docSessionSet[sg.SessionID]
		existingURL := ""
		if hasExisting {
			existingURL = "/app/marketplace/skilled/" + url.PathEscape(sg.SessionID)
		}
		pickerSessions = append(pickerSessions, skilledPickerSession{
			SessionID:        sg.SessionID,
			Title:            nonEmptyStr(sg.Title, sg.SessionID),
			RepoLabel:        repoLabel,
			Harness:          sg.Harness,
			Model:            sg.Model,
			OwnerEmail:       sg.OwnerEmail,
			IsMine:           callerEmail == "" || strings.EqualFold(callerEmail, sg.OwnerEmail),
			RunCount:         sg.RunCount,
			UpdatedAt:        formatShortDate(sg.UpdatedAt),
			HasExistingSkill: hasExisting,
			ExistingSkillURL: existingURL,
			SearchText:       strings.ToLower(sg.Title + " " + sg.SessionID + " " + sg.GitRepo + " " + sg.GitBranch + " " + sg.Harness + " " + sg.OwnerEmail),
		})
	}

	defaultDepth := plugSub.EffectiveAnalysisDepth()
	stdCredits := tenant.PluginCreditCost(tenant.PluginSkilled)
	deepCredits := tenant.PluginCreditCostForDepth(tenant.PluginSkilled, tenant.AnalysisDepthDeep)
	defaultCredits := tenant.PluginCreditCostForDepth(tenant.PluginSkilled, defaultDepth)

	if isJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"plugin_id":         tenant.PluginSkilled,
			"on_demand_only":    true,
			"max_sessions":      skilled.MaxSourceSessions,
			"standard_credits":  stdCredits,
			"deep_credits":      deepCredits,
			"default_depth":     defaultDepth,
			"subscription":      plugSub,
			"view":              view,
			"visibility":        visibility,
			"discoverability":   discoverability,
			"documents":         docs,
			"sessions":          pickerSessions,
			"effective_for_me":  effMe,
			"blocked_reason":    blockedReason,
		})
		return
	}

	filter := auditFilterState{
		PluginID:        tenant.PluginSkilled,
		View:            view,
		Query:           query,
		Visibility:      visibility,
		Discoverability: discoverability,
		Author:          author,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := skilledFeedTmpl.Execute(w, map[string]any{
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
		"PickerSessions":  pickerSessions,
		"MaxSessions":     skilled.MaxSourceSessions,
		"DefaultDepth":    defaultDepth,
		"StandardCredits": stdCredits,
		"DeepCredits":     deepCredits,
		"DefaultCredits":  defaultCredits,
		"EffectiveForMe":  effMe,
		"BlockedReason":   blockedReason,
		"Notice":          marketplaceNoticeText(q.Get("sub")),
		"Header":          s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("skilled feed page: %v", err)
	}
}

func (s *Server) skilledSettingsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/skilled/settings")
	if !ok {
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, "skilled_settings")
	plugSub, hasSub := subMap[tenant.PluginSkilled]
	if !hasSub || !plugSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusPaymentRequired, "enable Skilled in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		return
	}

	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginSkilled, plugSub)
	effMe, blockedReason := s.accounts.IsPluginEnabledForUser(r.Context(), p.OrgID, tenant.PluginSkilled, p.Email, now)
	effDepth := plugSub.EffectiveAnalysisDepth()
	stdCredits := tenant.PluginCreditCost(tenant.PluginSkilled)
	deepCredits := tenant.PluginCreditCostForDepth(tenant.PluginSkilled, tenant.AnalysisDepthDeep)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"plugin_id":        tenant.PluginSkilled,
			"on_demand_only":   true,
			"subscription":     plugSub,
			"org_enabled":      plugSub.Enabled,
			"trigger_mode":     tenant.TriggerModeOnDemand,
			"analysis_depth":   effDepth,
			"credit_cost":      tenant.PluginCreditCostForDepth(tenant.PluginSkilled, effDepth),
			"standard_credits": stdCredits,
			"deep_credits":     deepCredits,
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
	if err := skilledSettingsTmpl.Execute(w, map[string]any{
		"Org":                org,
		"PlanName":           s.effectivePlan(org).Name,
		"Subbar":             subbar,
		"Sub":                plugSub,
		"AnalysisDepth":      effDepth,
		"AnalysisDepthLabel": analysisDepthLabel(effDepth),
		"StandardCredits":    stdCredits,
		"DeepCredits":        deepCredits,
		"CanManageOrg":       canManageOrg,
		"IsTeamAdmin":        isTeamAdmin,
		"Teams":              teamsView,
		"Squads":             squadsView,
		"EffectiveForMe":     effMe,
		"BlockedReason":      blockedReason,
		"Notice":             marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":             s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("skilled settings page: %v", err)
	}
}

func (s *Server) resolveSkilledDocumentForRead(w http.ResponseWriter, r *http.Request, id string, isHTML bool) (doc tenant.SkilledDocument, p tenant.Principal, hasPrincipal bool, sameOrgSub bool, ok bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		http.NotFound(w, r)
		return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
	}

	now := time.Now().UTC()
	p, hasPrincipal = s.optionalPrincipal(r)
	if hasPrincipal && !p.Session && !p.Has(tenant.ScopeUI) && !p.Has(tenant.ScopeRead) {
		hasPrincipal = false
		p = tenant.Principal{}
	}

	if hasPrincipal && p.OrgID != "" {
		got, err := s.accounts.GetSkilledDocument(r.Context(), p, id)
		if err == nil {
			sub, serr := s.accounts.GetPluginSubscription(r.Context(), got.OrgID, tenant.PluginSkilled)
			subActive := serr == nil && sub.Active(now)
			if !subActive && got.Visibility != contract.VisPublic && !tenant.IsExternalSessionID(got.SessionID) {
				if isHTML && !wantsJSON(r) {
					http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
				} else {
					writeErr(w, http.StatusPaymentRequired, "enable Skilled in Session Marketplace")
				}
				return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
			}
			return got, p, true, subActive, true
		}
		if errors.Is(err, tenant.ErrForbidden) {
			if !isHTML || wantsJSON(r) {
				writeErr(w, http.StatusForbidden, "forbidden")
			} else {
				s.writeGate(w, r, http.StatusForbidden, "This Skilled document is not shared with you")
			}
			return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
		}
	}

	if pubDoc, perr := s.accounts.GetPublicSkilledDocument(r.Context(), id); perr == nil {
		sameOrg := false
		if hasPrincipal && p.OrgID == pubDoc.OrgID {
			if sub, serr := s.accounts.GetPluginSubscription(r.Context(), pubDoc.OrgID, tenant.PluginSkilled); serr == nil && sub.Active(now) {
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
				s.writeGate(w, r, http.StatusForbidden, "This Skilled document is not shared with you")
			}
			return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
		}
		if isHTML && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if s.beginBrowserLogin(w, r, accountReturnPath(r, r.URL.Path)) {
				return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
			}
			s.writeGate(w, r, http.StatusUnauthorized, "Sign in to view this Skilled skill")
			return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
		}
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
	}

	sub, serr := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginSkilled)
	if serr != nil || !sub.Active(now) {
		if isHTML && !wantsJSON(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusFound)
		} else {
			writeErr(w, http.StatusPaymentRequired, "enable Skilled in Session Marketplace")
		}
		return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
	}
	if s.accounts.SkilledDocExistsInOrg(r.Context(), p.OrgID, id) {
		if !isHTML || wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "forbidden")
		} else {
			s.writeGate(w, r, http.StatusForbidden, "This Skilled document is not shared with you")
		}
		return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
	}
	http.NotFound(w, r)
	return tenant.SkilledDocument{}, tenant.Principal{}, false, false, false
}

func (s *Server) skilledDocPage(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.PathValue("id"))
	format := "html"
	id := raw
	switch {
	case strings.HasSuffix(raw, ".md.sha256"):
		format = "md_sha256"
		id = strings.TrimSuffix(raw, ".md.sha256")
	case strings.HasSuffix(raw, ".json"):
		format = "json"
		id = strings.TrimSuffix(raw, ".json")
	case strings.HasSuffix(raw, ".md"):
		format = "md"
		id = strings.TrimSuffix(raw, ".md")
	case wantsJSON(r):
		format = "json"
	}

	doc, p, hasPrincipal, sameOrgSub, ok := s.resolveSkilledDocumentForRead(w, r, id, format == "html")
	if !ok {
		return
	}

	var sk skilled.StructuredSkill
	_ = json.Unmarshal([]byte(doc.SectionsJSON), &sk)
	if sk.SkillName == "" {
		sk.SkillName = skilled.SanitizeSkillName(nonEmptyStr(doc.SkillName, doc.Title))
	}
	renderedMD := doc.Markdown
	if strings.TrimSpace(renderedMD) == "" && len(sk.Steps) > 0 {
		renderedMD = skilled.RenderSkillMarkdown(sk)
	}

	baseURL := strings.TrimRight(s.base(r), "/")
	shPath := skilledSharePath(doc)
	shareURL := baseURL + shPath
	publicRawMDURL := ""
	if doc.Visibility == contract.VisPublic {
		publicRawMDURL = shareURL + ".md"
	}
	harnessGuides := skilled.HarnessInstallGuides(sk.SkillName, nonEmptyStr(sk.DetectedHarness, doc.Harness), publicRawMDURL)
	defaultHarnessID := skilled.DefaultHarnessTab(nonEmptyStr(sk.DetectedHarness, doc.Harness))

	inSameOrg := hasPrincipal && p.OrgID != "" && p.OrgID == doc.OrgID
	canManage := inSameOrg && p.Email != "" && (strings.EqualFold(p.Email, doc.OwnerEmail) || s.accounts.CanManageOrg(r.Context(), doc.OrgID, p.Email))
	if inSameOrg && p.KeyID != "" && !p.Session && p.Email == "" && p.Has(tenant.ScopeWrite) {
		canManage = true
	}

	switch format {
	case "md_sha256":
		sum := sha256.Sum256([]byte(renderedMD))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, hex.EncodeToString(sum[:])+"  SKILL.md\n")
		return
	case "md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Query().Get("download") == "1" || strings.EqualFold(r.URL.Query().Get("download"), "true") {
			fname := "SKILL.md"
			if strings.EqualFold(r.URL.Query().Get("filename"), "slug") && sk.SkillName != "" {
				fname = sk.SkillName + "-SKILL.md"
			}
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fname))
		}
		_, _ = io.WriteString(w, renderedMD)
		return
	case "json":
		if !inSameOrg {
			pubSK := sk
			pubSK.SourceSessions = nil
			writeJSON(w, http.StatusOK, map[string]any{
				"share_id":        doc.ShareID,
				"skill_name":      sk.SkillName,
				"title":           doc.Title,
				"structured":      pubSK,
				"markdown":        renderedMD,
				"harness_guides":  harnessGuides,
				"default_harness": defaultHarnessID,
				"share_url":       shareURL,
				"markdown_url":    shareURL + ".md",
				"download_url":    shareURL + ".md?download=1",
			})
			return
		}
		_, hyd := s.collabForSkilled(r, p, hasPrincipal, inSameOrg, doc)
		writeJSON(w, http.StatusOK, map[string]any{
			"document":        doc,
			"structured":      sk,
			"markdown":        renderedMD,
			"harness_guides":  harnessGuides,
			"default_harness": defaultHarnessID,
			"share_url":       shareURL,
			"markdown_url":    shareURL + ".md",
			"download_url":    shareURL + ".md?download=1",
			"can_manage":      canManage,
			"tasks":           hyd.Tasks,
			"open_task_count": hyd.OpenTaskCount,
			"done_task_count": hyd.DoneTaskCount,
			"comments":        hyd.Comments,
		})
		return
	}

	collab, _ := s.collabForSkilled(r, p, hasPrincipal, inSameOrg, doc)

	var subbar marketplaceSubbarData
	var org tenant.Org
	planName := ""
	headerSection := ""
	defaultDepth := tenant.AnalysisDepthStandard
	if inSameOrg && sameOrgSub {
		subbar, _ = s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginSkilled)
		org, _ = s.accounts.Org(r.Context(), p.OrgID)
		planName = s.effectivePlan(org).Name
		headerSection = "plugins"
		if subbar.CurrentPlugin != nil {
			defaultDepth = subbar.CurrentPlugin.EffectiveAnalysisDepth()
		}
	}
	altDepth := tenant.AnalysisDepthDeep
	if defaultDepth == tenant.AnalysisDepthDeep {
		altDepth = tenant.AnalysisDepthStandard
	}
	scopeLabel := "Repository"
	if sk.RecommendedScope == skilled.ScopeGlobal {
		scopeLabel = "Global"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := skilledDocTmpl.Execute(w, map[string]any{
		"SEOHead":             buildPluginDocSEO(w, doc.Visibility, doc.Title, "Skilled", doc.Verdict, shareURL),
		"Org":                 org,
		"PlanName":            planName,
		"ShowSubbar":          inSameOrg && sameOrgSub,
		"InSameOrg":           inSameOrg,
		"CanManage":           canManage,
		"Subbar":              subbar,
		"Collab":              collab,
		"Doc":                 doc,
		"SK":                  sk,
		"HarnessGuides":       harnessGuides,
		"DefaultHarnessID":    defaultHarnessID,
		"ScopeLabel":          scopeLabel,
		"RenderedMarkdown":    renderedMD,
		"VerdictClass":        skilledVerdictClass(doc.Verdict, doc.Status),
		"ScoreClass":          skilledScoreClass(doc.QualityScore, doc.Status),
		"RepoDisplay":         formatRepoBranch(doc.GitRepo, doc.GitBranch),
		"ShareURL":            shareURL,
		"MarkdownHref":        shPath + ".md",
		"DownloadHref":        shPath + ".md?download=1",
		"DownloadSlugHref":    shPath + ".md?download=1&filename=slug",
		"JSONHref":            shPath + ".json",
		"GenerateHref":        "/app/marketplace/skilled/" + url.PathEscape(doc.SessionID) + "/generate",
		"PatchHref":           "/app/marketplace/skilled/" + url.PathEscape(doc.SessionID),
		"DeleteHref":          "/app/marketplace/skilled/" + url.PathEscape(doc.SessionID),
		"DefaultDepth":        defaultDepth,
		"DefaultDepthLabel":   analysisDepthLabel(defaultDepth),
		"DefaultDepthCredits": tenant.PluginCreditCostForDepth(tenant.PluginSkilled, defaultDepth),
		"AltDepth":            altDepth,
		"AltDepthLabel":       analysisDepthLabel(altDepth),
		"AltDepthCredits":     tenant.PluginCreditCostForDepth(tenant.PluginSkilled, altDepth),
		"Header":              s.publicPluginHeader(r, headerSection, tenant.PluginSkilled, doc.OrgID, doc.SessionID, doc.Visibility),
	}); err != nil {
		log.Printf("skilled doc page: %v", err)
	}
}

func (s *Server) patchSkilledDoc(w http.ResponseWriter, r *http.Request) {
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

	updated, err := s.accounts.SetSkilledAccess(r.Context(), p, id, body.Visibility, body.Discoverability, body.Visibility != "", body.Discoverability != "")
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

	s.notifyLive(p.OrgID, "skilled_updated", updated.SessionID)
	shPath := skilledSharePath(updated)
	baseURL := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin_id":       tenant.PluginSkilled,
		"session_id":      updated.SessionID,
		"share_id":        updated.ShareID,
		"plugin_url":      baseURL + "/app/marketplace/skilled/" + url.PathEscape(updated.SessionID),
		"share_url":       baseURL + shPath,
		"markdown_url":    baseURL + shPath + ".md",
		"download_url":    baseURL + shPath + ".md?download=1",
		"visibility":      updated.Visibility,
		"discoverability": updated.Discoverability,
	})
}

func (s *Server) deleteSkilledDoc(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 128 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite) && !p.Has(tenant.ScopeUI)) {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if err := s.accounts.DeleteSkilledDocument(r.Context(), p, id); err != nil {
		switch {
		case errors.Is(err, tenant.ErrForbidden):
			writeErr(w, http.StatusForbidden, "forbidden")
		case errors.Is(err, tenant.ErrNotFound):
			writeErr(w, http.StatusNotFound, "not found")
		default:
			s.fail(w, err)
		}
		return
	}
	s.notifyLive(p.OrgID, "skilled_deleted", id)
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": id})
		return
	}
	http.Redirect(w, r, "/app/marketplace/skilled", http.StatusSeeOther)
}

func (s *Server) skilledRequestOnDemand(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite) && !p.Has(tenant.ScopeUI)) {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}

	var (
		rawSessionIDs []string
		runID         string
		customFocus   string
		reqDepth      string
	)
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var body struct {
			SessionID     string   `json:"session_id"`
			SessionIDs    []string `json:"session_ids"`
			RunID         string   `json:"run_id"`
			Focus         string   `json:"focus"`
			AnalysisDepth string   `json:"analysis_depth"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&body)
		rawSessionIDs = append(rawSessionIDs, body.SessionIDs...)
		if strings.TrimSpace(body.SessionID) != "" {
			rawSessionIDs = append(rawSessionIDs, body.SessionID)
		}
		runID = strings.TrimSpace(body.RunID)
		customFocus = strings.TrimSpace(body.Focus)
		reqDepth = strings.TrimSpace(body.AnalysisDepth)
	} else {
		_ = r.ParseForm()
		for _, v := range r.Form["session_ids"] {
			for _, part := range strings.Split(v, ",") {
				if t := strings.TrimSpace(part); t != "" {
					rawSessionIDs = append(rawSessionIDs, t)
				}
			}
		}
		if single := strings.TrimSpace(r.FormValue("session_id")); single != "" {
			rawSessionIDs = append(rawSessionIDs, single)
		}
		runID = strings.TrimSpace(r.FormValue("run_id"))
		customFocus = strings.TrimSpace(r.FormValue("focus"))
		reqDepth = strings.TrimSpace(r.FormValue("analysis_depth"))
	}

	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginSkilled)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "enable Skilled in Session Marketplace to create skills")
		return
	}

	effectiveDepth := tenant.ResolveAnalysisDepth(tenant.PluginSkilled, reqDepth, sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, tenant.PluginSkilled, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginSkilled, creditMsg)
		return
	}

	if len(rawSessionIDs) == 0 && runID != "" {
		rm, rerr := s.accounts.GetRun(r.Context(), p, runID)
		if rerr != nil {
			writeErr(w, http.StatusNotFound, "run not found")
			return
		}
		rawSessionIDs = append(rawSessionIDs, effectiveLastLookSessionID(rm.SessionID, rm.ID))
	}

	sessionIDs := make([]string, 0, len(rawSessionIDs))
	seen := map[string]bool{}
	for _, raw := range rawSessionIDs {
		sid := effectiveLastLookSessionID(raw, "")
		if sid != "" && !seen[sid] {
			seen[sid] = true
			sessionIDs = append(sessionIDs, sid)
		}
	}
	if len(sessionIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "select at least one session to create a skill")
		return
	}
	if len(sessionIDs) > skilled.MaxSourceSessions {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("select at most %d sessions per skill", skilled.MaxSourceSessions))
		return
	}

	// Verify caller has read access to EVERY selected session and RBAC allows Skilled.
	var (
		primarySG  tenant.SessionGroup
		totalRuns  int
		ownerEmail = strings.TrimSpace(p.Email)
	)
	for i, sid := range sessionIDs {
		runs, rerr := s.accounts.SessionRuns(r.Context(), p, sid)
		if rerr != nil || len(runs) == 0 {
			writeErr(w, http.StatusNotFound, "session not found: "+sid)
			return
		}
		grouped := tenant.GroupRunsIntoSessions(runs)
		var sg tenant.SessionGroup
		if len(grouped) > 0 {
			sg = grouped[0]
		}
		if allowed, reason := s.checkPluginRequestAllowed(r.Context(), p, tenant.PluginSkilled, sg.OwnerEmail, now); !allowed {
			writeErr(w, http.StatusForbidden, reason)
			return
		}
		totalRuns += len(runs)
		if i == 0 {
			primarySG = sg
		}
	}
	if ownerEmail == "" {
		ownerEmail = primarySG.OwnerEmail
	}

	docID := sessionIDs[0]
	vis := primarySG.Visibility
	disc := primarySG.Discoverability
	if len(sessionIDs) > 1 {
		docID = newMultiSkillDocID()
		vis = contract.VisPrivate
		disc = contract.DiscHidden
	}
	title := primarySG.Title
	if len(sessionIDs) > 1 {
		if customFocus != "" {
			title = customFocus
		} else {
			title = fmt.Sprintf("%s (+%d sessions)", nonEmptyStr(primarySG.Title, "Combined Skill"), len(sessionIDs)-1)
		}
	}

	_ = s.accounts.UpsertSkilledDocument(r.Context(), tenant.SkilledDocument{
		OrgID:              p.OrgID,
		SessionID:          docID,
		SourceSessionIDs:   sessionIDs,
		SourceSessionCount: len(sessionIDs),
		Status:             tenant.SkilledStatusQueued,
		Title:              title,
		CustomFocus:        customFocus,
		OwnerEmail:         ownerEmail,
		Visibility:         vis,
		Discoverability:    disc,
		GitRepo:            primarySG.GitRepo,
		GitBranch:          primarySG.GitBranch,
		Harness:            primarySG.Harness,
		ModelName:          primarySG.Model,
		RunCount:           totalRuns,
	})
	s.notifyLive(p.OrgID, "skilled_queued", docID)

	rev, _, err := s.mpEngine.DispatchMultiSessionWithDepth(r.Context(), marketplace.AssembleSessionInput{
		OrgID:            p.OrgID,
		SessionID:        sessionIDs[0],
		DocID:            docID,
		SourceSessionIDs: sessionIDs,
		CustomFocus:      customFocus,
		RequestedByEmail: ownerEmail,
		TriggerSource:    marketplace.TriggerOnDemand,
		TargetPlugin:     tenant.PluginSkilled,
		AnalysisDepth:    effectiveDepth,
		ForceNewRevision: true,
	})
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetSkilledDocument(r.Context(), p, docID); derr == nil {
			if doc.Status == tenant.SkilledStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/skilled/" + url.PathEscape(docID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetSkilledDocument(r.Context(), p, docID)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":                   true,
			"plugin_id":            tenant.PluginSkilled,
			"session_id":           docID,
			"source_session_ids":   sessionIDs,
			"source_session_count": len(sessionIDs),
			"skill_name":           doc.SkillName,
			"status":               nonEmptyStr(doc.Status, tenant.SkilledStatusQueued),
			"analysis_depth":       effectiveDepth,
			"credit_cost":          tenant.PluginCreditCostForDepth(tenant.PluginSkilled, effectiveDepth),
			"url":                  targetHref,
			"message":              "Skilled queued — distilling reusable SKILL.md now.",
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

func (s *Server) skilledGenerateNow(w http.ResponseWriter, r *http.Request) {
	docID := strings.TrimSpace(r.PathValue("id"))
	p, ok := s.optionalPrincipal(r)
	if !ok || (!p.Session && !p.Has(tenant.ScopeWrite) && !p.Has(tenant.ScopeUI)) {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if s.handleExternalPluginGenerate(w, r, p, tenant.PluginSkilled, docID) {
		return
	}
	now := time.Now().UTC()
	sub, err := s.accounts.GetPluginSubscription(r.Context(), p.OrgID, tenant.PluginSkilled)
	if err != nil || !sub.Active(now) {
		if wantsHTML(r) {
			http.Redirect(w, r, "/app/marketplace/catalog", http.StatusSeeOther)
			return
		}
		writeErr(w, http.StatusPaymentRequired, "enable Skilled in Session Marketplace")
		return
	}

	reqDepth := parseRequestedAnalysisDepth(r)
	effectiveDepth := tenant.ResolveAnalysisDepth(tenant.PluginSkilled, reqDepth, sub.EffectiveAnalysisDepth())
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(r.Context(), p.OrgID, tenant.PluginSkilled, effectiveDepth, now); !okCredits {
		s.writePluginQuotaExceeded(w, r, tenant.PluginSkilled, creditMsg)
		return
	}

	var sourceIDs []string
	customFocus := ""
	if existing, gerr := s.accounts.GetSkilledDocument(r.Context(), p, docID); gerr == nil {
		docID = existing.SessionID
		sourceIDs = existing.SourceSessionIDs
		customFocus = existing.CustomFocus
	}
	if len(sourceIDs) == 0 {
		sourceIDs = []string{docID}
	}

	var primarySG tenant.SessionGroup
	totalRuns := 0
	for i, sid := range sourceIDs {
		runs, rerr := s.accounts.SessionRuns(r.Context(), p, sid)
		if rerr != nil || len(runs) == 0 {
			writeErr(w, http.StatusNotFound, "session not found")
			return
		}
		grouped := tenant.GroupRunsIntoSessions(runs)
		var sg tenant.SessionGroup
		if len(grouped) > 0 {
			sg = grouped[0]
		}
		if allowed, reason := s.checkPluginRequestAllowed(r.Context(), p, tenant.PluginSkilled, sg.OwnerEmail, now); !allowed {
			writeErr(w, http.StatusForbidden, reason)
			return
		}
		totalRuns += len(runs)
		if i == 0 {
			primarySG = sg
		}
	}

	ownerEmail := strings.TrimSpace(p.Email)
	if ownerEmail == "" {
		ownerEmail = primarySG.OwnerEmail
	}
	vis := primarySG.Visibility
	disc := primarySG.Discoverability
	if len(sourceIDs) > 1 {
		vis = contract.VisPrivate
		disc = contract.DiscHidden
	}

	_ = s.accounts.UpsertSkilledDocument(r.Context(), tenant.SkilledDocument{
		OrgID:              p.OrgID,
		SessionID:          docID,
		SourceSessionIDs:   sourceIDs,
		SourceSessionCount: len(sourceIDs),
		Status:             tenant.SkilledStatusQueued,
		Title:              primarySG.Title,
		CustomFocus:        customFocus,
		OwnerEmail:         ownerEmail,
		Visibility:         vis,
		Discoverability:    disc,
		GitRepo:            primarySG.GitRepo,
		GitBranch:          primarySG.GitBranch,
		Harness:            primarySG.Harness,
		ModelName:          primarySG.Model,
		RunCount:           totalRuns,
	})
	s.notifyLive(p.OrgID, "skilled_queued", docID)

	rev, _, err := s.mpEngine.DispatchMultiSessionWithDepth(r.Context(), marketplace.AssembleSessionInput{
		OrgID:            p.OrgID,
		SessionID:        sourceIDs[0],
		DocID:            docID,
		SourceSessionIDs: sourceIDs,
		CustomFocus:      customFocus,
		RequestedByEmail: ownerEmail,
		TriggerSource:    marketplace.TriggerOnDemand,
		TargetPlugin:     tenant.PluginSkilled,
		AnalysisDepth:    effectiveDepth,
		ForceNewRevision: true,
	})
	if err != nil {
		s.fail(w, err)
		return
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if doc, derr := s.accounts.GetSkilledDocument(r.Context(), p, docID); derr == nil {
			if doc.Status == tenant.SkilledStatusReady && doc.SessionRevision >= rev {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}

	targetHref := "/app/marketplace/skilled/" + url.PathEscape(docID)
	if wantsJSON(r) {
		doc, _ := s.accounts.GetSkilledDocument(r.Context(), p, docID)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"plugin_id":            tenant.PluginSkilled,
			"session_id":           docID,
			"source_session_ids":   sourceIDs,
			"revision":             rev,
			"status":               doc.Status,
			"skill_name":           doc.SkillName,
			"quality_score":        doc.QualityScore,
			"verdict":              doc.Verdict,
			"analysis_depth":       effectiveDepth,
			"credit_cost":          tenant.PluginCreditCostForDepth(tenant.PluginSkilled, effectiveDepth),
			"url":                  targetHref,
		})
		return
	}
	http.Redirect(w, r, targetHref, http.StatusSeeOther)
}

var skilledTemplateFuncs = template.FuncMap{
	"upper": strings.ToUpper,
}

const skilledScript = `<script>
(function () {
  function copyText(text, btn, doneLabel) {
    if (!text) return;
    var orig = btn ? btn.textContent : "";
    var finish = function () {
      if (!btn) return;
      btn.textContent = doneLabel || "Copied!";
      setTimeout(function () { btn.textContent = orig; }, 1800);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(finish).catch(function () {
        fallbackCopy(text);
        finish();
      });
    } else {
      fallbackCopy(text);
      finish();
    }
  }
  function fallbackCopy(text) {
    var ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand("copy"); } catch (e) {}
    document.body.removeChild(ta);
  }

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
  document.querySelectorAll("[data-skilled-access]").forEach(function (box) {
    var patchURL = box.getAttribute("data-skilled-patch-url") || "";
    var vSel = box.querySelector(".js-skilled-vis");
    var dSel = box.querySelector(".js-skilled-disc");
    var noteEl = box.querySelector("[data-skilled-access-status]");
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
        if (resp.share_url) {
          var scopeEl = box.closest(".mp-lastlook-card, .lastlook-hero") || document;
          scopeEl.querySelectorAll(".js-copy-lastlook-link").forEach(function (b) {
            b.setAttribute("data-share-url", resp.share_url);
          });
        }
        if (noteEl) {
          noteEl.textContent = "Saved";
          noteEl.hidden = false;
          setTimeout(function () { noteEl.hidden = true; }, 2200);
        }
      }).catch(function () {
        if (noteEl) {
          noteEl.textContent = "Save failed";
          noteEl.hidden = false;
        }
      });
    }
    if (vSel) vSel.addEventListener("change", function () {
      if (dSel) syncDisc(vSel.value, dSel);
      sendPatch({visibility: vSel.value, discoverability: dSel ? dSel.value : "hidden"});
    });
    if (dSel) dSel.addEventListener("change", function () {
      sendPatch({discoverability: dSel.value});
    });
  });

  // Multi-session picker on /app/marketplace/skilled
  var picker = document.querySelector("[data-skilled-picker]");
  if (picker) {
    var maxSessions = parseInt(picker.getAttribute("data-max-sessions") || "8", 10);
    var stdCr = parseInt(picker.getAttribute("data-std-credits") || "2", 10);
    var deepCr = parseInt(picker.getAttribute("data-deep-credits") || "4", 10);
    var searchIn = picker.querySelector("[data-skilled-picker-search]");
    var rows = Array.prototype.slice.call(picker.querySelectorAll("[data-skilled-pick-row]"));
    var checks = Array.prototype.slice.call(picker.querySelectorAll("input[type=checkbox][name=session_ids]"));
    var countEl = picker.querySelector("[data-skilled-selected-count]");
    var clearBtn = picker.querySelector("[data-skilled-clear]");
    var submitBtn = picker.querySelector("[data-skilled-submit]");
    var depthRadios = Array.prototype.slice.call(picker.querySelectorAll("input[name=analysis_depth]"));
    var emptySearchEl = picker.querySelector("[data-skilled-picker-empty]");

    function currentDepth() {
      for (var i = 0; i < depthRadios.length; i++) {
        if (depthRadios[i].checked) return depthRadios[i].value;
      }
      return "standard";
    }

    function refreshPicker() {
      var selected = checks.filter(function (c) { return c.checked; });
      var n = selected.length;
      var atMax = n >= maxSessions;
      checks.forEach(function (c) {
        c.disabled = !c.checked && atMax;
        var row = c.closest("[data-skilled-pick-row]");
        if (row) row.classList.toggle("is-selected", c.checked);
      });
      var depth = currentDepth();
      var cost = depth === "deep" ? deepCr : stdCr;
      var costLabel = cost + " cr" + (depth === "deep" ? " · Deep" : "");
      if (countEl) {
        if (n === 0) {
          countEl.textContent = "0 sessions selected (pick 1–" + maxSessions + ")";
        } else if (n === 1) {
          countEl.textContent = "1 session selected";
        } else {
          countEl.textContent = n + " sessions selected (max " + maxSessions + ")";
        }
      }
      if (clearBtn) clearBtn.hidden = n === 0;
      if (submitBtn) {
        submitBtn.disabled = n === 0;
        if (n <= 1) {
          submitBtn.textContent = "Create Skill (" + costLabel + ")";
        } else {
          submitBtn.textContent = "Create Skill from " + n + " sessions (" + costLabel + ")";
        }
      }
    }

    checks.forEach(function (c) { c.addEventListener("change", refreshPicker); });
    depthRadios.forEach(function (r) { r.addEventListener("change", refreshPicker); });
    if (clearBtn) {
      clearBtn.addEventListener("click", function () {
        checks.forEach(function (c) { c.checked = false; });
        refreshPicker();
      });
    }
    if (searchIn) {
      searchIn.addEventListener("input", function () {
        var q = (searchIn.value || "").trim().toLowerCase();
        var visible = 0;
        rows.forEach(function (row) {
          var hay = row.getAttribute("data-search") || "";
          var show = !q || hay.indexOf(q) >= 0;
          row.hidden = !show;
          if (show) visible++;
        });
        if (emptySearchEl) emptySearchEl.hidden = visible > 0 || rows.length === 0;
      });
    }
    refreshPicker();
  }

  // Copy SKILL.md from reader page or feed card
  document.querySelectorAll(".js-copy-skilled-md").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var inlineId = btn.getAttribute("data-md-target");
      var src = inlineId ? document.getElementById(inlineId) : document.getElementById("lastlook-raw-markdown");
      if (src) {
        copyText(src.value || src.textContent || "", btn, "Copied SKILL.md ✓");
        return;
      }
      var mdURL = btn.getAttribute("data-md-url");
      if (mdURL) {
        fetch(mdURL).then(function (r) { return r.text(); }).then(function (txt) {
          copyText(txt, btn, "Copied SKILL.md ✓");
        });
      }
    });
  });

  // Copy install commands & paths inside harness tabs
  document.querySelectorAll("[data-copy-text-target]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var el = document.getElementById(btn.getAttribute("data-copy-text-target"));
      if (!el) return;
      copyText(el.textContent || "", btn, "Copied ✓");
    });
  });

  // Harness installation tabs on reader page
  var harnessRoot = document.querySelector("[data-skilled-harnesses]");
  if (harnessRoot) {
    var tabs = Array.prototype.slice.call(harnessRoot.querySelectorAll("[data-harness-tab]"));
    var panels = Array.prototype.slice.call(harnessRoot.querySelectorAll("[data-harness-panel]"));
    var scopeBtns = Array.prototype.slice.call(harnessRoot.querySelectorAll("[data-install-scope]"));

    function selectHarness(id) {
      tabs.forEach(function (t) {
        var active = t.getAttribute("data-harness-tab") === id;
        t.classList.toggle("is-on", active);
        t.setAttribute("aria-selected", active ? "true" : "false");
      });
      panels.forEach(function (p) {
        p.hidden = p.getAttribute("data-harness-panel") !== id;
      });
    }
    tabs.forEach(function (t) {
      t.addEventListener("click", function () {
        selectHarness(t.getAttribute("data-harness-tab"));
      });
    });

    scopeBtns.forEach(function (b) {
      b.addEventListener("click", function () {
        var scope = b.getAttribute("data-install-scope");
        var panel = b.closest("[data-harness-panel]");
        if (!panel) return;
        panel.querySelectorAll("[data-install-scope]").forEach(function (sb) {
          sb.classList.toggle("is-on", sb === b);
        });
        panel.querySelectorAll("[data-scope-pane]").forEach(function (pane) {
          pane.hidden = pane.getAttribute("data-scope-pane") !== scope;
        });
      });
    });
  }

  // Delete skill button
  document.querySelectorAll("[data-skilled-delete-url]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var u = btn.getAttribute("data-skilled-delete-url");
      if (!u) return;
      if (!window.confirm("Delete this distilled skill? The original 23step sessions are not affected.")) return;
      fetch(u, {
        method: "DELETE",
        headers: {"Accept": "application/json"}
      }).then(function (r) {
        if (!r.ok) throw new Error("delete failed");
        window.location.href = "/app/marketplace/skilled";
      });
    });
  });

  // Poll while queued/processing
  var mainEl = document.querySelector("main[data-lastlook-poll-status]");
  if (mainEl) {
    var st = mainEl.getAttribute("data-lastlook-poll-status");
    if (st === "queued" || st === "processing") {
      setTimeout(function () { window.location.reload(); }, 2500);
    }
  }
})();
</script>`

var skilledFeedTmpl = template.Must(template.New("skilled_feed").Funcs(skilledTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Skilled · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card skilled-builder-card stack-sm" data-skilled-picker data-max-sessions="{{.MaxSessions}}" data-std-credits="{{.StandardCredits}}" data-deep-credits="{{.DeepCredits}}">
  <div class="subgroup-head">
    <div>
      <div class="steps-heading">
        <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>Skilled — Create a Reusable Skill</span></h1>
        <span class="chip chip-fw">On-demand only</span>
        <span class="chip">{{.StandardCredits}} cr · Deep {{.DeepCredits}} cr</span>
      </div>
      <p class="muted" style="margin:6px 0 0">Choose <strong>one or multiple</strong> completed sessions below to distill the verified golden path, user corrections, and troubleshooting fixes into a clean, copy- and download-ready <code>SKILL.md</code> with install instructions for every harness.</p>
    </div>
  </div>

  {{if not .EffectiveForMe}}
    <p class="lastlook-verdict-pill is-warn" style="align-self:flex-start">{{.BlockedReason}}</p>
  {{else if not .PickerSessions}}
    <div class="empty" style="padding:18px 0 6px">
      <p class="muted" style="margin:0">No completed sessions available yet. Complete a recorded session in <a href="/app/sessions">Sessions</a>, then return here to distill one or more sessions into a reusable skill.</p>
    </div>
  {{else}}
  <form method="POST" action="/app/marketplace/skilled/request" class="stack-sm">
    <div class="skilled-picker-toolbar">
      <div class="search-combo skilled-picker-search-wrap">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input type="search" class="input-search" data-skilled-picker-search placeholder="Filter sessions by title, repo, branch, harness, or ID…" autocomplete="off" aria-label="Filter sessions to include in skill">
      </div>
      <div class="skilled-picker-status">
        <strong data-skilled-selected-count>0 sessions selected (pick 1–{{.MaxSessions}})</strong>
        <button type="button" class="ghost btn btn-xs" data-skilled-clear hidden>Clear</button>
      </div>
    </div>

    <div class="skilled-session-list" role="group" aria-label="Select one or more sessions">
      {{range .PickerSessions}}
      <label class="skilled-session-row" data-skilled-pick-row data-search="{{.SearchText}}">
        <input type="checkbox" name="session_ids" value="{{.SessionID}}">
        <div class="skilled-session-main">
          <div class="skilled-session-title-row">
            <strong>{{.Title}}</strong>
            {{if .HasExistingSkill}}<span class="chip chip-fw">Skill exists</span>{{end}}
            {{if not .IsMine}}<span class="chip">Shared · {{.OwnerEmail}}</span>{{end}}
          </div>
          <div class="skilled-session-meta muted">
            <code>{{.SessionID}}</code>
            {{if .RepoLabel}} · <span>{{.RepoLabel}}</span>{{end}}
            {{if .Harness}} · <span>{{.Harness}}</span>{{end}}
            · <span>{{.RunCount}} run(s)</span>
            · <span>{{.UpdatedAt}}</span>
          </div>
        </div>
      </label>
      {{end}}
      <p class="muted skilled-picker-empty" data-skilled-picker-empty hidden>No sessions match that filter.</p>
    </div>

    <div class="skilled-builder-controls">
      <label class="skilled-focus-field">
        <span class="kicker">Optional skill focus / goal</span>
        <input type="text" name="focus" maxlength="200" placeholder="e.g. Postgres RLS migration workflow, Stripe webhook setup, or mobile CSS audit" autocomplete="off">
      </label>
      <div class="skilled-depth-group" role="radiogroup" aria-label="Synthesis depth">
        <label class="skilled-depth-pill">
          <input type="radio" name="analysis_depth" value="standard"{{if ne .DefaultDepth "deep"}} checked{{end}}>
          <span>Standard · {{.StandardCredits}} cr</span>
        </label>
        <label class="skilled-depth-pill">
          <input type="radio" name="analysis_depth" value="deep"{{if eq .DefaultDepth "deep"}} checked{{end}}>
          <span>Deep · {{.DeepCredits}} cr</span>
        </label>
      </div>
      <button type="submit" class="btn btn-sm" data-skilled-submit disabled title="Create a reusable SKILL.md from the selected session(s)">Create Skill ({{.DefaultCredits}} cr)</button>
    </div>
  </form>
  {{end}}

  <div class="skilled-harness-strip muted">
    <span>Exports standard <code>SKILL.md</code> ready for:</span>
    <span class="chip">Claude Code</span>
    <span class="chip">Cursor</span>
    <span class="chip">Antigravity</span>
    <span class="chip">Codex</span>
    <span class="chip">Gemini CLI</span>
    <span class="chip">Cline</span>
    <span class="chip">Windsurf &amp; Copilot</span>
  </div>
</section>

<section class="card steps-toolbar">
  <div class="steps-toolbar-top">
    <div class="steps-heading-group">
      <div class="steps-heading"><h2 style="margin:0">Generated Skills</h2>{{if .Items}}<span class="count-pill">{{len .Items}}</span>{{end}}</div>
      <div class="steps-scope-row">
        <span class="steps-scope-desc">Browse, copy, download, or share distilled <code>SKILL.md</code> skills across your team.</span>
      </div>
    </div>
    <nav class="steps-views" aria-label="Skilled feed scope">
      <div class="seg" role="group">
        <a class="seg-btn{{if eq .View "mine"}} is-on{{end}}" href="{{.Filter.WithView "mine"}}">Mine</a>
        <a class="seg-btn{{if eq .View "squad"}} is-on{{end}}" href="{{.Filter.WithView "squad"}}">Squad</a>
        <a class="seg-btn{{if eq .View "team"}} is-on{{end}}" href="{{.Filter.WithView "team"}}">Team</a>
        <a class="seg-btn{{if eq .View "org"}} is-on{{end}}" href="{{.Filter.WithView "org"}}">Org</a>
      </div>
    </nav>
  </div>
  <form class="steps-search" method="GET" action="/app/marketplace/skilled" role="search">
    {{if ne .View "shared"}}<input type="hidden" name="view" value="{{.View}}">{{end}}
    <div class="steps-search-row">
      <div class="search-combo">
        <svg class="search-combo-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
        <input class="input-search" type="search" name="q" value="{{.Query}}" placeholder="Search skills by slug, title, description, repo, or session ID…" autocomplete="off">
        <button type="submit" class="btn-search-go">Search</button>
      </div>
      {{if .Filter.HasActiveFilters}}<a class="ghost btn btn-sm clear-all-link" href="{{.Filter.Clear}}">Clear</a>{{end}}
    </div>
    <div class="steps-facets-row">
      <label class="facet-pill{{if .Visibility}} is-active{{end}}"><span class="facet-kicker">Access</span><select class="input-visibility" name="visibility" data-lastlook-autosubmit="1" aria-label="Visibility"><option value=""{{if not .Visibility}} selected{{end}}>Any visibility</option><option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private (owner only)</option><option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad members</option><option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team members</option><option value="org"{{if eq .Visibility "org"}} selected{{end}}>Organization</option><option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option></select></label>
      <label class="facet-pill{{if .Discoverability}} is-active{{end}}"><span class="facet-kicker">Listed in</span><select class="input-discoverability" name="discoverability" data-lastlook-autosubmit="1" aria-label="Discoverability"><option value=""{{if not .Discoverability}} selected{{end}}>Any discoverability</option><option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Unlisted (hidden)</option><option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad feed</option><option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team feed</option><option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org feed</option></select></label>
      <label class="facet-pill facet-author{{if .Author}} is-active{{end}}"><span class="facet-kicker">Author</span><input class="input-author" name="author" value="{{.Author}}" list="skilled-authors" placeholder="Owner email" autocomplete="off" aria-label="Author"></label>
      <datalist id="skilled-authors">{{range .Authors}}<option value="{{.}}"></option>{{end}}</datalist>
    </div>
  </form>
</section>

{{if not .Items}}
<section class="card empty">
  <h2>No skills generated yet</h2>
  <p class="muted">Skilled is strictly on-demand—select one or multiple sessions in the Skill Builder above (or click <strong>🛠 Skilled</strong> on any session in <a href="/app/sessions">Sessions</a>) to distill your first reusable <code>SKILL.md</code>.</p>
</section>
{{else}}
<ul class="mp-lastlook-list">
  {{range .Items}}
  <li class="card mp-lastlook-card" data-session-id="{{.SessionID}}">
    <div class="mp-lastlook-card-head">
      <div>
        <div class="mp-lastlook-badges">
          {{if eq .Status "ready"}}<span class="audit-score-pill {{.ScoreClass}}" title="Skill Hygiene & Readiness Score (0–100)">{{.QualityScore}} / 100</span>{{end}}
          <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Status "ready"}}{{.Verdict}}{{else if eq .Status "failed"}}Failed{{else}}⟳ Distilling skill…{{end}}</span>
          {{if .SkillName}}<code class="chip chip-fw">/{{.SkillName}}</code>{{end}}
          <span class="chip">{{.SourceSessionCount}} {{if eq .SourceSessionCount 1}}session{{else}}sessions combined{{end}}</span>
          <span class="chip">{{.ScopeLabel}}</span>
          {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
          <span class="chip chip-vis chip-vis-{{.Visibility}}">{{.Visibility}}</span>
        </div>
        <h2 class="mp-lastlook-title"><a href="{{.Href}}">{{.Title}}</a></h2>
      </div>
      <div class="row lastlook-card-actions">
        {{if .CanManage}}
        <div class="session-access-controls lastlook-access-controls" data-skilled-access="{{.SessionID}}" data-skilled-patch-url="/app/marketplace/skilled/{{.SessionID}}">
          <label class="ctrl-pill ctrl-pill-sm">
            <span class="ctrl-label">Visibility</span>
            <select class="js-skilled-vis" aria-label="Skilled visibility">
              <option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
              <option value="squad"{{if eq .Visibility "squad"}} selected{{end}}>Squad only</option>
              <option value="team"{{if eq .Visibility "team"}} selected{{end}}>Team only</option>
              <option value="org"{{if eq .Visibility "org"}} selected{{end}}>Org only</option>
              <option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
            </select>
          </label>
          <label class="ctrl-pill ctrl-pill-sm">
            <span class="ctrl-label">Discoverability</span>
            <select class="js-skilled-disc" aria-label="Skilled discoverability">
              <option value="hidden"{{if eq .Discoverability "hidden"}} selected{{end}}>Hidden</option>
              <option value="squad"{{if eq .Discoverability "squad"}} selected{{end}}>Squad</option>
              <option value="team"{{if eq .Discoverability "team"}} selected{{end}}>Team</option>
              <option value="org"{{if eq .Discoverability "org"}} selected{{end}}>Org</option>
            </select>
          </label>
          <span class="access-save-note" data-skilled-access-status hidden></span>
        </div>
        {{end}}
        {{if eq .Status "ready"}}
        <button type="button" class="ghost btn btn-xs js-copy-skilled-md" data-md-url="{{.MarkdownHref}}" title="Copy SKILL.md — Copy full Markdown with YAML frontmatter to clipboard">Copy SKILL.md</button>
        <a class="ghost btn btn-xs" href="{{.DownloadHref}}" download="SKILL.md" title="Download SKILL.md — Download standalone SKILL.md file">Download .md</a>
        {{end}}
        <a class="btn btn-xs" href="{{.Href}}" title="Open Skill — View install guides for every harness, steps, guardrails, and raw SKILL.md">Open Skill →</a>
      </div>
    </div>
    {{if .Description}}<p class="mp-lastlook-tldr">{{.Description}}</p>{{else if .Summary}}<p class="mp-lastlook-tldr">{{.Summary}}</p>{{end}}
    <p class="muted mp-lastlook-meta"><code>{{.SessionID}}</code> · {{.OwnerEmail}} · {{.SkillStepCount}} steps · {{.GuardrailCount}} guardrails · r{{.SessionRevision}} · {{.UpdatedDisplay}}</p>
  </li>
  {{end}}
</ul>
{{end}}
</main>
`+marketplaceModalScript+skilledScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var skilledDocTmpl = template.Must(template.New("skilled_doc").Funcs(skilledTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>{{.Doc.Title}} · Skilled</title>{{.SEOHead}}
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-lastlook-poll-status="{{.Doc.Status}}">
{{if .ShowSubbar}}`+marketplaceSubbarPartial+`{{end}}

<section class="card lastlook-hero">
  <div class="lastlook-hero-top">
    <div>
      <p class="muted" style="margin:0 0 6px;font-size:0.78rem">{{if .InSameOrg}}<a href="/app/marketplace/skilled">← All Skills</a> · {{else}}<span>🛠 23step Skilled Reusable Agent Skill · </span>{{end}}<code>{{.Doc.SessionID}}</code> · revision r{{.Doc.SessionRevision}}</p>
      <div class="mp-lastlook-badges" style="margin-bottom:8px">
        {{if eq .Doc.Status "ready"}}<span class="audit-score-pill {{.ScoreClass}}" title="Skill Hygiene & Readiness Score (0–100)">{{.Doc.QualityScore}} / 100</span>{{end}}
        <span class="lastlook-verdict-pill {{.VerdictClass}}">{{if eq .Doc.Status "ready"}}{{.Doc.Verdict}}{{else if eq .Doc.Status "failed"}}Synthesis failed{{else}}⟳ Distilling skill…{{end}}</span>
        {{if .SK.SkillName}}<code class="chip chip-fw">/{{.SK.SkillName}}</code>{{end}}
        <span class="chip">{{.Doc.SourceSessionCount}} {{if eq .Doc.SourceSessionCount 1}}source session{{else}}sessions combined{{end}}</span>
        <span class="chip">{{.ScopeLabel}} scope</span>
        {{if .RepoDisplay}}<span class="chip chip-repo">{{.RepoDisplay}}</span>{{end}}
        <span class="chip chip-vis chip-vis-{{.Doc.Visibility}}">{{.Doc.Visibility}}</span>
      </div>
      <h1 style="margin:0">{{if .SK.Title}}{{.SK.Title}}{{else}}{{.Doc.Title}}{{end}}</h1>
      {{if .SK.VerdictReason}}<p class="lastlook-verdict-reason">{{.SK.VerdictReason}}</p>{{end}}
    </div>
    <div class="row lastlook-hero-actions">
      {{if .CanManage}}
      <div class="session-access-controls lastlook-access-controls" data-skilled-access="{{.Doc.SessionID}}" data-skilled-patch-url="{{.PatchHref}}">
        <label class="ctrl-pill ctrl-pill-sm">
          <span class="ctrl-label">Visibility</span>
          <select class="js-skilled-vis" aria-label="Skilled visibility">
            <option value="private"{{if eq .Doc.Visibility "private"}} selected{{end}}>Private</option>
            <option value="squad"{{if eq .Doc.Visibility "squad"}} selected{{end}}>Squad only</option>
            <option value="team"{{if eq .Doc.Visibility "team"}} selected{{end}}>Team only</option>
            <option value="org"{{if eq .Doc.Visibility "org"}} selected{{end}}>Org only</option>
            <option value="public"{{if eq .Doc.Visibility "public"}} selected{{end}}>Public</option>
          </select>
        </label>
        <label class="ctrl-pill ctrl-pill-sm">
          <span class="ctrl-label">Discoverability</span>
          <select class="js-skilled-disc" aria-label="Skilled discoverability">
            <option value="hidden"{{if eq .Doc.Discoverability "hidden"}} selected{{end}}>Hidden</option>
            <option value="squad"{{if eq .Doc.Discoverability "squad"}} selected{{end}}>Squad</option>
            <option value="team"{{if eq .Doc.Discoverability "team"}} selected{{end}}>Team</option>
            <option value="org"{{if eq .Doc.Discoverability "org"}} selected{{end}}>Org</option>
          </select>
        </label>
        <span class="access-save-note" data-skilled-access-status hidden></span>
      </div>
      {{end}}
      {{if eq .Doc.Status "ready"}}
      <button type="button" class="btn btn-sm js-copy-skilled-md" title="Copy SKILL.md — Copy complete Markdown with YAML frontmatter to clipboard">Copy SKILL.md</button>
      <a class="ghost btn btn-sm" href="{{.DownloadHref}}" download="SKILL.md" title="Download SKILL.md — Save as SKILL.md ready to drop into your harness skills directory">↓ Download SKILL.md</a>
      <a class="ghost btn btn-sm" href="{{.MarkdownHref}}" target="_blank" rel="noopener" title="Raw .md — Open raw SKILL.md Markdown">Raw .md ↗</a>
      {{end}}
      <button type="button" class="ghost btn btn-sm js-copy-lastlook-link" data-share-url="{{.ShareURL}}" title="Copy Link — Copy shareable Skilled link">Copy Link</button>
      {{if .InSameOrg}}
      <form method="POST" action="{{.GenerateHref}}" style="display:inline">
        <input type="hidden" name="analysis_depth" value="{{.DefaultDepth}}">
        <button type="submit" class="ghost btn btn-sm" title="Re-synthesize — Re-distill this skill ({{.DefaultDepthLabel}} · {{.DefaultDepthCredits}} cr)">↻ Re-synthesize ({{.DefaultDepthCredits}} cr)</button>
      </form>
      <form method="POST" action="{{.GenerateHref}}" style="display:inline">
        <input type="hidden" name="analysis_depth" value="{{.AltDepth}}">
        <button type="submit" class="ghost btn btn-sm" title="Run {{.AltDepthLabel}} synthesis ({{.AltDepthCredits}} cr)">{{.AltDepthLabel}} ({{.AltDepthCredits}} cr)</button>
      </form>
      {{if .CanManage}}
      <button type="button" class="ghost btn btn-sm" data-skilled-delete-url="{{.DeleteHref}}" title="Delete this skill document">Delete</button>
      {{end}}
      {{end}}
    </div>
  </div>
</section>

{{if ne .Doc.Status "ready"}}
<section class="card empty">
  {{if eq .Doc.Status "failed"}}
    <h2>Skilled synthesis failed</h2>
    <p class="muted">{{.Doc.ErrorMessage}}</p>
  {{else}}
    <h2>Distilling reusable SKILL.md…</h2>
    <p class="muted">Extracting the verified golden path, elevating user corrections into guardrails, parameterizing paths, and scrubbing secrets across {{.Doc.SourceSessionCount}} session(s). This page refreshes automatically.</p>
  {{end}}
</section>
{{else}}
<div class="lastlook-reader-layout">
  <aside class="lastlook-toc card" aria-label="Skill outline">
    <div class="lastlook-toc-head">
      <span class="kicker">Skill Outline</span>
      <div class="lastlook-toc-actions">
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-expand-all">Expand</button>
        <span class="muted">·</span>
        <button type="button" class="lastlook-toc-ctrl" id="lastlook-collapse-all">Collapse</button>
      </div>
    </div>
    <a href="#sec-install" data-toc-link="sec-install"><span>1. Install by Harness</span><small>{{len .HarnessGuides}}</small></a>
    <a href="#sec-overview" data-toc-link="sec-overview"><span>2. Overview &amp; Inputs</span><small>{{.Doc.QualityScore}}/100</small></a>
    <a href="#sec-steps" data-toc-link="sec-steps"><span>3. Golden Path</span><small>{{len .SK.Steps}}</small></a>
    <a href="#sec-guardrails" data-toc-link="sec-guardrails"><span>4. Guardrails &amp; Pitfalls</span><small>{{len .SK.Guardrails}}</small></a>
    <a href="#sec-hygiene" data-toc-link="sec-hygiene"><span>5. Verification &amp; Hygiene</span><small>{{len .SK.Verification}}</small></a>
    <a href="#sec-markdown" data-toc-link="sec-markdown"><span>6. Raw SKILL.md</span><small>{{.SK.LineCount}}L</small></a>
  </aside>

  <div class="lastlook-sections stack">
    <section id="sec-install" class="card lastlook-sec" data-lastlook-sec data-skilled-harnesses>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>1. How to Install in Each Harness</h2></div>
        <span class="lastlook-sec-summary">Recommended: {{.ScopeLabel}} scope</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p class="muted" style="margin:0">Pick your coding agent below for exact <strong>Repository</strong> and <strong>Global</strong> paths. Use <strong>Copy SKILL.md</strong> or <strong>↓ Download SKILL.md</strong> above, then place the file at the path shown.</p>

        <div class="skilled-harness-tabs" role="tablist" aria-label="Coding agent harnesses">
          {{range .HarnessGuides}}
          <button type="button" role="tab" class="lastlook-pill-btn{{if eq .ID $.DefaultHarnessID}} is-on{{end}}" data-harness-tab="{{.ID}}" aria-selected="{{if eq .ID $.DefaultHarnessID}}true{{else}}false{{end}}">
            <span>{{.ShortLabel}}</span>{{if .Detected}}<span class="skilled-detected-dot" title="Detected from source session"> · detected</span>{{end}}
          </button>
          {{end}}
        </div>

        {{range .HarnessGuides}}
        <div class="skilled-harness-panel stack-sm" data-harness-panel="{{.ID}}"{{if ne .ID $.DefaultHarnessID}} hidden{{end}}>
          <div class="subgroup-head">
            <div>
              <h3 style="margin:0">{{.Name}}</h3>
              <span class="muted" style="font-size:0.82rem">{{.Badge}}</span>
            </div>
            <div class="lastlook-diff-filters" role="group" aria-label="Install scope">
              <button type="button" class="lastlook-pill-btn is-on" data-install-scope="project">Project (Repo)</button>
              <button type="button" class="lastlook-pill-btn" data-install-scope="global">Global (Machine)</button>
            </div>
          </div>

          <div class="skilled-install-pane stack-sm" data-scope-pane="project">
            <div class="skilled-path-box">
              <span class="kicker">Repository path</span>
              <code id="path-proj-{{.ID}}">{{.ProjectPath}}</code>
              <button type="button" class="ghost btn btn-xs" data-copy-text-target="path-proj-{{.ID}}">Copy path</button>
            </div>
            <div class="skilled-cmd-box">
              <div class="subgroup-head">
                <span class="kicker">Install into repository</span>
                <button type="button" class="ghost btn btn-xs" data-copy-text-target="cmd-proj-{{.ID}}">Copy command</button>
              </div>
              <pre class="lastlook-diff-pre"><code id="cmd-proj-{{.ID}}">{{.ProjectCommand}}</code></pre>
            </div>
            {{if .CurlProjectCmd}}
            <div class="skilled-cmd-box">
              <div class="subgroup-head">
                <span class="kicker">One-liner (public link)</span>
                <button type="button" class="ghost btn btn-xs" data-copy-text-target="curl-proj-{{.ID}}">Copy curl</button>
              </div>
              <pre class="lastlook-diff-pre"><code id="curl-proj-{{.ID}}">{{.CurlProjectCmd}}</code></pre>
            </div>
            {{end}}
          </div>

          <div class="skilled-install-pane stack-sm" data-scope-pane="global" hidden>
            <div class="skilled-path-box">
              <span class="kicker">Global user path</span>
              <code id="path-glob-{{.ID}}">{{.GlobalPath}}</code>
              <button type="button" class="ghost btn btn-xs" data-copy-text-target="path-glob-{{.ID}}">Copy path</button>
            </div>
            <div class="skilled-cmd-box">
              <div class="subgroup-head">
                <span class="kicker">Install globally on this machine</span>
                <button type="button" class="ghost btn btn-xs" data-copy-text-target="cmd-glob-{{.ID}}">Copy command</button>
              </div>
              <pre class="lastlook-diff-pre"><code id="cmd-glob-{{.ID}}">{{.GlobalCommand}}</code></pre>
            </div>
            {{if .CurlGlobalCmd}}
            <div class="skilled-cmd-box">
              <div class="subgroup-head">
                <span class="kicker">One-liner (public link)</span>
                <button type="button" class="ghost btn btn-xs" data-copy-text-target="curl-glob-{{.ID}}">Copy curl</button>
              </div>
              <pre class="lastlook-diff-pre"><code id="curl-glob-{{.ID}}">{{.CurlGlobalCmd}}</code></pre>
            </div>
            {{end}}
          </div>

          <div class="gc-expected-box">
            <strong>Activate &amp; invoke:</strong> {{.InvokeHint}}
            {{if .Notes}}<div class="muted" style="margin-top:4px;font-size:0.84rem">{{.Notes}}</div>{{end}}
          </div>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-overview" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>2. Overview, Trigger Description &amp; Inputs</h2></div>
        <span class="lastlook-sec-summary">{{.Doc.QualityScore}}/100 · {{.ScopeLabel}}</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <p class="lastlook-lead">{{.SK.Summary}}</p>
        {{if .SK.KPIs}}
        <div class="audit-kpi-grid">
          {{range .SK.KPIs}}
          <a class="audit-kpi-card is-{{.Severity}}" href="#{{.JumpSec}}">
            <div class="audit-kpi-top"><span class="kicker">{{.Label}}</span><span class="lastlook-sev-badge">{{.Badge}}</span></div>
            <strong>{{.Headline}}</strong>
            <span class="muted">{{.Detail}}</span>
          </a>
          {{end}}
        </div>
        {{end}}

        <div class="skilled-frontmatter-card">
          <div class="subgroup-head">
            <strong>YAML Frontmatter Trigger</strong>
            <span class="chip">{{.ScopeLabel}} scope</span>
          </div>
          <p style="margin:6px 0 4px"><strong>Name:</strong> <code>{{.SK.SkillName}}</code></p>
          <p style="margin:0 0 6px"><strong>Description:</strong> {{.SK.Description}}</p>
          {{if .SK.ScopeReason}}<p class="muted" style="margin:0;font-size:0.84rem">{{.SK.ScopeReason}}</p>{{end}}
        </div>

        {{if .SK.WhenToUse}}
        <h3 style="margin:8px 0 4px">When to Use</h3>
        <ul style="margin:0;padding-left:20px">
          {{range .SK.WhenToUse}}<li>{{.}}</li>{{end}}
        </ul>
        {{end}}

        {{if .SK.Parameters}}
        <h3 style="margin:8px 0 4px">Prerequisites &amp; Parameterized Inputs</h3>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Placeholder</th><th>Required</th><th>Description</th><th>Example</th></tr></thead>
            <tbody>
              {{range .SK.Parameters}}
              <tr>
                <td><code>{{.Name}}</code></td>
                <td>{{if .Required}}<span class="chip chip-fw">Required</span>{{else}}<span class="chip">Optional</span>{{end}}</td>
                <td>{{.Description}}</td>
                <td>{{if .Example}}<code>{{.Example}}</code>{{else}}—{{end}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}

        {{if and .InSameOrg .SK.SourceSessions}}
        <h3 style="margin:8px 0 4px">Source Sessions ({{len .SK.SourceSessions}})</h3>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Session</th><th>Repo / Branch</th><th>Harness</th><th>Runs</th><th></th></tr></thead>
            <tbody>
              {{range .SK.SourceSessions}}
              <tr>
                <td><strong>{{.Title}}</strong><br><code class="muted">{{.SessionID}}</code></td>
                <td>{{if .GitRepo}}{{.GitRepo}}{{if .GitBranch}} ({{.GitBranch}}){{end}}{{else}}—{{end}}</td>
                <td>{{if .Harness}}{{.Harness}}{{else}}—{{end}}</td>
                <td>{{.RunCount}}</td>
                <td><a class="ghost btn btn-xs" href="/app/sessions/{{.SessionID}}">Replay →</a></td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-steps" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>3. Step-by-Step Procedure (Golden Path)</h2></div>
        <span class="lastlook-sec-summary">{{len .SK.Steps}} step(s)</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{range .SK.Steps}}
        <article class="gc-step-card">
          <div class="gc-step-head">
            <span class="gc-step-num">{{.StepNumber}}</span>
            <h3 class="gc-step-title">{{.Title}}</h3>
          </div>
          <p class="gc-step-instruction">{{.Instruction}}</p>
          {{if .Files}}
          <div class="chips" style="margin-bottom:8px">
            {{range .Files}}<code class="chip chip-repo">{{.}}</code>{{end}}
          </div>
          {{end}}
          {{if .Command}}<pre class="lastlook-diff-pre"><code>{{.Command}}</code></pre>{{end}}
          {{if .ExpectedResult}}<p class="gc-expected-box"><strong>Expected outcome:</strong> {{.ExpectedResult}}</p>{{end}}
        </article>
        {{end}}
      </div>
    </section>

    <section id="sec-guardrails" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>4. Guardrails &amp; Troubleshooting</h2></div>
        <span class="lastlook-sec-summary">{{len .SK.Guardrails}} guardrail(s) · {{len .SK.Troubleshooting}} pitfall(s)</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if .SK.Guardrails}}
        <div class="lastlook-findings-grid">
          {{range .SK.Guardrails}}
          <div class="lastlook-finding-card is-{{if eq .Severity "critical"}}high{{else if eq .Severity "high"}}medium{{else}}low{{end}}">
            <h3>{{.Title}}</h3>
            <p>{{.Rule}}</p>
            {{if .Rationale}}<p class="muted" style="margin:6px 0 0;font-size:0.84rem">{{.Rationale}}</p>{{end}}
          </div>
          {{end}}
        </div>
        {{end}}

        {{if .SK.Troubleshooting}}
        <h3 style="margin:8px 0 4px">Troubleshooting &amp; Known Pitfalls</h3>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Symptom</th><th>Cause</th><th>Verified Fix</th></tr></thead>
            <tbody>
              {{range .SK.Troubleshooting}}
              <tr>
                <td><strong>{{.Symptom}}</strong></td>
                <td>{{.Cause}}</td>
                <td>{{.Resolution}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-hygiene" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>5. Verification Checklist &amp; Skill Hygiene</h2></div>
        <span class="lastlook-sec-summary">{{.Doc.QualityScore}}/100</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        {{if .SK.Verification}}
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Check</th><th>Command</th><th>Expected Outcome</th></tr></thead>
            <tbody>
              {{range .SK.Verification}}
              <tr>
                <td><strong>{{.Check}}</strong></td>
                <td>{{if .Command}}<code>{{.Command}}</code>{{else}}—{{end}}</td>
                <td>{{.Expected}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}

        {{if .SK.HygieneChecks}}
        <h3 style="margin:8px 0 4px">Skill Portability &amp; Secret Hygiene</h3>
        <div class="lastlook-table-wrap">
          <table class="lastlook-table">
            <thead><tr><th>Check</th><th>Status</th><th>Details</th></tr></thead>
            <tbody>
              {{range .SK.HygieneChecks}}
              <tr>
                <td><strong>{{.Label}}</strong></td>
                <td><span class="lastlook-verdict-pill {{if eq .Status "pass"}}is-safe{{else}}is-warn{{end}}">{{upper .Status}}</span></td>
                <td>{{.Detail}}</td>
              </tr>
              {{end}}
            </tbody>
          </table>
        </div>
        {{end}}
      </div>
    </section>

    <section id="sec-markdown" class="card lastlook-sec" data-lastlook-sec>
      <div class="lastlook-sec-head" data-sec-toggle role="button" tabindex="0" aria-expanded="true">
        <div class="lastlook-sec-title-wrap"><span class="lastlook-sec-caret">▾</span><h2>6. Raw SKILL.md Markdown</h2></div>
        <span class="lastlook-sec-summary">{{.SK.LineCount}} lines</span>
      </div>
      <div class="lastlook-sec-body stack-sm">
        <div class="subgroup-head">
          <span class="muted">Save as <code>SKILL.md</code> inside your harness's <code>skills/{{.SK.SkillName}}/</code> directory.</span>
          <div class="row">
            <button type="button" class="btn btn-xs js-copy-skilled-md">Copy SKILL.md</button>
            <a class="ghost btn btn-xs" href="{{.DownloadHref}}" download="SKILL.md">↓ Download SKILL.md</a>
            <a class="ghost btn btn-xs" href="{{.DownloadSlugHref}}" download="{{.SK.SkillName}}-SKILL.md">Download {{.SK.SkillName}}-SKILL.md</a>
            <a class="ghost btn btn-xs" href="{{.MarkdownHref}}" target="_blank" rel="noopener">Raw .md ↗</a>
          </div>
        </div>
        <pre class="lastlook-diff-pre skilled-raw-md-pre"><code>{{.RenderedMarkdown}}</code></pre>
      </div>
    </section>
    `+pluginCollabSectionPartial+`
  </div>
</div>
<textarea id="lastlook-raw-markdown" hidden readonly>{{.RenderedMarkdown}}</textarea>
{{end}}
</main>
`+marketplaceModalScript+skilledScript+pluginCollabScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))

var skilledSettingsTmpl = template.Must(template.New("skilled_settings").Funcs(skilledTemplateFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Skilled Settings · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}
<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/skilled">← Back to Skilled</a> · <a href="/app/settings">Organization Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>Skilled Plugin Settings</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Enabled for your account</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Configure default analysis depth and organization, team, or squad access for Skilled.</p>
</section>

<section class="card stack-sm">
  <div class="subgroup-head">
    <h2>Trigger Mode</h2>
    <span class="badge">On-demand only</span>
  </div>
  <p class="muted" style="margin:0"><strong>Skilled is strictly on-demand only.</strong> It never auto-runs on session completion or historical backfill—skills are synthesized only when you explicitly select one or more sessions on the <a href="/app/marketplace/skilled">Skilled workspace</a> or click <strong>🛠 Skilled</strong> on a session.</p>
</section>

<section class="card stack-sm" id="skilled-depth-settings">
  <div class="subgroup-head">
    <h2>Default Analysis Depth</h2>
    <span class="badge">Current: {{.AnalysisDepthLabel}}</span>
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/skilled/settings" class="stack-sm">
    <input type="hidden" name="action" value="analysis_depth">
    <input type="hidden" name="return_to" value="settings">
    <div class="lastlook-mode-grid">
      <label class="lastlook-mode-card{{if ne .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="standard"{{if ne .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Standard ({{.StandardCredits}} credits / skill)</strong>
          <span>Fast single- or multi-session distillation into a clean, parameterized SKILL.md.</span>
        </div>
      </label>
      <label class="lastlook-mode-card{{if eq .AnalysisDepth "deep"}} is-selected{{end}}">
        <input type="radio" name="analysis_depth" value="deep"{{if eq .AnalysisDepth "deep"}} checked{{end}}>
        <div class="lastlook-mode-copy">
          <strong>Deep ({{.DeepCredits}} credits / skill · 2× credits)</strong>
          <span>Deeper cross-session reasoning for sharper guardrails, complex troubleshooting, and subtle repo conventions.</span>
        </div>
      </label>
    </div>
    <div class="row"><button type="submit" class="btn btn-sm">Save analysis depth</button></div>
  </form>
  {{else}}
  <p class="muted">Default analysis depth is currently <strong>{{.AnalysisDepthLabel}}</strong> (managed by organization admins). You can still choose Standard or Deep per skill on the Skilled page.</p>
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
        <div class="muted" style="font-size:0.8rem">Master switch for Skilled across the organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/skilled/settings">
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
        <div><strong>{{$t.Name}}</strong><div class="muted" style="font-size:0.78rem">{{if $t.InheritedDisabled}}Inherited disabled from org{{else if $t.EffectiveEnabled}}Enabled for team{{else}}Disabled for team{{end}}</div></div>
        {{if $t.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/skilled/settings">
          <input type="hidden" name="action" value="team_toggle">
          <input type="hidden" name="return_to" value="settings">
          <input type="hidden" name="team_id" value="{{$t.ID}}">
          <input type="hidden" name="enabled" value="{{if $t.LastLookEnabled}}0{{else}}1{{end}}">
          <button type="submit" role="switch" aria-checked="{{if $t.LastLookEnabled}}true{{else}}false{{end}}" class="switch-btn {{if $t.LastLookEnabled}}is-on{{end}}"><span class="switch-track"><span class="switch-thumb"></span></span><span class="switch-label">{{if $t.LastLookEnabled}}Enabled{{else}}Disabled{{end}}</span></button>
        </form>
        {{else}}<span class="badge">{{if $t.EffectiveEnabled}}Enabled{{else}}Disabled{{end}}</span>{{end}}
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
        <div><strong>{{$sq.Name}}</strong><div class="muted" style="font-size:0.78rem">{{if $sq.InheritedDisabled}}{{$sq.InheritedReason}}{{else if $sq.EffectiveEnabled}}Enabled for squad{{else}}Disabled for squad{{end}}</div></div>
        {{if $sq.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/skilled/settings">
          <input type="hidden" name="action" value="squad_toggle">
          <input type="hidden" name="return_to" value="settings">
          <input type="hidden" name="squad_id" value="{{$sq.ID}}">
          <input type="hidden" name="enabled" value="{{if $sq.LastLookEnabled}}0{{else}}1{{end}}">
          <button type="submit" role="switch" aria-checked="{{if $sq.LastLookEnabled}}true{{else}}false{{end}}" class="switch-btn {{if $sq.LastLookEnabled}}is-on{{end}}"><span class="switch-track"><span class="switch-thumb"></span></span><span class="switch-label">{{if $sq.LastLookEnabled}}Enabled{{else}}Disabled{{end}}</span></button>
        </form>
        {{else}}<span class="badge">{{if $sq.EffectiveEnabled}}Enabled{{else}}Disabled{{end}}</span>{{end}}
      </div>
    </div>
    {{end}}
  </div>
  {{end}}
</section>
</main>
`+marketplaceModalScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
