package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if s.beginBrowserLogin(w, r, "/app/settings") {
			return
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to open settings")
		return
	}
	if !p.Session {
		if wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "a signed-in session is required to open settings")
			return
		}
		s.writeGate(w, r, http.StatusForbidden, s.humanSignInRequired("manage organization settings"))
		return
	}
	s.renderSettings(w, r, p, settingsView{Error: strings.TrimSpace(r.URL.Query().Get("err"))})
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to change settings")
		return
	}
	req, err := readSettingsRequest(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid settings")
		return
	}
	if !s.csrfOK(p.Email, req.csrf) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	jsonClient := strings.Contains(r.Header.Get("Content-Type"), "json")

	// Per-member notification and UI tuning preferences are available to every signed-in org member.
	if req.action == "notifications" || req.hasNotifications {
		if !s.accounts.IsMember(r.Context(), p.OrgID, p.Email) {
			writeErr(w, http.StatusForbidden, "forbidden")
			return
		}
		cur, err := s.accounts.MemberNotifications(r.Context(), p.OrgID, p.Email)
		if err != nil {
			s.fail(w, err)
			return
		}
		ns := cur.NotifySquads
		nt := cur.NotifyTeams
		nb := cur.NotifyBackground
		np := cur.NotifyPlugins
		if req.notifySquads != nil {
			ns = *req.notifySquads
		}
		if req.notifyTeams != nil {
			nt = *req.notifyTeams
		}
		if req.notifyBackground != nil {
			nb = *req.notifyBackground
		}
		if req.notifyPlugins != nil {
			np = *req.notifyPlugins
		}
		if err := s.accounts.SetMemberNotificationSettings(r.Context(), p, tenant.NotificationSettings{
			NotifySquads:     ns,
			NotifyTeams:      nt,
			NotifyBackground: nb,
			NotifyPlugins:    np,
		}); err != nil {
			s.fail(w, err)
			return
		}
		s.notifyLive(p.OrgID, "settings_changed", "")
		if jsonClient {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"notify_squads":     ns,
				"notify_teams":      nt,
				"notify_background": nb,
				"notify_plugins":    np,
			})
			return
		}
		http.Redirect(w, r, "/app/settings", http.StatusSeeOther)
		return
	}

	if req.action == "prsync_personal" {
		if !s.accounts.IsMember(r.Context(), p.OrgID, p.Email) {
			writeErr(w, http.StatusForbidden, "forbidden")
			return
		}
		en := false
		if req.enabled != nil {
			en = *req.enabled
		}
		if err := s.accounts.SetMemberPRSyncEnabled(r.Context(), p, en); err != nil {
			s.fail(w, err)
			return
		}
		if s.runCache != nil {
			s.runCache.invalidateOrgLive(p.OrgID)
		}
		s.notifyLive(p.OrgID, "settings_changed", "")
		if jsonClient {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pr_sync_enabled": en})
			return
		}
		http.Redirect(w, r, "/app/settings", http.StatusSeeOther)
		return
	}

	if req.action == "ui_prefs" {
		if !s.accounts.IsMember(r.Context(), p.OrgID, p.Email) {
			writeErr(w, http.StatusForbidden, "forbidden")
			return
		}
		existingUI, _ := s.accounts.MemberUIPrefs(r.Context(), p.OrgID, p.Email)
		cleaned, cleanJSON := mergeRawUIPrefs(existingUI, req.uiPrefsRaw)
		if err := s.accounts.SetMemberUIPrefs(r.Context(), p, cleanJSON); err != nil {
			s.fail(w, err)
			return
		}
		if s.runCache != nil {
			s.runCache.invalidateOrgLive(p.OrgID)
		}
		s.notifyLive(p.OrgID, "settings_changed", "")
		if jsonClient {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":       true,
				"ui_prefs": cleaned,
			})
			return
		}
		http.Redirect(w, r, "/app/settings", http.StatusSeeOther)
		return
	}

	if req.action == "plugin_squad_toggle" && (s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email) || s.accounts.CanManageAnyTeam(r.Context(), p.OrgID, p.Email)) {
		s.handleGroupSettingsAction(w, r, p, req, jsonClient)
		return
	}

	if !s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}

	if req.action != "" {
		s.handleGroupSettingsAction(w, r, p, req, jsonClient)
		return
	}

	if req.hasDefaultVisibility {
		vis := strings.TrimSpace(req.defaultVisibility)
		if err := s.accounts.SetDefaultVisibility(r.Context(), p, vis); err != nil {
			if errors.Is(err, tenant.ErrDefaultVisibility) {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			s.fail(w, err)
			return
		}
		if jsonClient {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "default_visibility": vis})
			return
		}
		http.Redirect(w, r, "/app/settings", http.StatusSeeOther)
		return
	}

	if req.hasRedactPII {
		if err := s.accounts.SetRedactPII(r.Context(), p, req.redactPII); err != nil {
			s.fail(w, err)
			return
		}
		if jsonClient {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "redact_pii": req.redactPII})
			return
		}
		http.Redirect(w, r, "/app/settings", http.StatusSeeOther)
		return
	}

	if req.hasAPIKeysDisabled {
		if err := s.accounts.SetAPIKeysDisabled(r.Context(), p, req.apiKeysDisabled); err != nil {
			s.fail(w, err)
			return
		}
		s.notifyLive(p.OrgID, "settings_changed", "")
		if jsonClient {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "api_keys_disabled": req.apiKeysDisabled})
			return
		}
		http.Redirect(w, r, "/app/settings", http.StatusSeeOther)
		return
	}

	orgNow, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !orgNow.Paid() {
		writeErr(w, http.StatusForbidden, "free plans cannot change retention")
		return
	}
	_, maxRetDays, _, allowForever := orgNow.PlanRetentionLimits()
	var period *int
	if req.forever {
		if !allowForever {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("plan %s allows retention up to %d days; upgrade to Enterprise for 365+ days or forever", orgNow.PlanDisplayName(), maxRetDays))
			return
		}
	} else {
		if req.days < tenant.RetentionMin || req.days > maxRetDays {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("plan %s allows retention from %d to %d days", orgNow.PlanDisplayName(), tenant.RetentionMin, maxRetDays))
			return
		}
		period = &req.days
	}
	n, err := s.accounts.CountOrgRetentionImpact(r.Context(), orgNow, period, time.Now())
	if err != nil {
		s.fail(w, err)
		return
	}
	if n > 0 && !req.confirm {
		if jsonClient {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": "confirm retention", "would_delete": n, "days": req.days,
			})
			return
		}
		s.renderSettings(w, r, p, settingsView{Pending: true, PendingDays: req.days, WouldDelete: n})
		return
	}
	if err := s.accounts.SetRetention(r.Context(), p, period); err != nil {
		if err == tenant.ErrRetention {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("plan %s allows retention from %d to %d days", orgNow.PlanDisplayName(), tenant.RetentionMin, maxRetDays))
			return
		}
		s.fail(w, err)
		return
	}
	org, err := s.accounts.Org(r.Context(), p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.purgeOrg(r.Context(), org, retentionBatch); err != nil {
		s.fail(w, err)
		return
	}
	if jsonClient {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "would_delete": n, "forever": req.forever, "days": req.days})
		return
	}
	http.Redirect(w, r, "/app/settings", http.StatusSeeOther)
}

func (s *Server) handleGroupSettingsAction(w http.ResponseWriter, r *http.Request, p tenant.Principal, req settingsRequest, jsonClient bool) {
	ctx := r.Context()
	respondErr := func(code int, msg string) {
		if jsonClient {
			writeErr(w, code, msg)
			return
		}
		http.Redirect(w, r, "/app/settings?err="+url.QueryEscape(msg), http.StatusSeeOther)
	}

	var out map[string]any
	var opErr error
	if sharedOut, matched, sharedErr := s.executeOrgAccessAction(ctx, p, req); matched {
		out, opErr = sharedOut, sharedErr
	} else {
		switch req.action {
		case "team_create":
			var created tenant.Team
			created, opErr = s.accounts.CreateTeam(ctx, p, req.teamName)
			out = map[string]any{"ok": true, "team": map[string]any{"id": created.ID, "name": created.Name}}
		case "team_delete":
			opErr = s.accounts.DeleteTeam(ctx, p, req.teamID)
			out = map[string]any{"ok": true}
		case "team_add_member":
			opErr = s.accounts.AddTeamMember(ctx, p, req.teamID, req.email)
			out = map[string]any{"ok": true}
		case "team_remove_member":
			opErr = s.accounts.RemoveTeamMember(ctx, p, req.teamID, req.email)
			out = map[string]any{"ok": true}
		case "team_set_member_role":
			opErr = s.accounts.SetTeamMemberRole(ctx, p, req.teamID, req.email, req.role)
			out = map[string]any{"ok": true, "team_id": req.teamID, "email": req.email, "role": req.role}
		case "plugin_org_toggle":
			en := true
			if req.enabled != nil {
				en = *req.enabled
			}
			var sub tenant.PluginSubscription
			sub, opErr = s.accounts.SetPluginOrgEnabled(ctx, p, nonEmptyStr(req.pluginID, tenant.PluginLastLook), en)
			out = map[string]any{"ok": true, "enabled": sub.Enabled}
		case "plugin_team_toggle":
			en := true
			if req.enabled != nil {
				en = *req.enabled
			}
			opErr = s.accounts.SetPluginTeamEnabled(ctx, p, nonEmptyStr(req.pluginID, tenant.PluginLastLook), req.teamID, en)
			out = map[string]any{"ok": true, "team_id": req.teamID, "enabled": en}
		case "plugin_squad_toggle":
			en := true
			if req.enabled != nil {
				en = *req.enabled
			}
			opErr = s.accounts.SetPluginSquadEnabled(ctx, p, nonEmptyStr(req.pluginID, tenant.PluginLastLook), req.squadID, en)
			out = map[string]any{"ok": true, "squad_id": req.squadID, "enabled": en}
		case "plugin_trigger_mode":
			var sub tenant.PluginSubscription
			sub, opErr = s.accounts.SetPluginTriggerMode(ctx, p.OrgID, nonEmptyStr(req.pluginID, tenant.PluginLastLook), req.triggerMode)
			out = map[string]any{"ok": true, "trigger_mode": sub.TriggerMode}
		case "squad_create":
			var created tenant.Squad
			created, opErr = s.accounts.CreateSquad(ctx, p, req.teamID, req.squadName)
			out = map[string]any{"ok": true, "squad": map[string]any{"id": created.ID, "team_id": created.TeamID, "name": created.Name}}
		case "squad_delete":
			opErr = s.accounts.DeleteSquad(ctx, p, req.squadID)
			out = map[string]any{"ok": true}
		case "squad_add_member":
			opErr = s.accounts.AddSquadMember(ctx, p, req.squadID, req.email)
			out = map[string]any{"ok": true}
		case "squad_remove_member":
			opErr = s.accounts.RemoveSquadMember(ctx, p, req.squadID, req.email)
			out = map[string]any{"ok": true}
		default:
			respondErr(http.StatusBadRequest, "unknown settings action")
			return
		}
	}

	if opErr != nil {
		switch {
		case errors.Is(opErr, tenant.ErrInvalidName):
			respondErr(http.StatusBadRequest, "valid name or email is required")
		case errors.Is(opErr, tenant.ErrExists):
			respondErr(http.StatusConflict, "name already exists")
		case errors.Is(opErr, tenant.ErrNotOrgMember):
			respondErr(http.StatusBadRequest, "team members must belong to the organization")
		case errors.Is(opErr, tenant.ErrNotTeamMember):
			respondErr(http.StatusBadRequest, "squad members must belong to the squad's team")
		case errors.Is(opErr, tenant.ErrOwnerRequired):
			respondErr(http.StatusBadRequest, "cannot remove the organization owner")
		case errors.Is(opErr, tenant.ErrMemberDisabled):
			respondErr(http.StatusBadRequest, "member must be enabled first")
		case errors.Is(opErr, tenant.ErrSeatLimit):
			msg := "subscription seat limit reached; upgrade your plan or disable another member"
			if orgCur, oerr := s.accounts.Org(ctx, p.OrgID); oerr == nil {
				seatCap := orgCur.PlanSeatLimit()
				unit := "seats"
				if seatCap == 1 {
					unit = "seat"
				}
				msg = fmt.Sprintf("%s plan includes up to %d enabled %s; disable another member or upgrade your plan", orgCur.PlanDisplayName(), seatCap, unit)
			}
			respondErr(http.StatusForbidden, msg)
		case errors.Is(opErr, tenant.ErrForbidden):
			respondErr(http.StatusForbidden, "forbidden")
		case errors.Is(opErr, tenant.ErrNotFound):
			respondErr(http.StatusNotFound, "not found")
		default:
			s.fail(w, opErr)
		}
		return
	}

	s.notifyLive(p.OrgID, "settings_changed", "")
	if jsonClient {
		writeJSON(w, http.StatusOK, out)
		return
	}
	http.Redirect(w, r, "/app/settings", http.StatusSeeOther)
}

type settingsView struct {
	Pending     bool
	PendingDays int
	WouldDelete int
	Error       string
}

type teamSettingsView struct {
	tenant.Team
	AvailableMembers []string
}

type squadSettingsView struct {
	tenant.Squad
	AvailableMembers []string
}

func defaultVisLabel(vis string) string {
	switch vis {
	case "squad":
		return "squad only"
	case "team":
		return "team only"
	case "org":
		return "organization"
	default:
		return "private"
	}
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, p tenant.Principal, view settingsView) {
	ctx := r.Context()
	org, err := s.accounts.Org(ctx, p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	canManageOrg := s.accounts.CanManageOrg(ctx, p.OrgID, p.Email)
	can := canManageOrg && org.Paid()
	now := time.Now()
	days, forever, _ := org.EffectiveDays(now)
	_, maxRetDays, _, allowForever := org.PlanRetentionLimits()
	planName := org.PlanDisplayName()
	graceUntil := ""
	if end, waiting := org.GraceEnd(now); waiting {
		graceUntil = end.UTC().Format("2 Jan 2006")
	}
	shown := days
	if view.Pending {
		shown = view.PendingDays
		forever = false
	}
	var shownPtr *int
	if !forever {
		shownCopy := shown
		shownPtr = &shownCopy
	}
	impact, err := s.accounts.CountOrgRetentionImpact(ctx, org, shownPtr, now)
	if err != nil {
		s.fail(w, err)
		return
	}
	if view.Pending {
		impact = view.WouldDelete
	}

	notif, _ := s.accounts.MemberNotifications(ctx, p.OrgID, p.Email)
	uiPrefsJSON, _ := s.accounts.MemberUIPrefs(ctx, p.OrgID, p.Email)
	members, _ := s.accounts.ListOrgMembers(ctx, p.OrgID)
	teams, _ := s.accounts.ListTeams(ctx, p.OrgID)
	squads, _ := s.accounts.ListSquads(ctx, p.OrgID)

	orgEmails := make([]string, 0, len(members))
	for _, m := range members {
		orgEmails = append(orgEmails, m.Email)
	}
	teamMembersByID := make(map[string][]string, len(teams))
	teamViews := make([]teamSettingsView, 0, len(teams))
	var myTeams []string
	meLow := strings.ToLower(strings.TrimSpace(p.Email))
	for _, t := range teams {
		inTeam := make(map[string]bool, len(t.Members))
		for _, em := range t.Members {
			low := strings.ToLower(em)
			inTeam[low] = true
			if low == meLow {
				myTeams = append(myTeams, t.Name)
			}
		}
		var avail []string
		for _, em := range orgEmails {
			if !inTeam[strings.ToLower(em)] {
				avail = append(avail, em)
			}
		}
		teamMembersByID[t.ID] = t.Members
		teamViews = append(teamViews, teamSettingsView{Team: t, AvailableMembers: avail})
	}

	squadViews := make([]squadSettingsView, 0, len(squads))
	var mySquads []string
	for _, sq := range squads {
		inSquad := make(map[string]bool, len(sq.Members))
		for _, em := range sq.Members {
			low := strings.ToLower(em)
			inSquad[low] = true
			if low == meLow {
				label := sq.Name
				if sq.TeamName != "" {
					label += " (" + sq.TeamName + ")"
				}
				mySquads = append(mySquads, label)
			}
		}
		var avail []string
		for _, em := range teamMembersByID[sq.TeamID] {
			if !inSquad[strings.ToLower(em)] {
				avail = append(avail, em)
			}
		}
		squadViews = append(squadViews, squadSettingsView{Squad: sq, AvailableMembers: avail})
	}

	defVis := org.EffectiveDefaultVisibility()
	apiURL := strings.TrimRight(s.base(r), "/")
	if apiURL == "" {
		apiURL = "https://api.23step.com"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", appPageCSP())
	csrfTok := s.csrfToken(p.Email)
	var lastlookSub tenant.PluginSubscription
	hasLastLookSub := false
	var lastlookSquads []lastlookSquadSettingView
	isTeamAdmin := false
	if cs, cerr := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginLastLook); cerr == nil && cs.Active(now.UTC()) {
		lastlookSub = cs
		hasLastLookSub = true
		_, lastlookSquads, _, isTeamAdmin, _ = s.buildLastLookScopeViews(ctx, p, cs)
	}
	hasPRSyncSub := false
	prSyncOrgEnabled := false
	if ps, perr := s.accounts.GetPluginSubscription(ctx, p.OrgID, tenant.PluginPRSync); perr == nil && ps.Active(now.UTC()) {
		hasPRSyncSub = true
		prSyncOrgEnabled = ps.Enabled
	}
	orgIdentities, _ := s.accounts.ListOrgIdentities(ctx, p.OrgID)
	var orgInvites []tenant.OrgInvite
	if canManageOrg {
		orgInvites, _ = s.accounts.ListOrgInvites(ctx, p.OrgID)
	}
	inviteHighlight := ""
	if r != nil && r.URL != nil {
		inviteHighlight = strings.TrimSpace(r.URL.Query().Get("invite_created"))
	}
	viewerRole, _ := s.accounts.MemberRole(ctx, p.OrgID, p.Email)
	viewerIsOwner := viewerRole == "owner"
	prSyncPersonalEnabled, _ := s.accounts.MemberPRSyncEnabled(ctx, p.OrgID, p.Email)
	escAPI := template.HTMLEscapeString(apiURL)
	cloudDesktopOverlayHTML := template.HTML(`<div class="overlay-setting-row">
    <div class="overlay-setting-info">
      <span class="overlay-setting-title">23step Overlay desktop app (Electron · macOS &amp; Linux)</span>
      <span class="overlay-setting-desc">Want this live dock pinned over your IDE, terminal, and full-screen workspaces without keeping a browser tab open? Install via native signed packages: Homebrew on macOS (<code>brew install --cask 23step/tap/23step-overlay</code>), GPG-signed APT/RPM on Linux (<code>sudo apt-get install -y 23step-overlay</code> / <code>sudo dnf install -y 23step-overlay</code>), or download the Apple Developer ID signed &amp; notarized macOS app below. Standalone fallback: <code>curl -fsSL ` + escAPI + `/install.sh | sh -s -- --overlay</code>.</span>
      <div class="overlay-download-actions">
        <a class="btn btn-xs" href="` + escAPI + `/dist/23step-overlay-darwin-arm64.zip" download>Download macOS (Apple Silicon)</a>
        <a class="ghost btn-xs" href="` + escAPI + `/dist/23step-overlay-darwin-amd64.zip" download>Download macOS (Intel)</a>
      </div>
    </div>
  </div>`)
	liveOverlayCard := viewer.RenderLiveOverlaySettingsCard(viewer.LiveOverlaySettingsOptions{
		UIPrefsJSON:        uiPrefsJSON,
		CSRF:               csrfTok,
		DesktopAppHTML:     cloudDesktopOverlayHTML,
		IncludePluginsNote: true,
	})
	data := map[string]any{
		"Org": org, "PlanName": planName, "Days": days, "Forever": forever && !view.Pending, "Confirmed": org.RetentionConfirmed,
		"MaxRetentionDays": maxRetDays, "AllowForever": allowForever,
		"CanManage": can, "CanManageOrg": canManageOrg, "IsTeamAdmin": isTeamAdmin, "APIURL": apiURL,
		"HasLastLookSub": hasLastLookSub, "LastLookSub": lastlookSub, "LastLookSquads": lastlookSquads,
		"HasPRSyncSub": hasPRSyncSub, "PRSyncOrgEnabled": prSyncOrgEnabled, "PRSyncPersonalEnabled": prSyncPersonalEnabled,
		"DefaultVisibility": defVis, "DefaultVisibilityLabel": defaultVisLabel(defVis),
		"RedactPII": org.EffectiveRedactPII(),
		"APIKeysDisabled": org.APIKeysDisabled,
		"NotifySquads": notif.NotifySquads, "NotifyTeams": notif.NotifyTeams, "NotifyBackground": notif.NotifyBackground, "NotifyPlugins": notif.NotifyPlugins,
		"UIPrefsJSON": uiPrefsJSON,
		"LiveOverlayCard": liveOverlayCard,
		"Members": members, "Teams": teamViews, "Squads": squadViews,
		"ViewerEmail": p.Email, "ViewerIsOwner": viewerIsOwner,
		"OrgAccessHTML": renderOrgAccessHTML(buildOrgAccessData(org, members, p.Email, "/app/settings", csrfTok, orgInvites, func(tok string) string { return s.inviteShareURL(r, tok) }, inviteHighlight, orgIdentities...)),
		"MyTeams": myTeams, "MySquads": mySquads,
		"Free": !org.Paid(), "GraceUntil": graceUntil, "Impact": impact,
		"Pending": view.Pending, "PendingDays": view.PendingDays, "Error": view.Error,
		"CSRF": csrfTok, "Header": s.pageHeader(r, "settings"),
	}
	if err := settingsTmpl.Execute(w, data); err != nil {
		return
	}
}

type webUIPrefs struct {
	ShowLogo                   bool    `json:"showLogo"`
	ShowProgressBar            bool    `json:"showProgressBar"`
	PanelWidthPx               int     `json:"panelWidthPx"`
	DockEdge                   string  `json:"dockEdge"`
	DockOffsetPct              float64 `json:"dockOffsetPct"`
	DockLocked                 bool    `json:"dockLocked"`
	NotifyPrivate              bool    `json:"notifyPrivate"`
	StagePulseEnabled          bool    `json:"stagePulseEnabled"`
	StagePulseDurationSec      float64 `json:"stagePulseDurationSec"`
	BlurRadiusPx               int     `json:"blurRadiusPx"`
	StartFlashEnabled           bool    `json:"startFlashEnabled"`
	QuestionFlashEnabled        bool    `json:"questionFlashEnabled"`
	QuestionSurfaceFlashEnabled bool    `json:"questionSurfaceFlashEnabled"`
	DoneFlashEnabled            bool    `json:"doneFlashEnabled"`
	FlashCount                 int     `json:"flashCount"`
	FlashSpeedMs               int     `json:"flashSpeedMs"`
	ShotBlinkEnabled           bool    `json:"shotBlinkEnabled"`
	ShotPopupEnabled           bool    `json:"shotPopupEnabled"`
	StartPopupsEnabled         bool    `json:"startPopupsEnabled"`
	QuestionPopupsEnabled      bool    `json:"questionPopupsEnabled"`
	DonePopupsEnabled          bool    `json:"donePopupsEnabled"`
	ScreenshotPopupsEnabled    bool    `json:"screenshotPopupsEnabled"`
	BackgroundShotPopupEnabled bool    `json:"backgroundShotPopupEnabled"`
	ShotPopupSec               float64 `json:"shotPopupSec"`
	DonePopupSec               float64 `json:"donePopupSec"`
	PRSyncEnabled              *bool   `json:"prSyncEnabled,omitempty"`
	OnboardingWizardPending    *bool   `json:"onboardingWizardPending,omitempty"`
	OnboardingWizardDone       *bool   `json:"onboardingWizardDone,omitempty"`
}

func clampFloat(val, minV, maxV, fallback float64) float64 {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return fallback
	}
	if val < minV {
		return minV
	}
	if val > maxV {
		return maxV
	}
	return val
}

func sanitizeDockEdge(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "left", "top", "bottom":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "right"
	}
}

func sanitizeWebUIPrefs(raw json.RawMessage) (webUIPrefs, string) {
	defaults := webUIPrefs{
		ShowLogo:                   true,
		ShowProgressBar:            false,
		PanelWidthPx:               400,
		DockEdge:                   "right",
		DockOffsetPct:              50,
		DockLocked:                 false,
		NotifyPrivate:              true,
		StagePulseEnabled:          true,
		StagePulseDurationSec:      2.3,
		BlurRadiusPx:               6,
		StartFlashEnabled:           true,
		QuestionFlashEnabled:        true,
		QuestionSurfaceFlashEnabled: false,
		DoneFlashEnabled:            true,
		FlashCount:                 3,
		FlashSpeedMs:               560,
		ShotBlinkEnabled:           true,
		ShotPopupEnabled:           true,
		StartPopupsEnabled:         true,
		QuestionPopupsEnabled:      true,
		DonePopupsEnabled:          true,
		ScreenshotPopupsEnabled:    true,
		BackgroundShotPopupEnabled: true,
		ShotPopupSec:               4.8,
		DonePopupSec:               12.0,
	}
	var src struct {
		ShowLogo                   *bool    `json:"showLogo"`
		ShowProgressBar            *bool    `json:"showProgressBar"`
		PanelWidthPx               *float64 `json:"panelWidthPx"`
		DockEdge                   *string  `json:"dockEdge"`
		DockOffsetPct              *float64 `json:"dockOffsetPct"`
		DockLocked                 *bool    `json:"dockLocked"`
		NotifyPrivate              *bool    `json:"notifyPrivate"`
		StagePulseEnabled          *bool    `json:"stagePulseEnabled"`
		StagePulseDurationSec      *float64 `json:"stagePulseDurationSec"`
		BlurRadiusPx               *float64 `json:"blurRadiusPx"`
		StartFlashEnabled           *bool    `json:"startFlashEnabled"`
		QuestionFlashEnabled        *bool    `json:"questionFlashEnabled"`
		QuestionSurfaceFlashEnabled *bool    `json:"questionSurfaceFlashEnabled"`
		DoneFlashEnabled            *bool    `json:"doneFlashEnabled"`
		FlashCount                 *float64 `json:"flashCount"`
		FlashSpeedMs               *float64 `json:"flashSpeedMs"`
		ShotBlinkEnabled           *bool    `json:"shotBlinkEnabled"`
		ShotPopupEnabled           *bool    `json:"shotPopupEnabled"`
		StartPopupsEnabled         *bool    `json:"startPopupsEnabled"`
		QuestionPopupsEnabled      *bool    `json:"questionPopupsEnabled"`
		DonePopupsEnabled          *bool    `json:"donePopupsEnabled"`
		ScreenshotPopupsEnabled    *bool    `json:"screenshotPopupsEnabled"`
		BackgroundShotPopupEnabled *bool    `json:"backgroundShotPopupEnabled"`
		ShotPopupSec               *float64 `json:"shotPopupSec"`
		DonePopupSec               *float64 `json:"donePopupSec"`
		PRSyncEnabled              *bool    `json:"prSyncEnabled"`
		OnboardingWizardPending    *bool    `json:"onboardingWizardPending"`
		OnboardingWizardDone       *bool    `json:"onboardingWizardDone"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &src)
	}
	out := defaults
	if src.ShowLogo != nil {
		out.ShowLogo = *src.ShowLogo
	}
	if src.ShowProgressBar != nil {
		out.ShowProgressBar = *src.ShowProgressBar
	}
	if src.PanelWidthPx != nil {
		out.PanelWidthPx = int(math.Round(clampFloat(*src.PanelWidthPx, 320, 640, float64(defaults.PanelWidthPx))))
	}
	if src.DockEdge != nil {
		out.DockEdge = sanitizeDockEdge(*src.DockEdge)
	}
	if src.DockOffsetPct != nil {
		out.DockOffsetPct = math.Round(clampFloat(*src.DockOffsetPct, 0, 100, defaults.DockOffsetPct)*10) / 10
	}
	if src.DockLocked != nil {
		out.DockLocked = *src.DockLocked
	}
	if src.NotifyPrivate != nil {
		out.NotifyPrivate = *src.NotifyPrivate
	}
	if src.StagePulseEnabled != nil {
		out.StagePulseEnabled = *src.StagePulseEnabled
	}
	if src.StagePulseDurationSec != nil {
		out.StagePulseDurationSec = math.Round(clampFloat(*src.StagePulseDurationSec, 0.6, 6.0, defaults.StagePulseDurationSec)*10) / 10
	}
	if src.BlurRadiusPx != nil {
		out.BlurRadiusPx = int(math.Round(clampFloat(*src.BlurRadiusPx, 0, 16, float64(defaults.BlurRadiusPx))))
	}
	if src.StartFlashEnabled != nil {
		out.StartFlashEnabled = *src.StartFlashEnabled
	}
	if src.QuestionFlashEnabled != nil {
		out.QuestionFlashEnabled = *src.QuestionFlashEnabled
	}
	if src.QuestionSurfaceFlashEnabled != nil {
		out.QuestionSurfaceFlashEnabled = *src.QuestionSurfaceFlashEnabled
	}
	if src.DoneFlashEnabled != nil {
		out.DoneFlashEnabled = *src.DoneFlashEnabled
	}
	if src.FlashCount != nil {
		out.FlashCount = int(math.Round(clampFloat(*src.FlashCount, 1, 8, float64(defaults.FlashCount))))
	}
	if src.FlashSpeedMs != nil {
		out.FlashSpeedMs = int(math.Round(clampFloat(*src.FlashSpeedMs, 200, 1200, float64(defaults.FlashSpeedMs))))
	}
	if src.ShotBlinkEnabled != nil {
		out.ShotBlinkEnabled = *src.ShotBlinkEnabled
	}
	if src.ShotPopupEnabled != nil {
		out.ShotPopupEnabled = *src.ShotPopupEnabled
	}
	if src.StartPopupsEnabled != nil {
		out.StartPopupsEnabled = *src.StartPopupsEnabled
	}
	if src.QuestionPopupsEnabled != nil {
		out.QuestionPopupsEnabled = *src.QuestionPopupsEnabled
	}
	if src.DonePopupsEnabled != nil {
		out.DonePopupsEnabled = *src.DonePopupsEnabled
	}
	if src.ScreenshotPopupsEnabled != nil {
		out.ScreenshotPopupsEnabled = *src.ScreenshotPopupsEnabled
	}
	if src.BackgroundShotPopupEnabled != nil {
		out.BackgroundShotPopupEnabled = *src.BackgroundShotPopupEnabled
	}
	if src.ShotPopupSec != nil {
		out.ShotPopupSec = math.Round(clampFloat(*src.ShotPopupSec, 1.5, 12.0, defaults.ShotPopupSec)*10) / 10
	}
	if src.DonePopupSec != nil {
		out.DonePopupSec = math.Round(clampFloat(*src.DonePopupSec, 2.0, 60.0, defaults.DonePopupSec)*10) / 10
	}
	if src.PRSyncEnabled != nil {
		v := *src.PRSyncEnabled
		out.PRSyncEnabled = &v
	}
	if src.OnboardingWizardPending != nil {
		v := *src.OnboardingWizardPending
		out.OnboardingWizardPending = &v
	}
	if src.OnboardingWizardDone != nil {
		v := *src.OnboardingWizardDone
		out.OnboardingWizardDone = &v
	}
	encoded, _ := json.Marshal(out)
	return out, string(encoded)
}

func mergeRawUIPrefs(existingRaw string, patchRaw json.RawMessage) (webUIPrefs, string) {
	m := make(map[string]any)
	if strings.TrimSpace(existingRaw) != "" {
		_ = json.Unmarshal([]byte(existingRaw), &m)
	}
	if len(patchRaw) > 0 {
		patch := make(map[string]any)
		if json.Unmarshal(patchRaw, &patch) == nil {
			for k, v := range patch {
				m[k] = v
			}
		}
	}
	merged, _ := json.Marshal(m)
	return sanitizeWebUIPrefs(merged)
}

func mergeShowProgressBarInUIPrefs(existingRaw string, enabled bool) (webUIPrefs, string) {
	m := make(map[string]any)
	if strings.TrimSpace(existingRaw) != "" {
		_ = json.Unmarshal([]byte(existingRaw), &m)
	}
	m["showProgressBar"] = enabled
	merged, _ := json.Marshal(m)
	return sanitizeWebUIPrefs(merged)
}

func (s *Server) saveLivePreferences(w http.ResponseWriter, r *http.Request) {
	if !s.requireAny(w, r, tenant.ScopeWrite, tenant.ScopeRead, tenant.ScopeUI) {
		return
	}
	p := s.caller(r)
	if p.OrgID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site preference update is not allowed")
		return
	}
	targetPrincipal := p
	if strings.TrimSpace(targetPrincipal.Email) == "" && s.accounts != nil {
		if org, err := s.accounts.Org(r.Context(), p.OrgID); err == nil {
			targetPrincipal.Email = org.OwnerEmail
		}
	}
	if strings.TrimSpace(targetPrincipal.Email) == "" {
		writeErr(w, http.StatusBadRequest, "member email not resolved")
		return
	}
	var body struct {
		ShowProgressBar      *bool           `json:"show_progress_bar"`
		ShowProgressBarCamel *bool           `json:"showProgressBar"`
		UIPrefs              json.RawMessage `json:"ui_prefs"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	valPtr := body.ShowProgressBar
	if valPtr == nil {
		valPtr = body.ShowProgressBarCamel
	}
	hasUIPrefs := len(bytesTrimSpace(body.UIPrefs)) > 0 && string(bytesTrimSpace(body.UIPrefs)) != "null"
	if valPtr == nil && !hasUIPrefs {
		writeErr(w, http.StatusBadRequest, "show_progress_bar or ui_prefs is required")
		return
	}
	existing, _ := s.accounts.MemberUIPrefs(r.Context(), p.OrgID, targetPrincipal.Email)
	var cleaned webUIPrefs
	var cleanJSON string
	if hasUIPrefs {
		cleaned, cleanJSON = mergeRawUIPrefs(existing, body.UIPrefs)
		if valPtr != nil {
			cleaned, cleanJSON = mergeShowProgressBarInUIPrefs(cleanJSON, *valPtr)
		}
	} else {
		cleaned, cleanJSON = mergeShowProgressBarInUIPrefs(existing, *valPtr)
	}
	if err := s.accounts.SetMemberUIPrefs(r.Context(), targetPrincipal, cleanJSON); err != nil {
		s.fail(w, err)
		return
	}
	if s.runCache != nil {
		s.runCache.invalidateOrgLive(p.OrgID)
	}
	s.notifyLive(p.OrgID, "settings_changed", "")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"show_progress_bar": cleaned.ShowProgressBar,
		"ui_prefs":          cleaned,
	})
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

type settingsRequest struct {
	action               string
	days                 int
	forever              bool
	confirm              bool
	defaultVisibility    string
	hasDefaultVisibility bool
	redactPII            bool
	hasRedactPII         bool
	apiKeysDisabled      bool
	hasAPIKeysDisabled   bool
	hasNotifications     bool
	notifySquads         *bool
	notifyTeams          *bool
	notifyBackground     *bool
	notifyPlugins        *bool
	uiPrefsRaw           json.RawMessage
	email                string
	orgName              string
	keyName              string
	keyScopes            string
	enabled              *bool
	autoEnableDomain     *bool
	enableExisting       bool
	teamID               string
	teamName             string
	squadID              string
	squadName            string
	role                 string
	pluginID             string
	triggerMode          string
	csrf                 string
}

func readSettingsRequest(r *http.Request) (settingsRequest, error) {
	var out settingsRequest
	if strings.Contains(r.Header.Get("Content-Type"), "json") {
		var body struct {
			Action            string          `json:"action"`
			Days              *int            `json:"days"`
			Forever           bool            `json:"forever"`
			Confirm           bool            `json:"confirm"`
			DefaultVisibility *string         `json:"default_visibility"`
			RedactPII         *bool           `json:"redact_pii"`
			APIKeysDisabled   *bool           `json:"api_keys_disabled"`
			NotifySquads      *bool           `json:"notify_squads"`
			NotifyTeams       *bool           `json:"notify_teams"`
			NotifyBackground  *bool           `json:"notify_background"`
			NotifyPlugins     *bool           `json:"notify_plugins"`
			UIPrefs           json.RawMessage `json:"ui_prefs"`
			Email             string          `json:"email"`
			OrgName           string          `json:"org_name"`
			KeyName           string          `json:"key_name"`
			Scopes            string          `json:"scopes"`
			Enabled           *bool           `json:"enabled"`
			AutoEnableDomain  *bool           `json:"auto_enable_domain"`
			EnableExisting    bool            `json:"enable_existing"`
			TeamID            string          `json:"team_id"`
			TeamName          string          `json:"team_name"`
			SquadID           string          `json:"squad_id"`
			SquadName         string          `json:"squad_name"`
			Role              string          `json:"role"`
			PluginID          string          `json:"plugin_id"`
			TriggerMode       string          `json:"trigger_mode"`
			CSRF              string          `json:"csrf"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			return out, err
		}
		out.action = strings.TrimSpace(body.Action)
		if body.Days != nil {
			out.days = *body.Days
		}
		if body.DefaultVisibility != nil {
			out.defaultVisibility = *body.DefaultVisibility
			out.hasDefaultVisibility = true
		}
		if body.RedactPII != nil {
			out.redactPII = *body.RedactPII
			out.hasRedactPII = true
		}
		if body.APIKeysDisabled != nil {
			out.apiKeysDisabled = *body.APIKeysDisabled
			out.hasAPIKeysDisabled = true
		}
		if body.NotifySquads != nil || body.NotifyTeams != nil || body.NotifyBackground != nil || body.NotifyPlugins != nil {
			out.hasNotifications = true
			out.notifySquads = body.NotifySquads
			out.notifyTeams = body.NotifyTeams
			out.notifyBackground = body.NotifyBackground
			out.notifyPlugins = body.NotifyPlugins
		}
		out.uiPrefsRaw = body.UIPrefs
		out.email = body.Email
		out.orgName = body.OrgName
		out.keyName = body.KeyName
		out.keyScopes = body.Scopes
		out.enabled = body.Enabled
		out.autoEnableDomain = body.AutoEnableDomain
		out.enableExisting = body.EnableExisting
		out.teamID = body.TeamID
		out.teamName = body.TeamName
		out.squadID = body.SquadID
		out.squadName = body.SquadName
		out.role = body.Role
		out.pluginID = body.PluginID
		out.triggerMode = body.TriggerMode
		out.forever = body.Forever
		out.confirm = body.Confirm
		out.csrf = body.CSRF
		return out, nil
	}
	if err := r.ParseForm(); err != nil {
		return out, err
	}
	out.action = strings.TrimSpace(r.PostForm.Get("action"))
	if out.action == "notifications" {
		out.hasNotifications = true
		ns := r.PostForm.Get("notify_squads") == "1"
		nt := r.PostForm.Get("notify_teams") == "1"
		nb := r.PostForm.Get("notify_background") == "1"
		np := r.PostForm.Get("notify_plugins") == "1"
		out.notifySquads = &ns
		out.notifyTeams = &nt
		out.notifyBackground = &nb
		out.notifyPlugins = &np
	}
	if out.action == "privacy" {
		out.action = ""
		out.hasRedactPII = true
		v := strings.TrimSpace(r.PostForm.Get("redact_pii"))
		out.redactPII = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
	} else if _, ok := r.PostForm["redact_pii"]; ok {
		out.hasRedactPII = true
		v := strings.TrimSpace(r.PostForm.Get("redact_pii"))
		out.redactPII = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
	}
	if out.action == "auth_policy" {
		out.action = ""
		out.hasAPIKeysDisabled = true
		v := strings.TrimSpace(r.PostForm.Get("api_keys_disabled"))
		out.apiKeysDisabled = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
	} else if _, ok := r.PostForm["api_keys_disabled"]; ok {
		out.hasAPIKeysDisabled = true
		v := strings.TrimSpace(r.PostForm.Get("api_keys_disabled"))
		out.apiKeysDisabled = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
	}
	if _, ok := r.PostForm["default_visibility"]; ok {
		out.defaultVisibility = r.PostForm.Get("default_visibility")
		out.hasDefaultVisibility = true
	}
	if _, ok := r.PostForm["enabled"]; ok {
		v := r.PostForm.Get("enabled")
		en := v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
		out.enabled = &en
	}
	if _, ok := r.PostForm["auto_enable_domain"]; ok {
		v := r.PostForm.Get("auto_enable_domain")
		ae := v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
		out.autoEnableDomain = &ae
	}
	out.enableExisting = r.PostForm.Get("enable_existing") == "1" || strings.EqualFold(r.PostForm.Get("enable_existing"), "true")
	out.email = r.PostForm.Get("email")
	out.orgName = r.PostForm.Get("org_name")
	out.teamID = r.PostForm.Get("team_id")
	out.teamName = r.PostForm.Get("team_name")
	out.squadID = r.PostForm.Get("squad_id")
	out.squadName = r.PostForm.Get("squad_name")
	out.role = r.PostForm.Get("role")
	out.pluginID = r.PostForm.Get("plugin_id")
	out.triggerMode = r.PostForm.Get("trigger_mode")
	if r.FormValue("days") != "" {
		days, err := strconv.Atoi(r.FormValue("days"))
		if err != nil {
			return out, err
		}
		out.days = days
	}
	out.forever = r.FormValue("forever") == "1"
	out.confirm = r.FormValue("confirm") == "yes"
	out.csrf = r.FormValue("csrf")
	return out, nil
}

func (s *Server) csrfToken(email string) string {
	exp := time.Now().Add(2 * time.Hour).Unix()
	payload := "csrf\n" + strings.ToLower(strings.TrimSpace(email)) + "\n" + strconv.FormatInt(exp, 10)
	mac := hmac.New(sha256.New, s.sessionKey())
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) csrfOK(email, token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, s.sessionKey())
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return false
	}
	fields := strings.Split(string(payload), "\n")
	if len(fields) != 3 || fields[0] != "csrf" {
		return false
	}
	if !strings.EqualFold(fields[1], strings.TrimSpace(email)) {
		return false
	}
	exp, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	return true
}

var settingsTmpl = template.Must(template.New("settings").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Settings · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap stack">
{{if .Error}}<div class="card settings-alert" role="alert">{{.Error}}</div>{{end}}
<section class="card"><h1>Retention</h1>
<p class="muted">Screenshot media and text history are decoupled by tier: Free keeps screenshots for 14 days and step text, diffs, MCP history, and Lore citations for 30 days; Pro up to 30d screenshots / 180d text; Team up to 90d screenshots / 365d text; Enterprise 365+ days or forever. Saving a shorter period shows how many steps that would delete before it happens.</p>
{{if .Free}}
<p>Free plans keep screenshots for 14 days and step text/metadata for 30 days.</p>
{{if .GraceUntil}}<p>You changed to Free recently, so nothing is deleted until {{.GraceUntil}}. After that, {{.Impact}} steps will be deleted.</p>{{else}}<p>{{.Impact}} steps are older than 30 days.</p>{{end}}
<p class="row"><a class="btn" href="/app/billing">Upgrade to change retention</a></p>
{{else if .CanManage}}
<form method="POST" action="/app/settings">
<input type="hidden" name="csrf" value="{{.CSRF}}">
{{if .Pending}}
<input type="hidden" name="confirm" value="yes">
<input type="hidden" name="days" value="{{.PendingDays}}">
<p><strong>{{.Impact}} steps will be deleted.</strong></p>
<p class="row"><button class="bad" type="submit">Delete {{.Impact}} steps and save {{.PendingDays}} days</button><a class="ghost btn" href="/app/settings">Cancel</a></p>
{{else}}
<label>Keep steps for <input name="days" type="number" min="1" max="{{.MaxRetentionDays}}" value="{{.Days}}" aria-label="Retention days"> days</label>
{{if .AllowForever}}<label class="row"><input type="checkbox" name="forever" value="1" {{if .Forever}}checked{{end}} aria-label="Keep forever"> Keep forever (365+ days / unlimited)</label>{{else}}<p class="muted">{{.PlanName}} includes up to {{.MaxRetentionDays}}-day retention. Upgrade to Enterprise for 365+ days or forever.</p>{{end}}
<p>{{if .Forever}}No steps will be deleted.{{else}}{{.Impact}} steps will be deleted.{{end}}</p>
<p class="row"><button type="submit">Save</button></p>
{{end}}
</form>
{{if and .AllowForever (not .Confirmed)}}<p class="muted">Enterprise retention is 365+ days. Nothing is removed unless you save a finite period.</p>{{end}}
{{else}}<p>Only an org owner can change this. The current period is {{if .Forever}}forever{{else}}{{.Days}} days{{end}}.</p>
{{end}}
</section>

<section class="card"><h2>Default visibility</h2>
<p class="muted">Choose who can open new steps by default when an agent or browser starts recording. Only private, squad, and team steps appear in live widgets; org-wide and public steps never flood live widgets.</p>
{{if .CanManageOrg}}
<form method="POST" action="/app/settings">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<label class="row">Default visibility
  <select name="default_visibility" aria-label="Default visibility">
    <option value="private"{{if eq .DefaultVisibility "private"}} selected{{end}}>Private</option>
    <option value="squad"{{if eq .DefaultVisibility "squad"}} selected{{end}}>Squad only</option>
    <option value="team"{{if eq .DefaultVisibility "team"}} selected{{end}}>Team only</option>
    <option value="org"{{if eq .DefaultVisibility "org"}} selected{{end}}>Organization</option>
  </select>
</label>
<p class="row"><button type="submit">Save</button></p>
</form>
{{else}}
<p>Only an org owner can change this. New steps are currently {{.DefaultVisibilityLabel}} by default.</p>
{{end}}
</section>

<section class="card"><h2>Privacy &amp; Redaction</h2>
<p class="muted">Secrets (API keys, tokens, passwords, and private keys) are always redacted before storage. When PII redaction is enabled, email addresses are also redacted across newly recorded prompts, shell commands, agent traces, notes, and DOM snapshots (pixel screenshots are not modified).</p>
{{if .CanManageOrg}}
<form method="POST" action="/app/settings" class="stack-sm">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="action" value="privacy">
<div class="overlay-setting-row">
  <div class="overlay-setting-info">
    <span class="overlay-setting-title">Redact PII (email addresses)</span>
    <span class="overlay-setting-desc">Replace email addresses with <code>[redacted]</code> at ingestion across Step Context, user prompts, commands, and traces. Turn off if you want email addresses preserved for your organization.</span>
  </div>
  <label class="overlay-switch">
    <input id="pref-redact-pii" type="checkbox" name="redact_pii" value="1"{{if .RedactPII}} checked{{end}} aria-label="Redact PII (email addresses)">
    <span class="overlay-switch-track"></span>
  </label>
</div>
<p class="row"><button type="submit">Save privacy settings</button></p>
</form>
{{else}}
<p>Only an org owner can change this. PII redaction is currently {{if .RedactPII}}enabled{{else}}disabled{{end}} for this organization.</p>
{{end}}
</section>

<section class="card" id="settings-auth-policy"><h2>Authentication &amp; API Keys</h2>
<p class="muted">Members can authenticate the CLI, hooks, Desktop Overlay, and MCP via browser OAuth 2.1 (<code>23step login</code>) using short-lived, auto-refreshing tokens, or fall back to static <code>st_</code> API keys. Disable static API keys to enforce OAuth-only access across your organization.</p>
{{if .CanManageOrg}}
<form method="POST" action="/app/settings" class="stack-sm">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="action" value="auth_policy">
<div class="overlay-setting-row">
  <div class="overlay-setting-info">
    <span class="overlay-setting-title">Disable static API keys (enforce OAuth 2.1)</span>
    <span class="overlay-setting-desc">Block creating new static <code>st_</code> API keys and immediately reject existing static <code>st_</code> keys across REST, OTLP, MCP, and token sign-in. Members must sign in with <code>23step login</code> (OAuth 2.1).</span>
  </div>
  <label class="overlay-switch">
    <input id="pref-api-keys-disabled" type="checkbox" name="api_keys_disabled" value="1"{{if .APIKeysDisabled}} checked{{end}} aria-label="Disable static API keys (enforce OAuth 2.1)">
    <span class="overlay-switch-track"></span>
  </label>
</div>
<p class="row"><button type="submit">Save authentication policy</button></p>
</form>
{{else}}
<p>Only an org admin can change this. Static API keys are currently {{if .APIKeysDisabled}}<strong>disabled (OAuth 2.1 enforced)</strong>{{else}}allowed (optional fallback alongside <code>23step login</code>){{end}} for this organization.</p>
{{end}}
</section>

<section class="card"><h2>Live Notifications</h2>
<p class="muted">Configure live blinks, popups, and rail dots. Background agents and Session Marketplace plugins live in separate <strong>Background</strong> and <strong>Plugins</strong> tabs with notifications off by default; muted squad or team runs stay accessible in the <strong>Muted</strong> tab.</p>
<form method="POST" action="/app/settings" id="live-notif-form" class="stack-sm">
<input type="hidden" name="csrf" value="{{.CSRF}}" id="live-notif-csrf">
<input type="hidden" name="action" value="notifications">
<div class="overlay-setting-row">
  <div class="overlay-setting-info">
    <span class="overlay-setting-title">Background agent notifications</span>
    <span class="overlay-setting-desc">Blink, pop up start/done previews, and show rail dots for background agents (subagents, background commands, and schedules). Background screenshots still pop up unless disabled below; background agents always appear in the separate Background tab.</span>
  </div>
  <label class="overlay-switch">
    <input id="pref-notify-background" type="checkbox" name="notify_background" value="1"{{if .NotifyBackground}} checked{{end}} aria-label="Background agent notifications">
    <span class="overlay-switch-track"></span>
  </label>
</div>
<div class="overlay-setting-row">
  <div class="overlay-setting-info">
    <span class="overlay-setting-title">Plugin notifications</span>
    <span class="overlay-setting-desc">Blink, pop up previews, and show rail dots for Session Marketplace plugins (LastLook, Aegis, Attest, Lore, Stride, SchemaWatch, TestForge, and ShipLog). Plugin runs always appear in the separate Plugins tab.</span>
  </div>
  <label class="overlay-switch">
    <input id="pref-notify-plugins" type="checkbox" name="notify_plugins" value="1"{{if .NotifyPlugins}} checked{{end}} aria-label="Plugin notifications">
    <span class="overlay-switch-track"></span>
  </label>
</div>
<div class="overlay-divider"></div>
<div class="overlay-setting-row">
  <div class="overlay-setting-info">
    <span class="overlay-setting-title">Squad notifications</span>
    <span class="overlay-setting-desc">Blink, pop up previews, and show rail dots for squad runs. When off, squad runs move to the Muted tab when expanded.</span>
  </div>
  <label class="overlay-switch">
    <input id="pref-notify-squads" type="checkbox" name="notify_squads" value="1"{{if .NotifySquads}} checked{{end}} aria-label="Squad notifications">
    <span class="overlay-switch-track"></span>
  </label>
</div>
<div class="overlay-setting-row">
  <div class="overlay-setting-info">
    <span class="overlay-setting-title">Team notifications</span>
    <span class="overlay-setting-desc">Blink, pop up previews, and show rail dots for team runs. When off, team runs move to the Muted tab when expanded.</span>
  </div>
  <label class="overlay-switch">
    <input id="pref-notify-teams" type="checkbox" name="notify_teams" value="1"{{if .NotifyTeams}} checked{{end}} aria-label="Team notifications">
    <span class="overlay-switch-track"></span>
  </label>
</div>
<p class="row"><button type="submit">Save notification settings</button> <span id="live-notif-status" class="muted"></span></p>
</form>
</section>

<section class="card">
<div class="subgroup-head">
  <h2>CodeStamp</h2>
  {{if .HasPRSyncSub}}<a class="ghost btn btn-sm" href="/app/marketplace/codestamp">Plugin settings →</a>{{else}}<a class="ghost btn btn-sm" href="/app/marketplace/catalog#plugin-codestamp">Enable free in Marketplace →</a>{{end}}
</div>
<p class="muted">Automatically attaches a single live CodeStamp card to your pull requests and a 23step replay link to your commits.</p>
{{if .HasPRSyncSub}}
<form method="POST" action="/app/settings" class="stack-sm">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="action" value="prsync_personal">
<div class="overlay-setting-row">
  <div class="overlay-setting-info">
    <span class="overlay-setting-title">Attach CodeStamp to my commits and PRs</span>
    <span class="overlay-setting-desc">{{if .PRSyncOrgEnabled}}Active for your organization. Turn off to pause CodeStamp on your own sessions.{{else}}Currently paused at the organization level by an admin.{{end}}</span>
  </div>
  <label class="overlay-switch">
    <input id="pref-prsync-personal" type="checkbox" name="enabled" value="1"{{if .PRSyncPersonalEnabled}} checked{{end}} aria-label="Attach CodeStamp to my commits and PRs">
    <span class="overlay-switch-track"></span>
  </label>
</div>
<p class="row"><button type="submit">Save CodeStamp preference</button></p>
</form>
{{else}}
<p class="muted">CodeStamp is a free Session Marketplace plugin. Enable it in <a href="/app/marketplace/catalog#plugin-codestamp">Session Marketplace</a> to automatically attach a single live CodeStamp card to PRs and replay links to commits.</p>
{{end}}
</section>

<section class="card" id="org-section">
<div class="subgroup-head">
  <h2>Organization, Teams &amp; Squads</h2>
  <a class="ghost btn btn-sm" href="https://23step.com/getting-started" target="_blank" rel="noopener">Setup guide</a>
</div>
<p class="muted">Your organization includes everyone on the subscription. Control who is enabled across your domain or individually, then optionally designate teams and squads.</p>
{{if .CanManageOrg}}
<div class="group-grid">
  <div class="group-block">
    {{.OrgAccessHTML}}
  </div>

  <div class="group-block">
    <h3>Teams ({{len .Teams}})</h3>
    <form class="row" method="POST" action="/app/settings">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="action" value="team_create">
      <input name="team_name" placeholder="e.g. Platform, Product" required aria-label="New team name">
      <button type="submit">Create team</button>
    </form>
    {{if not .Teams}}<p class="muted">No teams designated yet.</p>{{end}}
    <div class="subgroups">
      {{range $team := .Teams}}
      <div class="subgroup-card">
        <div class="subgroup-head">
          <strong>{{$team.Name}} <span class="muted">({{len $team.Members}})</span></strong>
          <form method="POST" action="/app/settings">
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <input type="hidden" name="action" value="team_delete">
            <input type="hidden" name="team_id" value="{{$team.ID}}">
            <button type="submit" class="ghost btn-xs danger-ghost">Delete team</button>
          </form>
        </div>
        {{if $team.Members}}
        <ul class="member-chips">
          {{range $em := $team.Members}}
          {{$isTeamAdmin := $team.IsAdmin $em}}
          <li class="member-chip">
            <span>{{$em}}</span>
            {{if $isTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
            <form method="POST" action="/app/settings">
              <input type="hidden" name="csrf" value="{{$.CSRF}}">
              <input type="hidden" name="action" value="team_set_member_role">
              <input type="hidden" name="team_id" value="{{$team.ID}}">
              <input type="hidden" name="email" value="{{$em}}">
              <input type="hidden" name="role" value="{{if $isTeamAdmin}}member{{else}}admin{{end}}">
              <button type="submit" class="ghost btn-xs">{{if $isTeamAdmin}}Revoke admin{{else}}Make admin{{end}}</button>
            </form>
            <form method="POST" action="/app/settings" data-confirm-remove data-confirm-title="Remove user from team?" data-confirm-message="Are you sure you want to remove {{$em}} from {{$team.Name}}? They will also be removed from any squads in this team." data-confirm-target="{{$em}}" data-confirm-scope="Team: {{$team.Name}}" data-confirm-cta="Remove from team">
              <input type="hidden" name="csrf" value="{{$.CSRF}}">
              <input type="hidden" name="action" value="team_remove_member">
              <input type="hidden" name="team_id" value="{{$team.ID}}">
              <input type="hidden" name="email" value="{{$em}}">
              <button type="submit" class="ghost btn-xs danger-ghost" aria-label="Remove {{$em}} from {{$team.Name}}">Remove</button>
            </form>
          </li>
          {{end}}
        </ul>
        {{else}}
        <p class="muted">No members designated in this team yet.</p>
        {{end}}
        {{if $team.AvailableMembers}}
        <form class="row" method="POST" action="/app/settings">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="team_add_member">
          <input type="hidden" name="team_id" value="{{$team.ID}}">
          <select name="email" aria-label="Add org member to {{$team.Name}}">
            {{range $team.AvailableMembers}}<option value="{{.}}">{{.}}</option>{{end}}
          </select>
          <button type="submit" class="ghost btn-sm">Add to team</button>
        </form>
        {{end}}
      </div>
      {{end}}
    </div>
  </div>

  <div class="group-block">
    <h3>Squads ({{len .Squads}})</h3>
    {{if .Teams}}
    <form class="row" method="POST" action="/app/settings">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="action" value="squad_create">
      <select name="team_id" aria-label="Parent team for new squad">
        {{range .Teams}}<option value="{{.ID}}">{{.Name}}</option>{{end}}
      </select>
      <input name="squad_name" placeholder="e.g. Checkout, Infra" required aria-label="New squad name">
      <button type="submit">Create squad</button>
    </form>
    {{else}}
    <p class="muted">Create a team above to designate squads from its members.</p>
    {{end}}
    {{if and .Teams (not .Squads)}}<p class="muted">No squads designated yet.</p>{{end}}
    <div class="subgroups">
      {{range $squad := .Squads}}
      <div class="subgroup-card">
        <div class="subgroup-head">
          <strong>{{$squad.Name}} <span class="badge">Team: {{$squad.TeamName}}</span> <span class="muted">({{len $squad.Members}})</span></strong>
          <form method="POST" action="/app/settings">
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <input type="hidden" name="action" value="squad_delete">
            <input type="hidden" name="squad_id" value="{{$squad.ID}}">
            <button type="submit" class="ghost btn-xs danger-ghost">Delete squad</button>
          </form>
        </div>
        {{if $squad.Members}}
        <ul class="member-chips">
          {{range $em := $squad.Members}}
          <li class="member-chip">
            <span>{{$em}}</span>
            <form method="POST" action="/app/settings" data-confirm-remove data-confirm-title="Remove user from squad?" data-confirm-message="Are you sure you want to remove {{$em}} from {{$squad.Name}}?" data-confirm-target="{{$em}}" data-confirm-scope="Squad: {{$squad.Name}}" data-confirm-cta="Remove from squad">
              <input type="hidden" name="csrf" value="{{$.CSRF}}">
              <input type="hidden" name="action" value="squad_remove_member">
              <input type="hidden" name="squad_id" value="{{$squad.ID}}">
              <input type="hidden" name="email" value="{{$em}}">
              <button type="submit" class="ghost btn-xs danger-ghost" aria-label="Remove {{$em}} from {{$squad.Name}}">Remove</button>
            </form>
          </li>
          {{end}}
        </ul>
        {{else}}
        <p class="muted">No team members designated in this squad yet.</p>
        {{end}}
        {{if $squad.AvailableMembers}}
        <form class="row" method="POST" action="/app/settings">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="squad_add_member">
          <input type="hidden" name="squad_id" value="{{$squad.ID}}">
          <select name="email" aria-label="Add team member to {{$squad.Name}}">
            {{range $squad.AvailableMembers}}<option value="{{.}}">{{.}}</option>{{end}}
          </select>
          <button type="submit" class="ghost btn-sm">Add to squad</button>
        </form>
        {{else}}
        <p class="muted">Add members to {{$squad.TeamName}} to designate them into this squad.</p>
        {{end}}
      </div>
      {{end}}
    </div>
  </div>
</div>
{{else}}
<p>Organization: <strong>{{.Org.Name}}</strong> ({{len .Members}} {{if eq (len .Members) 1}}member{{else}}members{{end}})</p>
<p>Your teams: {{if .MyTeams}}{{range $i, $n := .MyTeams}}{{if $i}}, {{end}}<strong>{{$n}}</strong>{{end}}{{else}}<span class="muted">None assigned</span>{{end}}</p>
<p>Your squads: {{if .MySquads}}{{range $i, $n := .MySquads}}{{if $i}}, {{end}}<strong>{{$n}}</strong>{{end}}{{else}}<span class="muted">None assigned</span>{{end}}</p>
<p class="muted">Only an org owner or admin can change organization, team, and squad designations.</p>
{{if not .ViewerIsOwner}}
<div class="org-leave-bar">
  <span class="muted" style="font-size:0.8125rem">No longer contributing to <strong>{{.Org.Name}}</strong>?</span>
  <form method="POST" action="/app/orgs/leave" data-confirm-leave="{{.Org.Name}}">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <input type="hidden" name="org_id" value="{{.Org.ID}}">
    <button type="submit" class="ghost btn-xs danger-ghost">Leave organization</button>
  </form>
</div>
{{end}}
{{end}}
</section>

{{if .HasLastLookSub}}
<section class="card stack-sm" id="settings-lastlook-plugin">
  <div class="subgroup-head">
    <h2>✦ LastLook Plugin</h2>
    <a class="ghost btn btn-sm" href="/app/marketplace/lastlook/settings" title="LastLook Settings — Configure trigger rules and organization, team, or squad enablement for LastLook" data-plugin-tip="LastLook Settings — Configure trigger rules and organization, team, or squad enablement for LastLook">Open full LastLook settings →</a>
  </div>
  <p class="muted">Control when LastLook automatically runs on completed sessions (including Push/PR-only or On-demand only) and manage enablement across your organization, teams, and squads.</p>
  {{if .CanManageOrg}}
  <form class="row" method="POST" action="/app/settings">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <input type="hidden" name="action" value="plugin_trigger_mode">
    <input type="hidden" name="plugin_id" value="lastlook">
    <label class="row">Trigger mode
      <select name="trigger_mode" aria-label="LastLook trigger mode">
        <option value="smart_auto"{{if eq .LastLookSub.TriggerMode "smart_auto"}} selected{{end}}>Smart Auto</option>
        <option value="push_or_pr"{{if eq .LastLookSub.TriggerMode "push_or_pr"}} selected{{end}}>Push or Pull Request only</option>
        <option value="on_demand"{{if eq .LastLookSub.TriggerMode "on_demand"}} selected{{end}}>On-demand only (disable auto-triggering)</option>
        <option value="all_sessions"{{if eq .LastLookSub.TriggerMode "all_sessions"}} selected{{end}}>All sessions</option>
      </select>
    </label>
    <button type="submit" class="ghost btn-sm">Save mode</button>
  </form>
  {{end}}
  {{if and (or .CanManageOrg .IsTeamAdmin) .LastLookSquads}}
  <div class="subgroups">
    {{range $sq := .LastLookSquads}}
    <div class="subgroup-card">
      <div class="subgroup-head">
        <strong>Squad: {{$sq.Name}} <span class="badge">Team: {{$sq.TeamName}}</span></strong>
        <form method="POST" action="/app/settings">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="plugin_squad_toggle">
          <input type="hidden" name="plugin_id" value="lastlook">
          <input type="hidden" name="squad_id" value="{{$sq.ID}}">
          <input type="hidden" name="enabled" value="{{if $sq.LastLookEnabled}}0{{else}}1{{end}}">
          <button type="submit" role="switch" aria-checked="{{if $sq.LastLookEnabled}}true{{else}}false{{end}}" class="switch-btn {{if $sq.LastLookEnabled}}is-on{{end}}">
            <span class="switch-track"><span class="switch-thumb"></span></span>
            <span class="switch-label">{{if $sq.LastLookEnabled}}LastLook Enabled{{else}}LastLook Disabled{{end}}</span>
          </button>
        </form>
      </div>
    </div>
    {{end}}
  </div>
  {{end}}
</section>
{{end}}

{{.LiveOverlayCard}}
{{if .CanManageOrg}}
<dialog id="confirm-remove-user-dialog" class="confirm" aria-labelledby="confirm-remove-user-title" aria-describedby="confirm-remove-user-msg">
  <div class="confirm-head">
    <span class="confirm-icon" aria-hidden="true"><svg viewBox="0 0 16 16"><circle cx="6.25" cy="5" r="2.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M1.75 13.25a4.5 4.5 0 0 1 9 0M11 7.5h3.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg></span>
    <div>
      <h2 id="confirm-remove-user-title">Are you sure?</h2>
      <p class="muted confirm-sub" id="confirm-remove-user-msg"></p>
    </div>
  </div>
  <ul class="confirm-list" id="confirm-remove-user-target" hidden>
    <li>
      <span class="confirm-item-title" id="confirm-remove-user-email"></span>
      <span class="confirm-item-meta"><span class="confirm-item-count" id="confirm-remove-user-scope"></span></span>
    </li>
  </ul>
  <div class="confirm-actions">
    <button type="button" class="ghost" data-confirm-cancel>Cancel</button>
    <button type="button" class="bad btn-confirm-del" data-confirm-accept>Remove user</button>
  </div>
</dialog>
<script>
(function () {
  var dlg = document.getElementById("confirm-remove-user-dialog");
  if (!dlg || dlg.getAttribute("data-confirm-bound") === "1") return;
  dlg.setAttribute("data-confirm-bound", "1");

  var titleEl = document.getElementById("confirm-remove-user-title");
  var msgEl = document.getElementById("confirm-remove-user-msg");
  var targetList = document.getElementById("confirm-remove-user-target");
  var emailEl = document.getElementById("confirm-remove-user-email");
  var scopeEl = document.getElementById("confirm-remove-user-scope");
  var cancelBtn = dlg.querySelector("[data-confirm-cancel]");
  var acceptBtn = dlg.querySelector("[data-confirm-accept]");
  var pendingForm = null;
  var triggerEl = null;

  function closeDialog() {
    if (typeof dlg.close === "function" && dlg.open) {
      dlg.close();
    } else {
      dlg.removeAttribute("open");
      var restore = triggerEl;
      pendingForm = null;
      triggerEl = null;
      if (restore && typeof restore.focus === "function") {
        try { restore.focus(); } catch (e) {}
      }
    }
  }

  dlg.addEventListener("close", function () {
    // HTMLDialogElement.close() sets dlg.open=false synchronously and queues
    // the "close" event asynchronously. If the dialog was immediately re-opened
    // before the stale event ran, do not wipe the new pendingForm or steal focus.
    if (dlg.open) return;
    var restore = triggerEl;
    pendingForm = null;
    triggerEl = null;
    if (restore && typeof restore.focus === "function") {
      try { restore.focus(); } catch (e) {}
    }
  });

  dlg.addEventListener("click", function (ev) {
    if (ev.target !== dlg) return;
    var r = dlg.getBoundingClientRect();
    if (ev.clientX < r.left || ev.clientX > r.right || ev.clientY < r.top || ev.clientY > r.bottom) {
      closeDialog();
    }
  });

  if (cancelBtn) {
    cancelBtn.addEventListener("click", function () {
      closeDialog();
    });
  }

  if (acceptBtn) {
    acceptBtn.addEventListener("click", function () {
      var form = pendingForm;
      if (!form) {
        closeDialog();
        return;
      }
      pendingForm = null;
      triggerEl = null;
      acceptBtn.disabled = true;
      acceptBtn.setAttribute("aria-busy", "true");
      if (typeof dlg.close === "function" && dlg.open) {
        dlg.close();
      } else {
        dlg.removeAttribute("open");
      }
      form.setAttribute("data-confirm-approved", "1");
      if (typeof form.requestSubmit === "function") {
        form.requestSubmit();
      } else {
        if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
          window.__step23SoftNav.clearCache();
        }
        form.submit();
      }
    });
  }

  function openConfirm(form, submitter) {
    pendingForm = form;
    triggerEl = submitter || document.activeElement;
    if (titleEl) {
      titleEl.textContent = form.getAttribute("data-confirm-title") || "Are you sure?";
    }
    if (msgEl) {
      msgEl.textContent = form.getAttribute("data-confirm-message") || "Are you sure you want to remove this user?";
    }
    var target = form.getAttribute("data-confirm-target") || "";
    var scope = form.getAttribute("data-confirm-scope") || "";
    if (targetList && emailEl && scopeEl) {
      if (target) {
        emailEl.textContent = target;
        scopeEl.textContent = scope;
        scopeEl.hidden = !scope;
        targetList.hidden = false;
      } else {
        targetList.hidden = true;
      }
    }
    if (acceptBtn) {
      acceptBtn.disabled = false;
      acceptBtn.removeAttribute("aria-busy");
      acceptBtn.textContent = form.getAttribute("data-confirm-cta") || "Remove";
    }
    if (typeof dlg.showModal === "function") {
      if (!dlg.open) dlg.showModal();
    } else {
      dlg.setAttribute("open", "open");
    }
    if (cancelBtn && typeof cancelBtn.focus === "function") {
      cancelBtn.focus();
    }
  }

  var forms = document.querySelectorAll("form[data-confirm-remove]");
  for (var i = 0; i < forms.length; i++) {
    (function (form) {
      if (form.getAttribute("data-confirm-bound") === "1") return;
      form.setAttribute("data-confirm-bound", "1");
      form.addEventListener("submit", function (ev) {
        if (form.getAttribute("data-confirm-approved") === "1") {
          form.removeAttribute("data-confirm-approved");
          return;
        }
        ev.preventDefault();
        openConfirm(form, ev.submitter || form.querySelector('button[type="submit"]'));
      });
    })(forms[i]);
  }
})();
</script>
{{end}}
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
