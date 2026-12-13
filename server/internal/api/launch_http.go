package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/tenant"
)

type launchContextItemView struct {
	tenant.SessionLaunchContextItem
	IsMine     bool   `json:"is_mine"`
	OwnerEmail string `json:"owner_email,omitempty"`
}

type createLaunchBody struct {
	Hostname          string   `json:"hostname"`
	MachineID         string   `json:"machine_id,omitempty"`
	Harness           string   `json:"harness"`
	Workspace         string   `json:"workspace,omitempty"`
	Model             string   `json:"model,omitempty"`
	PermissionMode    string   `json:"permission_mode,omitempty"`
	Prompt            string   `json:"prompt"`
	Preset            string   `json:"preset,omitempty"`
	Branch            string   `json:"branch,omitempty"`
	AutoResolveTarget bool     `json:"auto_resolve_target,omitempty"`
	PreferSidecar     bool     `json:"prefer_sidecar,omitempty"`
	ContextSessions   []string `json:"context_sessions,omitempty"`
	ContextRuns       []string `json:"context_runs,omitempty"`
	ContextSteps      []string `json:"context_steps,omitempty"`
	ForceNewWithMCP   bool     `json:"force_new_with_mcp,omitempty"`
}

type claimLaunchesBody struct {
	Hostname   string   `json:"hostname"`
	MachineID  string   `json:"machine_id,omitempty"`
	Limit      int      `json:"limit,omitempty"`
	CLIVersion string   `json:"cli_version,omitempty"`
	Modes      []string `json:"modes,omitempty"`
}

func classifyCloudClaimModes(modes []string) (hasSidecar bool, hasCLI bool) {
	if len(modes) == 0 {
		return false, true
	}
	for _, raw := range modes {
		m := strings.ToLower(strings.TrimSpace(raw))
		if m == "" {
			continue
		}
		if m == tenant.LaunchModeSidecar {
			hasSidecar = true
		} else {
			hasCLI = true
		}
	}
	if !hasSidecar && !hasCLI {
		return false, true
	}
	return hasSidecar, hasCLI
}

func cloudSidecarSetupCmd(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if b == "" || strings.EqualFold(b, "https://app.23step.com") || strings.EqualFold(b, "https://api.23step.com") {
		return "23step sidecar install"
	}
	if strings.EqualFold(b, "https://dev.23step.com") {
		return "23step sidecar install --dev"
	}
	return "23step sidecar install --api " + b
}

// launchMutatePrincipal authenticates POST /app/launch and cancel requests.
// Unlike generic live-session updates, remote launch mutations:
//   - are always rejected during platform-admin perspective impersonation,
//   - require either an interactive same-site browser session or the explicit `sessions:launch` scope,
//   - never fall back to org.OwnerEmail when a token lacks a bound member email.
func (s *Server) launchMutatePrincipal(w http.ResponseWriter, r *http.Request) (tenant.Principal, string, bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.Principal{}, "", false
	}
	if _, _, inPersp := s.activePerspective(r); inPersp {
		writeErr(w, http.StatusForbidden, "session launch actions are disabled while viewing another user's perspective")
		return tenant.Principal{}, "", false
	}
	p, ok := s.optionalPrincipal(r)
	if !ok || p.OrgID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return tenant.Principal{}, "", false
	}
	if p.UploadRun != "" {
		writeErr(w, http.StatusForbidden, "upload token cannot launch sessions")
		return tenant.Principal{}, "", false
	}
	if p.Session {
		if !sameSiteLogout(r) {
			writeErr(w, http.StatusForbidden, "cross-site session launch is not allowed")
			return tenant.Principal{}, "", false
		}
	} else if !p.Has(tenant.ScopeLaunch) {
		writeErr(w, http.StatusForbidden, "missing required scope sessions:launch")
		return tenant.Principal{}, "", false
	}
	ownerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	if ownerEmail == "" {
		writeErr(w, http.StatusForbidden, "token must be bound to an individual member email to launch sessions")
		return tenant.Principal{}, "", false
	}
	return p, ownerEmail, true
}

// launchDaemonPrincipal authenticates daemon claim/status requests.
// Requires the dedicated `sessions:launch` scope and a member-bound email (never falling back to org.OwnerEmail).
func (s *Server) launchDaemonPrincipal(w http.ResponseWriter, r *http.Request) (tenant.Principal, string, bool) {
	if s.checkDisabledSession(w, r) {
		return tenant.Principal{}, "", false
	}
	if _, _, inPersp := s.activePerspective(r); inPersp {
		writeErr(w, http.StatusForbidden, "session launch daemon endpoints are disabled in perspective mode")
		return tenant.Principal{}, "", false
	}
	p, ok := s.optionalPrincipal(r)
	if !ok || p.OrgID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return tenant.Principal{}, "", false
	}
	if p.UploadRun != "" {
		writeErr(w, http.StatusForbidden, "upload token is limited to its run")
		return tenant.Principal{}, "", false
	}
	if !p.Has(tenant.ScopeLaunch) {
		writeErr(w, http.StatusForbidden, "missing required scope sessions:launch")
		return tenant.Principal{}, "", false
	}
	ownerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	if ownerEmail == "" {
		writeErr(w, http.StatusForbidden, "token must be bound to an individual member email for remote launches")
		return tenant.Principal{}, "", false
	}
	return p, ownerEmail, true
}

func (s *Server) launchAPIHintURL(r *http.Request) string {
	if base := strings.TrimRight(strings.TrimSpace(s.appURL), "/"); base != "" {
		return base
	}
	scheme := "https"
	if r.TLS == nil && !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		scheme = "http"
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return ""
	}
	return scheme + "://" + host
}

func firstNonEmptyLaunch(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func formatRunUpdatedISO(r tenant.RunMeta) string {
	sec := r.LastActivityUnix
	if sec <= 0 {
		sec = r.CreatedUnix
	}
	if sec > 1_000_000_000_000_000 {
		sec /= 1_000_000_000
	} else if sec > 1_000_000_000_000 {
		sec /= 1_000
	}
	if sec > 0 {
		return time.Unix(sec, 0).UTC().Format(time.RFC3339)
	}
	return r.CreatedAt
}

func buildCloudLaunchContextViews(runs []tenant.RunMeta, ownerEmail string) (sessions []launchContextItemView, runItems []launchContextItemView) {
	sessions = []launchContextItemView{}
	runItems = []launchContextItemView{}
	sessIdx := map[string]int{}
	ownerLow := strings.ToLower(strings.TrimSpace(ownerEmail))

	for _, r := range runs {
		isMine := ownerLow != "" && strings.EqualFold(strings.TrimSpace(r.OwnerEmail), ownerLow)
		canon := tenant.CanonicalLaunchHarness(r.Harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(r.Harness)
		}
		ws := ""
		host := ""
		if isMine {
			ws = contract.CleanLocalWorkspacePath(r.Workspace)
			host = strings.TrimSpace(r.Hostname)
		}
		title := firstNonEmptyLaunch(r.SessionTitle, r.Name, contract.PromptTitle(r.Prompt), r.ID)
		updatedAt := formatRunUpdatedISO(r)

		item := launchContextItemView{
			SessionLaunchContextItem: tenant.SessionLaunchContextItem{
				Kind:       "run",
				ID:         r.ID,
				SessionID:  strings.TrimSpace(r.SessionID),
				ShareID:    strings.TrimSpace(r.ShareID),
				Title:      firstNonEmptyLaunch(r.Name, contract.PromptTitle(r.Prompt), title),
				Harness:    hID,
				Hostname:   host,
				Workspace:  ws,
				UpdatedAt:  updatedAt,
				ErrorCount: r.ErrorCount,
			},
			IsMine: isMine,
		}
		if !isMine {
			item.OwnerEmail = strings.TrimSpace(r.OwnerEmail)
		}
		runItems = append(runItems, item)

		sid := strings.TrimSpace(r.SessionID)
		if sid == "" {
			continue
		}
		if idx, exists := sessIdx[sid]; exists {
			sessions[idx].RunCount++
			if r.ErrorCount > 0 {
				sessions[idx].ErrorCount += r.ErrorCount
			}
			if !isMine {
				sessions[idx].IsMine = false
				sessions[idx].Workspace = ""
				sessions[idx].Hostname = ""
				sessions[idx].ConversationID = ""
			}
			if sessions[idx].IsMine {
				if sessions[idx].ConversationID == "" && r.ConversationID != "" {
					sessions[idx].ConversationID = strings.TrimSpace(r.ConversationID)
				}
				if sessions[idx].Hostname == "" && host != "" {
					sessions[idx].Hostname = host
				}
				if sessions[idx].Workspace == "" && ws != "" {
					sessions[idx].Workspace = ws
				}
			}
			if sessions[idx].Harness == "" && hID != "" {
				sessions[idx].Harness = hID
			}
			if strings.TrimSpace(r.SessionTitle) != "" && sessions[idx].Title == sid {
				sessions[idx].Title = strings.TrimSpace(r.SessionTitle)
			}
			continue
		}
		convID := ""
		if isMine {
			convID = tenant.ExtractLaunchConversationID(r.ConversationID, sid)
		}
		sessIdx[sid] = len(sessions)
		sessItem := launchContextItemView{
			SessionLaunchContextItem: tenant.SessionLaunchContextItem{
				Kind:           "session",
				ID:             sid,
				SessionID:      sid,
				ConversationID: convID,
				Title:          title,
				Harness:        hID,
				Hostname:       host,
				Workspace:      ws,
				UpdatedAt:      updatedAt,
				RunCount:       1,
				ErrorCount:     r.ErrorCount,
			},
			IsMine: isMine,
		}
		if !isMine {
			sessItem.OwnerEmail = strings.TrimSpace(r.OwnerEmail)
		}
		sessions = append(sessions, sessItem)
	}
	return sessions, runItems
}

func normalizeCloudLaunchQueryRefs(rawSessions, rawRuns []string) (sessions []string, runs []string) {
	seenS := map[string]bool{}
	seenR := map[string]bool{}
	total := 0
	for _, raw := range rawSessions {
		if total >= tenant.MaxLaunchContextItems {
			return sessions, runs
		}
		sid := strings.TrimSpace(raw)
		if sid == "" || len(sid) > 256 {
			continue
		}
		if strings.HasPrefix(sid, "run:") {
			rid := strings.TrimSpace(strings.TrimPrefix(sid, "run:"))
			if rid != "" && !seenR[rid] {
				seenR[rid] = true
				runs = append(runs, rid)
				total++
			}
			continue
		}
		if !seenS[sid] {
			seenS[sid] = true
			sessions = append(sessions, sid)
			total++
		}
	}
	for _, raw := range rawRuns {
		if total >= tenant.MaxLaunchContextItems {
			return sessions, runs
		}
		rid := strings.TrimSpace(raw)
		if rid == "" || len(rid) > 256 || seenR[rid] {
			continue
		}
		seenR[rid] = true
		runs = append(runs, rid)
		total++
	}
	return sessions, runs
}

func (s *Server) hydrateCloudLaunchContext(ctx context.Context, p tenant.Principal, ownerEmail string, sessions, runItems []launchContextItemView, reqSessions, reqRuns []string) ([]launchContextItemView, []launchContextItemView) {
	wantSess, wantRuns := normalizeCloudLaunchQueryRefs(reqSessions, reqRuns)
	if len(wantSess) == 0 && len(wantRuns) == 0 {
		return sessions, runItems
	}
	haveSess := make(map[string]bool, len(sessions))
	for _, it := range sessions {
		haveSess[it.ID] = true
	}
	haveRun := make(map[string]bool, len(runItems))
	for _, it := range runItems {
		haveRun[it.ID] = true
	}
	ownerLow := strings.ToLower(strings.TrimSpace(ownerEmail))

	var extraSess []launchContextItemView
	for _, sid := range wantSess {
		if haveSess[sid] {
			continue
		}
		runs, err := s.accounts.SessionRuns(ctx, p, sid)
		if err != nil || len(runs) == 0 {
			continue
		}
		allMine := ownerLow != ""
		latest := runs[0]
		sharedOwner := ""
		for _, r := range runs {
			if !strings.EqualFold(strings.TrimSpace(r.OwnerEmail), ownerLow) {
				allMine = false
				if sharedOwner == "" && strings.TrimSpace(r.OwnerEmail) != "" {
					sharedOwner = strings.TrimSpace(r.OwnerEmail)
				}
			}
			if r.LastActivityUnix > latest.LastActivityUnix || (r.LastActivityUnix == latest.LastActivityUnix && r.CreatedUnix > latest.CreatedUnix) {
				latest = r
			}
		}
		harness := latest.Harness
		hostname := ""
		ws := ""
		convID := ""
		title := firstNonEmptyLaunch(latest.SessionTitle, latest.Name, contract.PromptTitle(latest.Prompt), sid)
		for _, r := range runs {
			if harness == "" && r.Harness != "" {
				harness = r.Harness
			}
			if allMine {
				if convID == "" && r.ConversationID != "" {
					convID = strings.TrimSpace(r.ConversationID)
				}
				if hostname == "" && r.Hostname != "" {
					hostname = strings.TrimSpace(r.Hostname)
				}
				if ws == "" && r.Workspace != "" {
					ws = contract.CleanLocalWorkspacePath(r.Workspace)
				}
			}
		}
		if allMine && convID == "" {
			convID = tenant.ExtractLaunchConversationID("", sid)
		}
		canon := tenant.CanonicalLaunchHarness(harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(harness)
		}
		view := launchContextItemView{
			SessionLaunchContextItem: tenant.SessionLaunchContextItem{
				Kind:           "session",
				ID:             sid,
				SessionID:      sid,
				ConversationID: convID,
				Title:          title,
				Harness:        hID,
				Hostname:       hostname,
				Workspace:      ws,
				UpdatedAt:      formatRunUpdatedISO(latest),
				RunCount:       len(runs),
			},
			IsMine: allMine,
		}
		if !allMine {
			view.OwnerEmail = firstNonEmptyLaunch(sharedOwner, latest.OwnerEmail)
		}
		haveSess[sid] = true
		extraSess = append(extraSess, view)
	}

	var extraRuns []launchContextItemView
	for _, rid := range wantRuns {
		if haveRun[rid] {
			continue
		}
		r, err := s.accounts.GetRun(ctx, p, rid)
		if err != nil || !s.accounts.CanViewPromptChain(ctx, p, r) {
			continue
		}
		isMine := ownerLow != "" && strings.EqualFold(strings.TrimSpace(r.OwnerEmail), ownerLow)
		hostname := ""
		ws := ""
		if isMine {
			hostname = strings.TrimSpace(r.Hostname)
			ws = contract.CleanLocalWorkspacePath(r.Workspace)
		}
		canon := tenant.CanonicalLaunchHarness(r.Harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(r.Harness)
		}
		view := launchContextItemView{
			SessionLaunchContextItem: tenant.SessionLaunchContextItem{
				Kind:       "run",
				ID:         r.ID,
				SessionID:  strings.TrimSpace(r.SessionID),
				ShareID:    strings.TrimSpace(r.ShareID),
				ErrorCount: r.ErrorCount,
				Title:     firstNonEmptyLaunch(r.Name, contract.PromptTitle(r.Prompt), r.SessionTitle, r.ID),
				Harness:   hID,
				Hostname:  hostname,
				Workspace: ws,
				UpdatedAt: formatRunUpdatedISO(r),
			},
			IsMine: isMine,
		}
		if !isMine {
			view.OwnerEmail = strings.TrimSpace(r.OwnerEmail)
		}
		haveRun[r.ID] = true
		extraRuns = append(extraRuns, view)
	}

	if len(extraSess) > 0 {
		sessions = append(extraSess, sessions...)
	}
	if len(extraRuns) > 0 {
		runItems = append(extraRuns, runItems...)
	}
	return sessions, runItems
}

func (s *Server) enrichCloudLaunchLinks(ctx context.Context, p tenant.Principal, ownerEmail string, launches []tenant.SessionLaunchJob, runs []tenant.RunMeta) {
	if len(launches) == 0 {
		return
	}
	ownerLow := strings.ToLower(strings.TrimSpace(ownerEmail))
	if ownerLow == "" {
		return
	}
	candidates := make([]contract.LaunchRunCandidate, 0, len(runs))
	seenRun := make(map[string]bool, len(runs))
	liveSessions := make(map[string]bool)
	addCandidate := func(r tenant.RunMeta) {
		if r.ID == "" || seenRun[r.ID] {
			return
		}
		if !strings.EqualFold(strings.TrimSpace(r.OwnerEmail), ownerLow) {
			return
		}
		seenRun[r.ID] = true
		sid := contract.CleanLaunchSessionID(r.SessionID)
		if sid != "" {
			liveSessions[sid] = true
		}
		candidates = append(candidates, contract.LaunchRunCandidate{
			ID:             r.ID,
			SessionID:      sid,
			ShareID:        strings.TrimSpace(r.ShareID),
			ConversationID: strings.TrimSpace(r.ConversationID),
			Hostname:       strings.TrimSpace(r.Hostname),
			Harness:        strings.TrimSpace(r.Harness),
			Workspace:      strings.TrimSpace(r.Workspace),
			Prompt:         r.Prompt,
			CreatedUnix:    r.CreatedUnix,
			LastUnix:       r.LastActivityUnix,
			IsBackground:   r.IsBackground,
		})
	}
	for _, r := range runs {
		addCandidate(r)
	}

	// Verify explicit persisted RunIDs / SessionIDs outside the top-1500 window (and drop deleted ones).
	checkedSess := make(map[string]bool)
	for i := range launches {
		j := &launches[i]
		if rid := contract.CleanLaunchLinkID(j.RunID); rid != "" && !seenRun[rid] {
			if r, err := s.accounts.GetRun(ctx, p, rid); err == nil && strings.EqualFold(strings.TrimSpace(r.OwnerEmail), ownerLow) {
				addCandidate(r)
			} else {
				j.RunID = ""
			}
		}
		sid := contract.CleanLaunchSessionID(firstNonEmptyLaunch(j.SessionID, j.ResumeSessionID))
		if sid != "" && !liveSessions[sid] && !checkedSess[sid] {
			checkedSess[sid] = true
			if sRuns, err := s.accounts.SessionRuns(ctx, p, sid); err == nil && len(sRuns) > 0 {
				for _, r := range sRuns {
					addCandidate(r)
				}
			}
		}
	}

	refs := make([]contract.LaunchJobLinkRef, len(launches))
	for i, j := range launches {
		refs[i] = contract.LaunchJobLinkRef{
			ID:                   j.ID,
			Status:               j.Status,
			Mode:                 j.Mode,
			HostKey:              j.HostKey,
			Harness:              j.Harness,
			Workspace:            j.Workspace,
			Prompt:               j.Prompt,
			EffectivePrompt:      j.EffectivePrompt,
			ResumeSessionID:      j.ResumeSessionID,
			ResumeConversationID: j.ResumeConversationID,
			SessionID:            j.SessionID,
			RunID:                j.RunID,
			ShareID:              j.ShareID,
			CreatedAt:            j.CreatedAt,
			ClaimedAt:            j.ClaimedAt,
			StartedAt:            j.StartedAt,
			FinishedAt:           j.FinishedAt,
		}
	}
	contract.ResolveLaunchJobLinks(refs, candidates)
	for i := range launches {
		if refs[i].RunID != "" && seenRun[refs[i].RunID] {
			launches[i].RunID = refs[i].RunID
			launches[i].ShareID = refs[i].ShareID
		} else {
			launches[i].RunID = ""
			launches[i].ShareID = ""
		}
		if refs[i].SessionID != "" && liveSessions[refs[i].SessionID] {
			launches[i].SessionID = refs[i].SessionID
		} else {
			launches[i].SessionID = ""
		}
	}
}

func (s *Server) launchPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	returnPath := "/app/launch"
	if raw := strings.TrimSpace(r.URL.RequestURI()); raw != "" {
		if safe, ok := safeNext(raw); ok {
			returnPath = safe
		}
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if s.beginBrowserLogin(w, r, returnPath) {
			return
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to launch sessions")
		return
	}
	if p.UploadRun != "" {
		writeErr(w, http.StatusForbidden, "upload token cannot open launch")
		return
	}
	var buf bytes.Buffer
	if err := cloudLaunchPageTmpl.Execute(&buf, struct {
		Header    template.HTML
		BaseURL   string
		CSRFToken string
	}{
		Header:  s.pageHeader(r, "launch"),
		BaseURL: s.launchAPIHintURL(r),
	}); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", appPageCSP())
	compressHTML(w)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) getLaunchData(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	if !s.requireAny(w, r, tenant.ScopeRead) {
		return
	}
	p := s.caller(r)
	if p.OrgID == "" || p.UploadRun != "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ownerEmail := strings.ToLower(strings.TrimSpace(p.Email))
	if ownerEmail == "" {
		writeErr(w, http.StatusForbidden, "account email required to list hosts")
		return
	}
	_, _, inPersp := s.activePerspective(r)
	launchesDisabled := s.accounts.OrgLaunchesDisabled(r.Context(), p.OrgID)
	canManageOrg := !inPersp && s.accounts.CanManageOrg(r.Context(), p.OrgID, ownerEmail)
	hosts, err := s.accounts.ListUserHostsWithHarnesses(r.Context(), p, ownerEmail)
	if err != nil {
		s.fail(w, err)
		return
	}
	runs, err := s.accounts.ListSteps(r.Context(), p, tenant.StepFilter{Limit: 1500, MaxLimit: 1500})
	if err != nil {
		s.fail(w, err)
		return
	}
	sessions, runItems := buildCloudLaunchContextViews(runs, ownerEmail)
	q := r.URL.Query()
	reqRuns := append([]string(nil), q["run"]...)
	reqRuns = s.resolveCloudLaunchShareRefs(r.Context(), p, q["share"], reqRuns)
	sessions, runItems = s.hydrateCloudLaunchContext(r.Context(), p, ownerEmail, sessions, runItems, q["session"], reqRuns)

	wantSess, wantRuns := normalizeCloudLaunchQueryRefs(q["session"], reqRuns)
	limit := parsePositiveIntParam(q.Get("limit"), 25, 1, 120)
	sPage := parsePositiveIntParam(q.Get("sessions_page"), 1, 1, 1000)
	rPage := parsePositiveIntParam(q.Get("runs_page"), 1, 1, 1000)
	searchQ := strings.ToLower(strings.TrimSpace(q.Get("q")))
	facet := strings.ToLower(strings.TrimSpace(q.Get("filter")))

	filtSess := filterCloudLaunchViews(sessions, searchQ, facet, hosts, false)
	filtRuns := filterCloudLaunchViews(runItems, searchQ, facet, hosts, true)
	if searchQ == "" && facet == "" {
		filtSess = promoteCloudLaunchViews(filtSess, wantSess)
		filtRuns = promoteCloudLaunchViews(filtRuns, wantRuns)
	}
	pagedSess, sTotal, sHasMore := paginateSlice(filtSess, sPage, limit)
	pagedRuns, rTotal, rHasMore := paginateSlice(filtRuns, rPage, limit)

	launches, err := s.accounts.ListSessionLaunches(r.Context(), p, ownerEmail, 40)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.enrichCloudLaunchLinks(r.Context(), p, ownerEmail, launches, runs)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"launches_disabled":     launchesDisabled,
		"can_manage_org":        canManageOrg,
		"perspective_read_only": inPersp,
		"allowed_binaries":      contract.AllowedLaunchBinaries(),
		"hosts":                 hosts,
		"sessions":              pagedSess,
		"sessions_page":         sPage,
		"sessions_limit":        limit,
		"sessions_total":        sTotal,
		"sessions_has_more":     sHasMore,
		"runs":                  pagedRuns,
		"runs_page":             rPage,
		"runs_limit":            limit,
		"runs_total":            rTotal,
		"runs_has_more":         rHasMore,
		"launches":              launches,
	})
}

func parsePositiveIntParam(raw string, defVal, minVal, maxVal int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < minVal {
		return defVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func paginateSlice[T any](items []T, page, limit int) ([]T, int, bool) {
	total := len(items)
	if limit < 1 {
		limit = 25
	}
	if page < 1 {
		page = 1
	}
	start := (page - 1) * limit
	if start >= total {
		return []T{}, total, false
	}
	end := start + limit
	if end > total {
		end = total
	}
	return items[start:end], total, end < total
}

func (s *Server) resolveCloudLaunchShareRefs(ctx context.Context, p tenant.Principal, rawShares, runIDs []string) []string {
	out := runIDs
	seen := map[string]bool{}
	for _, sh := range rawShares {
		if len(seen) >= tenant.MaxLaunchContextItems {
			break
		}
		sid := strings.TrimSpace(sh)
		if sid == "" || len(sid) > 128 || seen[sid] {
			continue
		}
		seen[sid] = true
		r, err := s.accounts.GetByShare(ctx, p, sid)
		if err != nil || !s.accounts.CanViewPromptChain(ctx, p, r) {
			continue
		}
		out = append(out, r.ID)
	}
	return out
}

func matchesCloudLaunchQuery(it launchContextItemView, q string) bool {
	if q == "" {
		return true
	}
	for _, v := range []string{it.ID, it.SessionID, it.ShareID, it.Title, it.Harness, it.Hostname, it.Workspace, it.OwnerEmail} {
		if strings.Contains(strings.ToLower(v), q) {
			return true
		}
	}
	return false
}

func isCloudSessionResumableOnAnyHost(it launchContextItemView, hosts []tenant.UserHostSummary) bool {
	if !it.IsMine || it.Kind == "run" {
		return false
	}
	src := tenant.CanonicalLaunchHarness(it.Harness)
	if !src.CLILaunchable || !src.ResumeSupported {
		return false
	}
	cid := tenant.ExtractLaunchConversationID(it.ConversationID, it.ID)
	if cid == "" || !contract.IsSafeLaunchID(cid) {
		return false
	}
	lowCID := strings.ToLower(cid)
	if (src.ID == "cursor" && strings.HasPrefix(lowCID, "bc-")) ||
		(src.ID == "claude" && (strings.HasPrefix(lowCID, "session_") || strings.HasPrefix(lowCID, "cse_"))) {
		return false
	}
	hk := tenant.NormalizeLaunchHostname(it.Hostname)
	if hk == "" {
		return false
	}
	for _, h := range hosts {
		if h.HostKey != hk {
			continue
		}
		for _, har := range h.Harnesses {
			if har.Harness == src.ID && har.CLILaunchable && har.ResumeSupported {
				return true
			}
		}
	}
	return false
}

func filterCloudLaunchViews(items []launchContextItemView, q, facet string, hosts []tenant.UserHostSummary, isRun bool) []launchContextItemView {
	if q == "" && (facet == "" || facet == "all") {
		return items
	}
	out := make([]launchContextItemView, 0, len(items))
	for _, it := range items {
		if !matchesCloudLaunchQuery(it, q) {
			continue
		}
		switch facet {
		case "resumable":
			if isRun || !isCloudSessionResumableOnAnyHost(it, hosts) {
				continue
			}
		case "errors":
			if it.ErrorCount <= 0 {
				continue
			}
		case "shared":
			if it.IsMine {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

func promoteCloudLaunchViews(items []launchContextItemView, wantIDs []string) []launchContextItemView {
	if len(wantIDs) == 0 || len(items) == 0 {
		return items
	}
	byID := make(map[string]launchContextItemView, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}
	promoted := make([]launchContextItemView, 0, len(items))
	seen := map[string]bool{}
	for _, id := range wantIDs {
		if it, ok := byID[id]; ok && !seen[id] {
			seen[id] = true
			promoted = append(promoted, it)
		}
	}
	if len(promoted) == 0 {
		return items
	}
	for _, it := range items {
		if !seen[it.ID] {
			promoted = append(promoted, it)
		}
	}
	return promoted
}

func resolveCloudAutoLaunchTarget(hosts []tenant.UserHostSummary, preferredHost, preferredHarness string) (*tenant.UserHostSummary, *tenant.HostHarnessRecord, tenant.LaunchHarnessInfo) {
	if len(hosts) == 0 {
		return nil, nil, tenant.LaunchHarnessInfo{}
	}
	pickHarnessOnHost := func(h *tenant.UserHostSummary, pref string) (*tenant.HostHarnessRecord, tenant.LaunchHarnessInfo) {
		if h == nil || len(h.Harnesses) == 0 {
			return nil, tenant.LaunchHarnessInfo{}
		}
		if strings.TrimSpace(pref) != "" {
			want := tenant.ExecutionLaunchHarness(pref)
			if want.ID == "" {
				want = tenant.CanonicalLaunchHarness(pref)
			}
			if want.CLILaunchable {
				for i := range h.Harnesses {
					if h.Harnesses[i].Harness == want.ID {
						return &h.Harnesses[i], want
					}
				}
				for i := range h.Harnesses {
					if tenant.IsCompanionHostHarness(want.ID, h.Harnesses[i].Harness) {
						return &h.Harnesses[i], want
					}
				}
			}
		}
		for i := range h.Harnesses {
			info := tenant.CanonicalLaunchHarness(h.Harnesses[i].Harness)
			if info.CLILaunchable {
				return &h.Harnesses[i], info
			}
		}
		for i := range h.Harnesses {
			info := tenant.ExecutionLaunchHarness(h.Harnesses[i].Harness)
			if info.CLILaunchable {
				return &h.Harnesses[i], info
			}
		}
		return nil, tenant.LaunchHarnessInfo{}
	}

	prefHostKey := tenant.NormalizeLaunchHostname(preferredHost)
	if prefHostKey != "" {
		for i := range hosts {
			if hosts[i].HostKey == prefHostKey {
				if rec, info := pickHarnessOnHost(&hosts[i], preferredHarness); rec != nil {
					return &hosts[i], rec, info
				}
			}
		}
	}
	for i := range hosts {
		if !hosts[i].DaemonOnline {
			continue
		}
		if rec, info := pickHarnessOnHost(&hosts[i], preferredHarness); rec != nil {
			return &hosts[i], rec, info
		}
	}
	for i := range hosts {
		if rec, info := pickHarnessOnHost(&hosts[i], preferredHarness); rec != nil {
			return &hosts[i], rec, info
		}
	}
	return nil, nil, tenant.LaunchHarnessInfo{}
}

func (s *Server) postLaunch(w http.ResponseWriter, r *http.Request) {
	p, ownerEmail, ok := s.launchMutatePrincipal(w, r)
	if !ok {
		return
	}
	if s.accounts.OrgLaunchesDisabled(r.Context(), p.OrgID) {
		writeErr(w, http.StatusForbidden, tenant.ErrLaunchesDisabled.Error())
		return
	}
	var req createLaunchBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	preset := ""
	if strings.TrimSpace(req.Preset) != "" {
		normPreset, ok := contract.NormalizeCommitAction(req.Preset)
		if !ok {
			writeErr(w, http.StatusBadRequest, "invalid preset")
			return
		}
		preset = normPreset
	}
	if prompt == "" && preset != "" {
		prompt = contract.CommitActionPrompt(preset, req.Branch)
	}
	if prompt == "" {
		writeErr(w, http.StatusBadRequest, "prompt is required")
		return
	}
	if utf8.RuneCountInString(prompt) > tenant.MaxLaunchPromptRunes {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("prompt exceeds %d characters", tenant.MaxLaunchPromptRunes))
		return
	}
	permMode, ok := tenant.NormalizePermissionMode(req.PermissionMode)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid permission_mode")
		return
	}
	if !tenant.IsValidLaunchModel(req.Model) {
		writeErr(w, http.StatusBadRequest, "invalid model identifier")
		return
	}

	ctxItems, singleSessionOwned, err := s.resolveCloudLaunchContextItems(r.Context(), p, ownerEmail, req.ContextSessions, req.ContextRuns, req.ContextSteps)
	if err != nil {
		switch {
		case errors.Is(err, tenant.ErrNotFound):
			writeErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, tenant.ErrForbidden):
			writeErr(w, http.StatusForbidden, err.Error())
		default:
			writeErr(w, http.StatusBadRequest, err.Error())
		}
		return
	}

	hosts, err := s.accounts.ListUserHostsWithHarnesses(r.Context(), p, ownerEmail)
	if err != nil {
		s.fail(w, err)
		return
	}
	var (
		matchedHost           *tenant.UserHostSummary
		matchedHarness        *tenant.HostHarnessRecord
		targetInfo            tenant.LaunchHarnessInfo
		targetHostKey         string
		sidecarPlan           contract.SessionLaunchPlan
		useSidecar            bool
		sidecarOfflineHost    string
		sidecarFallbackWanted bool
		sidecarSetupCmd       = cloudSidecarSetupCmd(s.launchAPIHintURL(r))
	)
	if req.PreferSidecar && !req.ForceNewWithMCP && len(ctxItems) == 1 && singleSessionOwned && contract.CanonicalLaunchHarness(ctxItems[0].Harness).ID == "antigravity-app" {
		wantHostKey := tenant.NormalizeLaunchHostname(firstNonEmptyLaunch(strings.TrimSpace(req.Hostname), ctxItems[0].Hostname))
		for i := range hosts {
			if wantHostKey != "" && hosts[i].HostKey == wantHostKey {
				matchedHost = &hosts[i]
				break
			}
		}
		if matchedHost != nil {
			contractItem := contract.SessionLaunchContextItem{
				Kind:           ctxItems[0].Kind,
				ID:             ctxItems[0].ID,
				SessionID:      ctxItems[0].SessionID,
				ConversationID: ctxItems[0].ConversationID,
				Harness:        ctxItems[0].Harness,
				Hostname:       ctxItems[0].Hostname,
				Workspace:      ctxItems[0].Workspace,
			}
			if sp, ok := contract.ResolveSidecarFollowUpPlan(matchedHost.Hostname, prompt, []contract.SessionLaunchContextItem{contractItem}); ok {
				if matchedHost.SidecarOnline {
					sidecarPlan = sp
					useSidecar = true
					targetInfo = tenant.CanonicalLaunchHarness("antigravity-app")
					targetHostKey = matchedHost.HostKey
					for i := range matchedHost.Harnesses {
						if matchedHost.Harnesses[i].Harness == "antigravity-app" {
							matchedHarness = &matchedHost.Harnesses[i]
							break
						}
					}
				} else {
					sidecarOfflineHost = matchedHost.Hostname
					if !req.AutoResolveTarget {
						writeErr(w, http.StatusConflict, contract.FormatSidecarOfflineError(sidecarOfflineHost, nil, nil, sidecarSetupCmd, false))
						return
					}
					sidecarFallbackWanted = true
					matchedHost = nil
				}
			} else {
				matchedHost = nil
			}
		}
	}
	if !useSidecar && req.AutoResolveTarget {
		prefHost := strings.TrimSpace(req.Hostname)
		prefHarness := strings.TrimSpace(req.Harness)
		if prefHost == "" && len(ctxItems) > 0 && singleSessionOwned {
			prefHost = ctxItems[0].Hostname
		}
		if prefHarness == "" && len(ctxItems) > 0 {
			prefHarness = ctxItems[0].Harness
		}
		matchedHost, matchedHarness, targetInfo = resolveCloudAutoLaunchTarget(hosts, prefHost, prefHarness)
		if sidecarFallbackWanted && (matchedHost == nil || matchedHarness == nil || targetInfo.ID == "" || !matchedHost.DaemonOnline) {
			writeErr(w, http.StatusConflict, contract.FormatSidecarOfflineError(sidecarOfflineHost, nil, nil, sidecarSetupCmd, true))
			return
		}
		if matchedHost == nil || matchedHarness == nil || targetInfo.ID == "" {
			writeErr(w, http.StatusBadRequest, "no CLI-launchable harness is available for auto-launch; open the Launch tab to choose a harness")
			return
		}
		targetHostKey = matchedHost.HostKey
	} else if !useSidecar {
		targetHostKey = tenant.NormalizeLaunchHostname(req.Hostname)
		if targetHostKey == "" {
			writeErr(w, http.StatusBadRequest, "hostname is required")
			return
		}
		for i := range hosts {
			if hosts[i].HostKey == targetHostKey {
				matchedHost = &hosts[i]
				break
			}
		}
		if matchedHost == nil {
			writeErr(w, http.StatusForbidden, "you can only launch sessions on hosts you have run from")
			return
		}

		targetInfo = tenant.CanonicalLaunchHarness(req.Harness)
		if targetInfo.ID == "" {
			writeErr(w, http.StatusBadRequest, "harness is required")
			return
		}
		if !targetInfo.CLILaunchable {
			msg := targetInfo.Hint
			if msg == "" {
				msg = fmt.Sprintf("harness %q cannot be launched via CLI", targetInfo.Label)
			}
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		for i := range matchedHost.Harnesses {
			if matchedHost.Harnesses[i].Harness == targetInfo.ID {
				matchedHarness = &matchedHost.Harnesses[i]
				break
			}
		}
		if matchedHarness == nil {
			for i := range matchedHost.Harnesses {
				if tenant.IsCompanionHostHarness(targetInfo.ID, matchedHost.Harnesses[i].Harness) {
					matchedHarness = &matchedHost.Harnesses[i]
					break
				}
			}
		}
		if matchedHarness == nil {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("%s has not been recorded on host %s yet; select a harness used on this host", targetInfo.Label, matchedHost.Hostname))
			return
		}
	}

	reqMachineID := strings.TrimSpace(req.MachineID)
	if reqMachineID != "" && !tenant.IsSafeLaunchID(reqMachineID) {
		writeErr(w, http.StatusBadRequest, "invalid machine_id")
		return
	}
	ws := strings.TrimSpace(req.Workspace)
	if ws != "" {
		cleanWS := contract.CleanLocalWorkspacePath(ws)
		if cleanWS == "" {
			writeErr(w, http.StatusBadRequest, "workspace must be an absolute local directory path")
			return
		}
		if contract.IsSensitiveWorkspacePath(cleanWS, "") {
			writeErr(w, http.StatusForbidden, "workspace points to a blocked root or system directory")
			return
		}
		if len(matchedHost.Workspaces) > 0 && !contract.IsWorkspaceAllowed(cleanWS, matchedHost.Workspaces) {
			writeErr(w, http.StatusForbidden, "workspace must match or sit within a workspace previously recorded on this host")
			return
		}
		ws = cleanWS
	}

	if ws == "" && len(ctxItems) == 1 && singleSessionOwned && ctxItems[0].Workspace != "" && tenant.NormalizeLaunchHostname(ctxItems[0].Hostname) == targetHostKey {
		ws = ctxItems[0].Workspace
	}
	if ws == "" && matchedHarness != nil && matchedHarness.LastWorkspace != "" {
		ws = matchedHarness.LastWorkspace
	}

	var (
		plan     tenant.SessionLaunchPlan
		execInfo tenant.LaunchHarnessInfo
		preview  string
	)
	if useSidecar {
		plan = tenant.SessionLaunchPlan{
			Mode:                 tenant.LaunchModeSidecar,
			Reason:               sidecarPlan.Reason,
			ResumeSessionID:      sidecarPlan.ResumeSessionID,
			ResumeConversationID: sidecarPlan.ResumeConversationID,
			EffectivePrompt:      sidecarPlan.EffectivePrompt,
		}
		execInfo = tenant.CanonicalLaunchHarness("antigravity-app")
		preview = contract.FormatSidecarCommandPreview(plan.ResumeConversationID, plan.EffectivePrompt)
	} else {
		if len(ctxItems) == 1 && ctxItems[0].Kind == "session" && !singleSessionOwned {
			// Never attempt native local CLI resume on a teammate's shared session, even if both
			// users share the same laptop hostname (e.g. "macbook").
			plan = tenant.SessionLaunchPlan{
				Mode:            tenant.LaunchModeMCPContext,
				Reason:          "Selected session belongs to another user; loading context via 23step MCP instead.",
				EffectivePrompt: tenant.BuildMCPContextPrompt(prompt, ctxItems),
			}
		} else {
			plan = tenant.ResolveSessionLaunchPlan(matchedHost.Hostname, targetInfo.ID, prompt, ctxItems, req.ForceNewWithMCP)
		}
		if sidecarFallbackWanted && strings.TrimSpace(sidecarOfflineHost) != "" {
			plan.Reason = fmt.Sprintf("Antigravity App sidecar is offline on %s; %s", sidecarOfflineHost, plan.Reason)
		}

		execInfo = tenant.ExecutionLaunchHarness(targetInfo.ID)
		preview, err = tenant.BuildCLILaunchPreview(targetInfo.ID, ws, strings.TrimSpace(req.Model), permMode, plan.ResumeConversationID, plan.EffectivePrompt)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	targetMachineID := reqMachineID
	if targetMachineID == "" {
		targetMachineID = strings.TrimSpace(matchedHost.DaemonMachineID)
	}
	job, err := s.accounts.CreateSessionLaunch(r.Context(), p, ownerEmail, tenant.SessionLaunchJob{
		HostKey:              matchedHost.HostKey,
		Hostname:             matchedHost.Hostname,
		TargetMachineID:      targetMachineID,
		Harness:              execInfo.ID,
		HarnessLabel:         execInfo.Label,
		Workspace:            ws,
		Model:                strings.TrimSpace(req.Model),
		PermissionMode:       permMode,
		Prompt:               prompt,
		EffectivePrompt:      plan.EffectivePrompt,
		Mode:                 plan.Mode,
		ModeReason:           plan.Reason,
		ResumeSessionID:      plan.ResumeSessionID,
		ResumeConversationID: plan.ResumeConversationID,
		ContextItems:         ctxItems,
		CommandPreview:       preview,
	})
	if errors.Is(err, tenant.ErrLaunchesDisabled) {
		writeErr(w, http.StatusForbidden, tenant.ErrLaunchesDisabled.Error())
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.notifyLiveTarget(p.OrgID, "launch_created", "", job.ID)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "launch": job})
}

func (s *Server) resolveCloudLaunchContextItems(ctx context.Context, p tenant.Principal, ownerEmail string, sessionIDs, runIDs, stepRefs []string) ([]tenant.SessionLaunchContextItem, bool, error) {
	seenSess := map[string]bool{}
	seenRun := map[string]bool{}
	var items []tenant.SessionLaunchContextItem
	singleSessionOwned := false
	ownerLow := strings.ToLower(strings.TrimSpace(ownerEmail))

	for _, raw := range sessionIDs {
		sid := strings.TrimSpace(raw)
		if sid == "" || seenSess[sid] {
			continue
		}
		seenSess[sid] = true
		if len(items) >= tenant.MaxLaunchContextItems {
			return nil, false, fmt.Errorf("at most %d context items may be selected", tenant.MaxLaunchContextItems)
		}
		runs, err := s.accounts.SessionRuns(ctx, p, sid)
		if err != nil || len(runs) == 0 {
			return nil, false, fmt.Errorf("%w: session %s", tenant.ErrNotFound, sid)
		}
		allMine := true
		latest := runs[0]
		for _, r := range runs {
			if !strings.EqualFold(strings.TrimSpace(r.OwnerEmail), ownerLow) {
				allMine = false
			}
			if r.LastActivityUnix > latest.LastActivityUnix || (r.LastActivityUnix == latest.LastActivityUnix && r.CreatedUnix > latest.CreatedUnix) {
				latest = r
			}
		}
		harness := latest.Harness
		hostname := ""
		ws := ""
		convID := ""
		title := firstNonEmptyLaunch(latest.SessionTitle, latest.Name, contract.PromptTitle(latest.Prompt), sid)
		for _, r := range runs {
			if harness == "" && r.Harness != "" {
				harness = r.Harness
			}
			if allMine {
				if convID == "" && r.ConversationID != "" {
					convID = strings.TrimSpace(r.ConversationID)
				}
				if hostname == "" && r.Hostname != "" {
					hostname = strings.TrimSpace(r.Hostname)
				}
				if ws == "" && r.Workspace != "" {
					ws = contract.CleanLocalWorkspacePath(r.Workspace)
				}
			}
		}
		if allMine && convID == "" {
			convID = tenant.ExtractLaunchConversationID("", sid)
		}
		canon := tenant.CanonicalLaunchHarness(harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(harness)
		}
		if len(items) == 0 {
			singleSessionOwned = allMine
		}
		items = append(items, tenant.SessionLaunchContextItem{
			Kind:           "session",
			ID:             sid,
			SessionID:      sid,
			ConversationID: convID,
			Title:          title,
			Harness:        hID,
			Hostname:       hostname,
			Workspace:      ws,
			RunCount:       len(runs),
		})
	}

	for _, raw := range runIDs {
		rid := strings.TrimSpace(raw)
		if rid == "" || seenRun[rid] {
			continue
		}
		seenRun[rid] = true
		if len(items) >= tenant.MaxLaunchContextItems {
			return nil, false, fmt.Errorf("at most %d context items may be selected", tenant.MaxLaunchContextItems)
		}
		r, err := s.accounts.GetRun(ctx, p, rid)
		if err != nil {
			if errors.Is(err, tenant.ErrForbidden) {
				return nil, false, fmt.Errorf("%w: run %s", tenant.ErrForbidden, rid)
			}
			return nil, false, fmt.Errorf("%w: run %s", tenant.ErrNotFound, rid)
		}
		if !s.accounts.CanViewPromptChain(ctx, p, r) {
			return nil, false, fmt.Errorf("%w: run %s", tenant.ErrNotFound, rid)
		}
		isMine := strings.EqualFold(strings.TrimSpace(r.OwnerEmail), ownerLow)
		hostname := ""
		ws := ""
		convID := ""
		if isMine {
			hostname = strings.TrimSpace(r.Hostname)
			ws = contract.CleanLocalWorkspacePath(r.Workspace)
			convID = strings.TrimSpace(r.ConversationID)
			if convID == "" {
				convID = tenant.ExtractLaunchConversationID("", r.SessionID)
			}
		}
		if len(items) == 0 {
			singleSessionOwned = isMine
		}
		canon := tenant.CanonicalLaunchHarness(r.Harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(r.Harness)
		}
		items = append(items, tenant.SessionLaunchContextItem{
			Kind:           "run",
			ID:             r.ID,
			SessionID:      strings.TrimSpace(r.SessionID),
			ConversationID: convID,
			ShareID:        strings.TrimSpace(r.ShareID),
			Title:          firstNonEmptyLaunch(r.Name, contract.PromptTitle(r.Prompt), r.SessionTitle, r.ID),
			Harness:        hID,
			Hostname:       hostname,
			Workspace:      ws,
		})
	}
	seenSteps := map[string]bool{}
	for _, raw := range stepRefs {
		rid, stepNum, ok := contract.ParseLaunchStepRef(raw)
		if !ok {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			return nil, false, fmt.Errorf("invalid context_steps reference %q (expected run_id:step)", strings.TrimSpace(raw))
		}
		key := fmt.Sprintf("%s:%d", rid, stepNum)
		if seenSteps[key] {
			continue
		}
		seenSteps[key] = true
		if len(items) >= tenant.MaxLaunchContextItems {
			return nil, false, fmt.Errorf("at most %d context items may be selected", tenant.MaxLaunchContextItems)
		}
		r, err := s.accounts.GetRun(ctx, p, rid)
		if err != nil {
			if errors.Is(err, tenant.ErrForbidden) {
				return nil, false, fmt.Errorf("%w: run %s", tenant.ErrForbidden, rid)
			}
			return nil, false, fmt.Errorf("%w: run %s", tenant.ErrNotFound, rid)
		}
		if !s.accounts.CanViewPromptChain(ctx, p, r) {
			return nil, false, fmt.Errorf("%w: run %s", tenant.ErrNotFound, rid)
		}
		isMine := strings.EqualFold(strings.TrimSpace(r.OwnerEmail), ownerLow)
		hostname := ""
		ws := ""
		if isMine {
			hostname = strings.TrimSpace(r.Hostname)
			ws = contract.CleanLocalWorkspacePath(r.Workspace)
		}
		canon := tenant.CanonicalLaunchHarness(r.Harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(r.Harness)
		}
		items = append(items, tenant.SessionLaunchContextItem{
			Kind:      "run",
			ID:        r.ID,
			SessionID: strings.TrimSpace(r.SessionID),
			ShareID:   strings.TrimSpace(r.ShareID),
			Title:     firstNonEmptyLaunch(r.Name, contract.PromptTitle(r.Prompt), r.SessionTitle, r.ID),
			Harness:   hID,
			Hostname:  hostname,
			Workspace: ws,
			Step:      stepNum,
		})
	}
	if len(items) != 1 || items[0].Kind != "session" {
		singleSessionOwned = false
	}
	return items, singleSessionOwned, nil
}

func (s *Server) postCancelLaunch(w http.ResponseWriter, r *http.Request) {
	p, ownerEmail, ok := s.launchMutatePrincipal(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !tenant.IsSafeLaunchID(id) {
		writeErr(w, http.StatusBadRequest, "invalid launch id")
		return
	}
	job, canceled, err := s.accounts.CancelSessionLaunch(r.Context(), p, ownerEmail, id)
	if errors.Is(err, tenant.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "launch not found")
		return
	}
	if errors.Is(err, tenant.ErrForbidden) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if !canceled {
		writeErr(w, http.StatusConflict, fmt.Sprintf("launch is already %s and cannot be canceled", job.Status))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "launch": job})
}

func (s *Server) postClaimSessionLaunches(w http.ResponseWriter, r *http.Request) {
	caller, ownerEmail, ok := s.launchDaemonPrincipal(w, r)
	if !ok {
		return
	}
	if s.accounts.OrgLaunchesDisabled(r.Context(), caller.OrgID) {
		writeErr(w, http.StatusForbidden, tenant.ErrLaunchesDisabled.Error())
		return
	}
	var req claimLaunchesBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if tenant.NormalizeLaunchHostname(req.Hostname) == "" {
		writeErr(w, http.StatusBadRequest, "hostname is required")
		return
	}
	machineID := strings.TrimSpace(req.MachineID)
	if machineID != "" && !tenant.IsSafeLaunchID(machineID) {
		writeErr(w, http.StatusBadRequest, "invalid machine_id")
		return
	}
	hasSidecar, hasCLI := classifyCloudClaimModes(req.Modes)
	if hasCLI {
		if err := s.accounts.TouchUserHostDaemon(r.Context(), caller, ownerEmail, req.Hostname, req.CLIVersion, machineID); err != nil {
			s.fail(w, err)
			return
		}
	}
	if hasSidecar {
		becameOnline, err := s.accounts.TouchUserHostSidecar(r.Context(), caller, ownerEmail, req.Hostname, req.CLIVersion, machineID)
		if err != nil {
			s.fail(w, err)
			return
		}
		if becameOnline {
			s.notifyLiveTarget(caller.OrgID, "launch_updated", "", "")
		}
	}
	claimed, err := s.accounts.ClaimSessionLaunchesWithModes(r.Context(), caller, ownerEmail, req.Hostname, req.Limit, machineID, req.Modes)
	if errors.Is(err, tenant.ErrLaunchesDisabled) {
		writeErr(w, http.StatusForbidden, tenant.ErrLaunchesDisabled.Error())
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "launches": claimed})
}

func (s *Server) postSessionLaunchStatus(w http.ResponseWriter, r *http.Request) {
	caller, ownerEmail, ok := s.launchDaemonPrincipal(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !tenant.IsSafeLaunchID(id) {
		writeErr(w, http.StatusBadRequest, "invalid launch id")
		return
	}
	var req tenant.UpdateSessionLaunchStatusInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	job, err := s.accounts.UpdateSessionLaunchStatus(r.Context(), caller, ownerEmail, id, req)
	if errors.Is(err, tenant.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "launch not found")
		return
	}
	if errors.Is(err, tenant.ErrForbidden) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.notifyLiveTarget(caller.OrgID, "launch_updated", job.RunID, job.ID)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "launch": job})
}

var cloudLaunchPageTmpl = template.Must(template.New("cloud_launch").Parse(insertSmartlook(
	strings.NewReplacer("__FAVICON__", faviconLinks, "__APP_HEAD__", appHeadLinks).Replace(viewer.LaunchPageTemplate),
)))
