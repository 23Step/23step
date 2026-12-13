package localserver

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/launcher"
	"github.com/23Step/23step/cli/pkg/viewer"
)

func (s *Server) currentLocalHostname() string {
	if h := contract.CleanHostname(s.localHostname); h != "" {
		return h
	}
	if h := contract.CleanHostname(os.Getenv("STEP23_HOSTNAME")); h != "" {
		return h
	}
	if raw, err := os.Hostname(); err == nil {
		return contract.CleanHostname(raw)
	}
	return ""
}

type localLaunchQueryOpts struct {
	ReqSessions  []string
	ReqRuns      []string
	Query        string
	Filter       string
	SessionsPage int
	RunsPage     int
	Limit        int
}

func parseLocalPosInt(raw string, defVal, minVal, maxVal int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < minVal {
		return defVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func paginateLocalItems(items []contract.SessionLaunchContextItem, page, limit int) ([]contract.SessionLaunchContextItem, int, bool) {
	total := len(items)
	if limit < 1 {
		limit = 25
	}
	if page < 1 {
		page = 1
	}
	start := (page - 1) * limit
	if start >= total {
		return []contract.SessionLaunchContextItem{}, total, false
	}
	end := start + limit
	if end > total {
		end = total
	}
	return items[start:end], total, end < total
}

func promoteLocalLaunchItems(items []contract.SessionLaunchContextItem, wantIDs []string) []contract.SessionLaunchContextItem {
	if len(wantIDs) == 0 || len(items) == 0 {
		return items
	}
	byID := make(map[string]contract.SessionLaunchContextItem, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}
	out := make([]contract.SessionLaunchContextItem, 0, len(items))
	seen := map[string]bool{}
	for _, id := range wantIDs {
		if it, ok := byID[id]; ok && !seen[id] {
			seen[id] = true
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		return items
	}
	for _, it := range items {
		if !seen[it.ID] {
			out = append(out, it)
		}
	}
	return out
}

func filterLocalLaunchItems(items []contract.SessionLaunchContextItem, q, facet string, hosts []contract.UserHostSummary, isRun bool) []contract.SessionLaunchContextItem {
	q = strings.ToLower(strings.TrimSpace(q))
	facet = strings.ToLower(strings.TrimSpace(facet))
	if q == "" && (facet == "" || facet == "all") {
		return items
	}
	out := make([]contract.SessionLaunchContextItem, 0, len(items))
	for _, it := range items {
		if q != "" {
			matched := false
			for _, v := range []string{it.ID, it.SessionID, it.Title, it.Harness, it.Hostname, it.Workspace} {
				if strings.Contains(strings.ToLower(v), q) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		switch facet {
		case "resumable":
			if isRun {
				continue
			}
			src := contract.CanonicalLaunchHarness(it.Harness)
			cid := contract.ExtractHarnessConversationID(it.ConversationID, it.ID)
			hk := contract.NormalizeHostname(it.Hostname)
			if !src.CLILaunchable || !src.ResumeSupported || cid == "" || !contract.IsSafeLaunchID(cid) || hk == "" {
				continue
			}
			okHost := false
			for _, h := range hosts {
				if h.HostKey != hk {
					continue
				}
				for _, har := range h.Harnesses {
					if har.Harness == src.ID && har.CLILaunchable && har.ResumeSupported {
						okHost = true
						break
					}
				}
			}
			if !okHost {
				continue
			}
		case "errors":
			if it.ErrorCount <= 0 {
				continue
			}
		case "shared":
			continue
		}
		out = append(out, it)
	}
	return out
}

func classifyClaimModes(modes []string) (hasSidecar bool, hasCLI bool) {
	if len(modes) == 0 {
		return false, true
	}
	for _, raw := range modes {
		m := strings.ToLower(strings.TrimSpace(raw))
		if m == "" {
			continue
		}
		if m == contract.LaunchModeSidecar {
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

func (s *Server) localSidecarDiskStatus() (*bool, *bool) {
	home := strings.TrimSpace(s.launchHomeDir)
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return nil, nil
		}
	}
	installed := false
	enabled := false
	mPath := filepath.Join(home, ".gemini", "config", "sidecars", "23step-followup", "sidecar.json")
	if raw, err := os.ReadFile(mPath); err == nil {
		var m struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(raw, &m) == nil && strings.TrimSpace(m.Command) != "" {
			installed = true
		}
	}
	cPath := filepath.Join(home, ".gemini", "config", "config.json")
	if raw, err := os.ReadFile(cPath); err == nil {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			if scs, ok := doc["sidecars"].(map[string]any); ok {
				if entry, ok := scs["23step-followup"].(map[string]any); ok {
					if en, ok := entry["enabled"].(bool); ok {
						enabled = en
					}
				}
			}
		}
	}
	return &installed, &enabled
}

func (s *Server) localCLIFallbackState(ctx context.Context, hostKey string) (bool, string) {
	if _, err := launcher.ResolveBinary("agy", s.launchHomeDir, s.launchLookPath); err == nil {
		return true, "Continues via agy + MCP"
	}
	for _, h := range s.store.ObservedHostHarnesses(ctx, hostKey) {
		info := contract.CanonicalLaunchHarness(h)
		if info.CLILaunchable && info.Binary != "" {
			if _, err := launcher.ResolveBinary(info.Binary, s.launchHomeDir, s.launchLookPath); err == nil {
				return true, "Continues via CLI + MCP"
			}
		}
		execInfo := contract.ExecutionLaunchHarness(h)
		if execInfo.CLILaunchable && execInfo.Binary != "" && execInfo.Binary != info.Binary {
			if _, err := launcher.ResolveBinary(execInfo.Binary, s.launchHomeDir, s.launchLookPath); err == nil {
				if execInfo.Binary == "agy" {
					return true, "Continues via agy + MCP"
				}
				return true, "Continues via CLI + MCP"
			}
		}
	}
	return false, ""
}

func (s *Server) localFollowUpOptionsForHost(hostname string, onlineSidecars map[string]bool, localHostKey string, localInst, localEn, localCLIAvail *bool, localCLIBadge string) contract.FollowUpOptions {
	hk := contract.NormalizeHostname(hostname)
	opt := contract.FollowUpOptions{
		SidecarStatusKnown: true,
		SidecarOnline:      hk != "" && onlineSidecars[hk],
		SidecarSetupCmd:    "23step sidecar install --local",
	}
	if localHostKey != "" && hk == localHostKey {
		opt.SidecarInstalled = localInst
		opt.SidecarEnabled = localEn
		opt.CLIFallbackAvailable = localCLIAvail
		opt.CLIFallbackBadge = localCLIBadge
	}
	return opt
}

func (s *Server) buildLocalLaunchData(ctx context.Context, opts localLaunchQueryOpts) (map[string]any, error) {
	localHost := s.currentLocalHostname()
	localHostKey := contract.NormalizeHostname(localHost)
	hosts, err := s.store.ListHostHarnesses(ctx, localHostKey, s.cfg.Version)
	if err != nil {
		return nil, err
	}
	if localHostKey != "" {
		localInst, localEn := s.localSidecarDiskStatus()
		for i := range hosts {
			if hosts[i].HostKey != localHostKey {
				continue
			}
			hosts[i].SidecarInstalled = localInst
			hosts[i].SidecarEnabled = localEn
			for j := range hosts[i].Harnesses {
				har := &hosts[i].Harnesses[j]
				if !har.CLILaunchable || har.Binary == "" {
					continue
				}
				_, berr := launcher.ResolveBinary(har.Binary, s.launchHomeDir, s.launchLookPath)
				avail := berr == nil
				har.CLIAvailable = &avail
			}
		}
	}
	runs, err := s.store.ListRuns(ctx, ListFilter{Limit: 2000})
	if err != nil {
		return nil, err
	}
	rootByRunID := s.store.ResolveRootSessionIDs(ctx, runs)
	sessions, runItems := buildContextItemsFromLocalRunsWithRoots(runs, rootByRunID)
	sessions, runItems = s.hydrateLocalLaunchContext(ctx, sessions, runItems, opts.ReqSessions, opts.ReqRuns)
	wantSess, wantRuns := normalizeLaunchQueryRefs(opts.ReqSessions, opts.ReqRuns)
	limit := opts.Limit
	if limit < 1 || limit > 120 {
		limit = 25
	}
	sPage := opts.SessionsPage
	if sPage < 1 {
		sPage = 1
	}
	rPage := opts.RunsPage
	if rPage < 1 {
		rPage = 1
	}
	filtSess := filterLocalLaunchItems(sessions, opts.Query, opts.Filter, hosts, false)
	filtRuns := filterLocalLaunchItems(runItems, opts.Query, opts.Filter, hosts, true)
	if strings.TrimSpace(opts.Query) == "" && (strings.TrimSpace(opts.Filter) == "" || opts.Filter == "all") {
		filtSess = promoteLocalLaunchItems(filtSess, wantSess)
		filtRuns = promoteLocalLaunchItems(filtRuns, wantRuns)
	}
	pagedSess, sTotal, sHasMore := paginateLocalItems(filtSess, sPage, limit)
	pagedRuns, rTotal, rHasMore := paginateLocalItems(filtRuns, rPage, limit)

	launches, err := s.store.ListSessionLaunches(ctx, 40)
	if err != nil {
		return nil, err
	}
	s.enrichLocalLaunchLinks(ctx, launches, runs, rootByRunID)
	return map[string]any{
		"ok":                true,
		"local_mode":        true,
		"local_host":        localHost,
		"allowed_binaries":  contract.AllowedLaunchBinaries(),
		"hosts":             hosts,
		"sessions":          pagedSess,
		"sessions_page":     sPage,
		"sessions_limit":    limit,
		"sessions_total":    sTotal,
		"sessions_has_more": sHasMore,
		"runs":              pagedRuns,
		"runs_page":         rPage,
		"runs_limit":        limit,
		"runs_total":        rTotal,
		"runs_has_more":     rHasMore,
		"launches":          launches,
	}, nil
}

func normalizeLaunchQueryRefs(rawSessions, rawRuns []string) (sessions []string, runs []string) {
	seenS := map[string]bool{}
	seenR := map[string]bool{}
	total := 0
	for _, raw := range rawSessions {
		if total >= contract.MaxLaunchContextItems {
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
		if total >= contract.MaxLaunchContextItems {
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

func (s *Server) hydrateLocalLaunchContext(ctx context.Context, sessions, runItems []contract.SessionLaunchContextItem, reqSessions, reqRuns []string) ([]contract.SessionLaunchContextItem, []contract.SessionLaunchContextItem) {
	wantSess, wantRuns := normalizeLaunchQueryRefs(reqSessions, reqRuns)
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
	var extraSess []contract.SessionLaunchContextItem
	for _, sid := range wantSess {
		if haveSess[sid] {
			continue
		}
		items, err := s.resolveLocalContextItems(ctx, []string{sid}, nil, nil)
		if err != nil || len(items) == 0 {
			continue
		}
		haveSess[items[0].ID] = true
		extraSess = append(extraSess, items[0])
	}
	var extraRuns []contract.SessionLaunchContextItem
	for _, rid := range wantRuns {
		if haveRun[rid] {
			continue
		}
		items, err := s.resolveLocalContextItems(ctx, nil, []string{rid}, nil)
		if err != nil || len(items) == 0 {
			continue
		}
		haveRun[items[0].ID] = true
		extraRuns = append(extraRuns, items[0])
	}
	if len(extraSess) > 0 {
		sessions = append(extraSess, sessions...)
	}
	if len(extraRuns) > 0 {
		runItems = append(extraRuns, runItems...)
	}
	return sessions, runItems
}

func buildContextItemsFromLocalRuns(runs []RunRecord) (sessions []contract.SessionLaunchContextItem, runItems []contract.SessionLaunchContextItem) {
	return buildContextItemsFromLocalRunsWithRoots(runs, nil)
}

func buildContextItemsFromLocalRunsWithRoots(runs []RunRecord, rootByRunID map[string]string) (sessions []contract.SessionLaunchContextItem, runItems []contract.SessionLaunchContextItem) {
	sessions = []contract.SessionLaunchContextItem{}
	runItems = []contract.SessionLaunchContextItem{}
	if rootByRunID == nil {
		rootByRunID = resolveRootSessionIDsCore(runs, nil, nil)
	}
	sessIdx := map[string]int{}
	sessHasFg := map[string]bool{}

	for _, r := range runs {
		title := firstNonEmpty(strings.TrimSpace(r.SessionTitle), strings.TrimSpace(r.RunName), contract.PromptTitle(r.Prompt), r.ID)
		canon := contract.CanonicalLaunchHarness(r.Harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(r.Harness)
		}
		updatedAt := r.CreatedAt
		if r.UpdatedUnix > 0 {
			updatedAt = time.Unix(toUnixSeconds(r.UpdatedUnix), 0).UTC().Format(time.RFC3339)
		}
		runItems = append(runItems, contract.SessionLaunchContextItem{
			Kind:           "run",
			ID:             r.ID,
			SessionID:      strings.TrimSpace(r.SessionID),
			ConversationID: strings.TrimSpace(r.ConversationID),
			ShareID:        r.ID,
			Title:          firstNonEmpty(strings.TrimSpace(r.RunName), contract.PromptTitle(r.Prompt), title),
			Harness:        hID,
			Hostname:       strings.TrimSpace(r.Hostname),
			Workspace:      contract.CleanLocalWorkspacePath(r.Workspace),
			UpdatedAt:      updatedAt,
		})
		sid := strings.TrimSpace(rootByRunID[r.ID])
		if sid == "" {
			sid = strings.TrimSpace(r.SessionID)
		}
		if sid == "" || strings.HasPrefix(sid, "run:") {
			continue
		}
		if idx, exists := sessIdx[sid]; exists {
			sessions[idx].RunCount++
			preferFg := !r.IsBackground && !sessHasFg[sid]
			if preferFg {
				sessHasFg[sid] = true
			}
			if (preferFg || sessions[idx].ConversationID == "") && strings.TrimSpace(r.ConversationID) != "" {
				sessions[idx].ConversationID = contract.ExtractHarnessConversationID(r.ConversationID, sid)
			}
			if (preferFg || sessions[idx].Harness == "") && hID != "" {
				sessions[idx].Harness = hID
			}
			if (preferFg || sessions[idx].Hostname == "") && strings.TrimSpace(r.Hostname) != "" {
				sessions[idx].Hostname = strings.TrimSpace(r.Hostname)
			}
			if (preferFg || sessions[idx].Workspace == "") && strings.TrimSpace(r.Workspace) != "" {
				sessions[idx].Workspace = contract.CleanLocalWorkspacePath(r.Workspace)
			}
			if strings.TrimSpace(r.SessionTitle) != "" && (preferFg || sessions[idx].Title == sid) {
				sessions[idx].Title = strings.TrimSpace(r.SessionTitle)
			} else if preferFg && title != "" && sessions[idx].Title == sid {
				sessions[idx].Title = title
			}
			continue
		}
		sessIdx[sid] = len(sessions)
		if !r.IsBackground {
			sessHasFg[sid] = true
		}
		sessions = append(sessions, contract.SessionLaunchContextItem{
			Kind:           "session",
			ID:             sid,
			SessionID:      sid,
			ConversationID: contract.ExtractHarnessConversationID(r.ConversationID, sid),
			Title:          title,
			Harness:        hID,
			Hostname:       strings.TrimSpace(r.Hostname),
			Workspace:      contract.CleanLocalWorkspacePath(r.Workspace),
			UpdatedAt:      updatedAt,
			RunCount:       1,
		})
	}
	return sessions, runItems
}

func (s *Server) enrichLocalLaunchLinks(ctx context.Context, launches []contract.SessionLaunchJob, runs []RunRecord, rootByRunID map[string]string) {
	if len(launches) == 0 {
		return
	}
	candidates := make([]contract.LaunchRunCandidate, 0, len(runs))
	seenRun := make(map[string]bool, len(runs))
	liveSessions := make(map[string]bool)
	addCandidate := func(r RunRecord, canonSID string) {
		if r.ID == "" || seenRun[r.ID] {
			return
		}
		seenRun[r.ID] = true
		sid := contract.CleanLaunchSessionID(firstNonEmpty(canonSID, r.SessionID))
		if sid != "" {
			liveSessions[sid] = true
		}
		if rawSID := contract.CleanLaunchSessionID(r.SessionID); rawSID != "" {
			liveSessions[rawSID] = true
		}
		candidates = append(candidates, contract.LaunchRunCandidate{
			ID:             r.ID,
			SessionID:      sid,
			ShareID:        r.ID,
			ConversationID: strings.TrimSpace(r.ConversationID),
			Hostname:       strings.TrimSpace(r.Hostname),
			Harness:        strings.TrimSpace(r.Harness),
			Workspace:      strings.TrimSpace(r.Workspace),
			Prompt:         r.Prompt,
			CreatedUnix:    r.CreatedUnix,
			LastUnix:       r.UpdatedUnix,
			IsBackground:   r.IsBackground,
		})
	}
	for _, r := range runs {
		addCandidate(r, rootByRunID[r.ID])
	}

	// Verify explicit persisted RunIDs / SessionIDs outside the top-2000 window (and drop deleted ones).
	checkedSess := make(map[string]bool)
	for i := range launches {
		j := &launches[i]
		if rid := contract.CleanLaunchLinkID(j.RunID); rid != "" && !seenRun[rid] {
			if r, err := s.store.GetRun(ctx, rid); err == nil {
				addCandidate(r, "")
			} else {
				j.RunID = ""
			}
		}
		sid := contract.CleanLaunchSessionID(firstNonEmpty(j.SessionID, j.ResumeSessionID))
		if sid != "" && !liveSessions[sid] && !checkedSess[sid] {
			checkedSess[sid] = true
			if sRuns, err := s.store.ListRunsBySession(ctx, sid); err == nil && len(sRuns) > 0 {
				liveSessions[sid] = true
				for _, r := range sRuns {
					addCandidate(r, sid)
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
			launches[i].ShareID = firstNonEmpty(refs[i].ShareID, refs[i].RunID)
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

func (s *Server) checkLocalLaunchCSRF(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(s.cfg.Token) != "" {
		// Caller already presented a valid Authorization: Bearer token via checkAuth.
		return true
	}
	got := strings.TrimSpace(r.Header.Get("X-Step23-CSRF"))
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(s.launchCSRF)) != 1 {
		writeJSONErr(w, http.StatusForbidden, "missing or invalid local launch CSRF token")
		return false
	}
	return true
}

func (s *Server) handleLaunchData(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	if strings.TrimSpace(s.cfg.Token) == "" && isLoopbackRemoteAddr(r.RemoteAddr) && !isLoopbackHostHeader(r.Host) {
		writeJSONErr(w, http.StatusForbidden, "non-loopback Host header rejected")
		return
	}
	q := r.URL.Query()
	reqRuns := append([]string(nil), q["run"]...)
	reqRuns = append(reqRuns, q["share"]...)
	data, err := s.buildLocalLaunchData(r.Context(), localLaunchQueryOpts{
		ReqSessions:  q["session"],
		ReqRuns:      reqRuns,
		Query:        q.Get("q"),
		Filter:       q.Get("filter"),
		SessionsPage: parseLocalPosInt(q.Get("sessions_page"), 1, 1, 1000),
		RunsPage:     parseLocalPosInt(q.Get("runs_page"), 1, 1, 1000),
		Limit:        parseLocalPosInt(q.Get("limit"), 25, 1, 120),
	})
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handlePostLaunch(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeJSONErr(w, http.StatusForbidden, "session launch is only available from loopback")
		return
	}
	if !isSameOriginLocalRequest(r) {
		writeJSONErr(w, http.StatusForbidden, "cross-origin session launch request rejected")
		return
	}
	if !s.checkLocalLaunchCSRF(w, r) {
		return
	}
	var req contract.CreateSessionLaunchRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	preset := ""
	if strings.TrimSpace(req.Preset) != "" {
		normPreset, ok := contract.NormalizeCommitAction(req.Preset)
		if !ok {
			writeJSONErr(w, http.StatusBadRequest, "invalid preset")
			return
		}
		preset = normPreset
	}
	if prompt == "" && preset != "" {
		prompt = contract.CommitActionPrompt(preset, req.Branch)
	}
	if prompt == "" {
		writeJSONErr(w, http.StatusBadRequest, "prompt is required")
		return
	}
	if utf8.RuneCountInString(prompt) > contract.MaxLaunchPromptRunes {
		writeJSONErr(w, http.StatusBadRequest, fmt.Sprintf("prompt exceeds %d characters", contract.MaxLaunchPromptRunes))
		return
	}
	permMode, ok := contract.NormalizePermissionMode(req.PermissionMode)
	if !ok {
		writeJSONErr(w, http.StatusBadRequest, "invalid permission_mode")
		return
	}
	if !contract.IsValidLaunchModel(req.Model) {
		writeJSONErr(w, http.StatusBadRequest, "invalid model identifier")
		return
	}
	ctxItems, err := s.resolveLocalContextItems(r.Context(), req.ContextSessions, req.ContextRuns, req.ContextSteps)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSONErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	localHost := s.currentLocalHostname()
	localHostKey := contract.NormalizeHostname(localHost)
	hosts, err := s.store.ListHostHarnesses(r.Context(), localHostKey, s.cfg.Version)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var (
		matchedHost           *contract.UserHostSummary
		matchedHarness        *contract.HostHarnessRecord
		targetInfo            contract.LaunchHarnessInfo
		targetHostKey         string
		sidecarPlan           contract.SessionLaunchPlan
		useSidecar            bool
		sidecarOfflineHost    string
		sidecarOfflineInst    *bool
		sidecarOfflineEn      *bool
		sidecarFallbackWanted bool
	)
	if req.PreferSidecar && !req.ForceNewWithMCP && len(ctxItems) == 1 && contract.CanonicalLaunchHarness(ctxItems[0].Harness).ID == "antigravity-app" {
		wantHostKey := contract.NormalizeHostname(firstNonEmpty(strings.TrimSpace(req.Hostname), ctxItems[0].Hostname, localHost))
		for i := range hosts {
			if wantHostKey != "" && hosts[i].HostKey == wantHostKey {
				matchedHost = &hosts[i]
				break
			}
		}
		if matchedHost != nil {
			if sp, ok := contract.ResolveSidecarFollowUpPlan(matchedHost.Hostname, prompt, ctxItems); ok {
				if matchedHost.SidecarOnline {
					sidecarPlan = sp
					useSidecar = true
					targetInfo = contract.CanonicalLaunchHarness("antigravity-app")
					targetHostKey = matchedHost.HostKey
					for i := range matchedHost.Harnesses {
						if matchedHost.Harnesses[i].Harness == "antigravity-app" {
							matchedHarness = &matchedHost.Harnesses[i]
							break
						}
					}
				} else {
					sidecarOfflineHost = matchedHost.Hostname
					if localHostKey != "" && matchedHost.HostKey == localHostKey {
						sidecarOfflineInst, sidecarOfflineEn = s.localSidecarDiskStatus()
					}
					if !req.AutoResolveTarget {
						writeJSONErr(w, http.StatusConflict, contract.FormatSidecarOfflineError(sidecarOfflineHost, sidecarOfflineInst, sidecarOfflineEn, "23step sidecar install --local", false))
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
		if localHostKey != "" {
			for i := range hosts {
				if hosts[i].HostKey != localHostKey {
					continue
				}
				for j := range hosts[i].Harnesses {
					har := &hosts[i].Harnesses[j]
					bin := ""
					if har.CLILaunchable && har.Binary != "" {
						bin = har.Binary
					} else if execInfo := contract.ExecutionLaunchHarness(har.Harness); execInfo.CLILaunchable && execInfo.Binary != "" {
						bin = execInfo.Binary
					}
					if bin == "" {
						continue
					}
					_, berr := launcher.ResolveBinary(bin, s.launchHomeDir, s.launchLookPath)
					avail := berr == nil
					har.CLIAvailable = &avail
				}
			}
		}
		prefHost := strings.TrimSpace(req.Hostname)
		prefHarness := strings.TrimSpace(req.Harness)
		if prefHost == "" && len(ctxItems) > 0 {
			prefHost = ctxItems[0].Hostname
		}
		if prefHost == "" {
			prefHost = localHost
		}
		if prefHarness == "" && len(ctxItems) > 0 {
			prefHarness = ctxItems[0].Harness
		}
		matchedHost, matchedHarness, targetInfo = contract.ResolveAutoLaunchTarget(hosts, prefHost, prefHarness)
		if matchedHost == nil || matchedHarness == nil || targetInfo.ID == "" {
			if sidecarFallbackWanted {
				writeJSONErr(w, http.StatusConflict, contract.FormatSidecarOfflineError(sidecarOfflineHost, sidecarOfflineInst, sidecarOfflineEn, "23step sidecar install --local", true))
				return
			}
			writeJSONErr(w, http.StatusBadRequest, "no CLI-launchable harness is available for auto-launch; open the Launch tab to choose a harness")
			return
		}
		targetHostKey = matchedHost.HostKey
	} else if !useSidecar {
		targetHostKey = contract.NormalizeHostname(req.Hostname)
		if targetHostKey == "" {
			writeJSONErr(w, http.StatusBadRequest, "hostname is required")
			return
		}
		for i := range hosts {
			if hosts[i].HostKey == targetHostKey {
				matchedHost = &hosts[i]
				break
			}
		}
		if matchedHost == nil {
			writeJSONErr(w, http.StatusForbidden, "you can only launch sessions on hosts you have run from")
			return
		}

		targetInfo = contract.CanonicalLaunchHarness(req.Harness)
		if targetInfo.ID == "" {
			writeJSONErr(w, http.StatusBadRequest, "harness is required")
			return
		}
		if !targetInfo.CLILaunchable {
			msg := targetInfo.Hint
			if msg == "" {
				msg = fmt.Sprintf("harness %q cannot be launched via CLI", targetInfo.Label)
			}
			writeJSONErr(w, http.StatusBadRequest, msg)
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
				if contract.IsCompanionHostHarness(targetInfo.ID, matchedHost.Harnesses[i].Harness) {
					matchedHarness = &matchedHost.Harnesses[i]
					break
				}
			}
		}
		if matchedHarness == nil {
			writeJSONErr(w, http.StatusBadRequest, fmt.Sprintf("%s has not been recorded on host %s yet; select a harness used on this host", targetInfo.Label, matchedHost.Hostname))
			return
		}
	}

	reqMachineID := strings.TrimSpace(req.MachineID)
	if reqMachineID != "" && !contract.IsSafeLaunchID(reqMachineID) {
		writeJSONErr(w, http.StatusBadRequest, "invalid machine_id")
		return
	}
	ws := strings.TrimSpace(req.Workspace)
	if ws != "" {
		cleanWS := contract.CleanLocalWorkspacePath(ws)
		if cleanWS == "" {
			writeJSONErr(w, http.StatusBadRequest, "workspace must be an absolute local directory path")
			return
		}
		if contract.IsSensitiveWorkspacePath(cleanWS, s.launchHomeDir) {
			writeJSONErr(w, http.StatusForbidden, "workspace points to a blocked root, system, or credential directory")
			return
		}
		if len(matchedHost.Workspaces) > 0 && !contract.IsWorkspaceAllowed(cleanWS, matchedHost.Workspaces) {
			writeJSONErr(w, http.StatusForbidden, "workspace must match or sit within a workspace previously recorded on this host")
			return
		}
		ws = cleanWS
	}

	if ws == "" && len(ctxItems) == 1 && ctxItems[0].Workspace != "" && contract.NormalizeHostname(ctxItems[0].Hostname) == targetHostKey {
		ws = ctxItems[0].Workspace
	}
	if ws == "" && matchedHarness != nil && matchedHarness.LastWorkspace != "" {
		ws = matchedHarness.LastWorkspace
	}

	var (
		plan     contract.SessionLaunchPlan
		execInfo contract.LaunchHarnessInfo
		preview  string
	)
	if useSidecar {
		plan = sidecarPlan
		execInfo = contract.CanonicalLaunchHarness("antigravity-app")
		preview = contract.FormatSidecarCommandPreview(plan.ResumeConversationID, plan.EffectivePrompt)
	} else {
		plan = contract.ResolveSessionLaunchPlan(matchedHost.Hostname, targetInfo.ID, prompt, ctxItems, req.ForceNewWithMCP)
		if sidecarFallbackWanted && strings.TrimSpace(sidecarOfflineHost) != "" {
			plan.Reason = fmt.Sprintf("Antigravity App sidecar is offline on %s; %s", sidecarOfflineHost, plan.Reason)
		}
		execInfo = contract.ExecutionLaunchHarness(targetInfo.ID)
		_, _, preview, err = contract.BuildCLILaunchSpec(targetInfo.ID, ws, strings.TrimSpace(req.Model), permMode, plan.ResumeConversationID, plan.EffectivePrompt)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	targetMachineID := reqMachineID
	if targetMachineID == "" {
		targetMachineID = strings.TrimSpace(matchedHost.DaemonMachineID)
	}
	job, err := s.store.CreateSessionLaunch(r.Context(), contract.SessionLaunchJob{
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
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// In local `23step serve` mode, execute CLI launches targeting this machine immediately
	// after atomically claiming the job so `reconcile --watch` cannot double-spawn it.
	// Sidecar jobs (`mode == "sidecar"`) stay pending for `23step sidecar` inside Antigravity App
	// (which receives the immediate `launch_created` SSE wakeup below).
	if job.Mode != contract.LaunchModeSidecar && localHostKey != "" && matchedHost.HostKey == localHostKey {
		if claimed, ok, cerr := s.store.ClaimSessionLaunchByID(r.Context(), job.ID, localHost); cerr == nil && ok {
			jobID := claimed.ID
			allowedWS := launcher.EnvAllowedWorkspaces()
			if len(allowedWS) == 0 && len(matchedHost.Workspaces) > 0 && claimed.Workspace != "" {
				allowedWS = matchedHost.Workspaces
			}
			_, _ = launcher.StartDetached(claimed, launcher.Options{
				AllowFullAuto:       launcher.EnvAllowFullAuto(),
				AllowedWorkspaces:   allowedWS,
				DisablePIIRedaction: !s.cfg.RedactPII,
				HomeDir:             s.launchHomeDir,
				LogDir:              s.launchLogDir,
				LookPath:            s.launchLookPath,
				OnStatus: func(upd contract.UpdateSessionLaunchStatusRequest) {
					statusCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					_, _ = s.store.UpdateSessionLaunchStatus(statusCtx, jobID, upd)
				},
			})
			if fresh, gerr := s.store.GetSessionLaunch(r.Context(), jobID); gerr == nil {
				job = fresh
			}
		}
	}
	if s.hub != nil {
		s.hub.notifyReason("launch_created")
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "launch": job})
}

func (s *Server) resolveLocalContextItems(ctx context.Context, sessionIDs, runIDs, stepRefs []string) ([]contract.SessionLaunchContextItem, error) {
	seenSess := map[string]bool{}
	seenRun := map[string]bool{}
	var items []contract.SessionLaunchContextItem

	for _, raw := range sessionIDs {
		sid := strings.TrimSpace(raw)
		if sid == "" || seenSess[sid] {
			continue
		}
		seenSess[sid] = true
		if len(items) >= contract.MaxLaunchContextItems {
			return nil, fmt.Errorf("at most %d context items may be selected", contract.MaxLaunchContextItems)
		}
		runs, err := s.store.ListRunsBySession(ctx, sid)
		if err != nil {
			return nil, err
		}
		if len(runs) == 0 {
			return nil, fmt.Errorf("%w: session %s", ErrNotFound, sid)
		}
		canonSID := canonicalSessionIDForRuns(sid, runs)
		latest := runs[0]
		latestFg := RunRecord{}
		hasFg := false
		for _, r := range runs {
			if r.UpdatedUnix > latest.UpdatedUnix {
				latest = r
			}
			if !r.IsBackground && (!hasFg || r.UpdatedUnix >= latestFg.UpdatedUnix) {
				latestFg = r
				hasFg = true
			}
		}
		metaRun := latest
		if hasFg {
			metaRun = latestFg
		}
		convID := contract.ExtractHarnessConversationID(metaRun.ConversationID, canonSID)
		harness := metaRun.Harness
		hostname := metaRun.Hostname
		ws := metaRun.Workspace
		title := firstNonEmpty(strings.TrimSpace(metaRun.SessionTitle), strings.TrimSpace(metaRun.RunName), contract.PromptTitle(metaRun.Prompt), canonSID)
		for _, r := range runs {
			if r.IsBackground && hasFg {
				continue
			}
			if convID == "" && r.ConversationID != "" {
				convID = strings.TrimSpace(r.ConversationID)
			}
			if harness == "" && r.Harness != "" {
				harness = r.Harness
			}
			if hostname == "" && r.Hostname != "" {
				hostname = r.Hostname
			}
			if ws == "" && r.Workspace != "" {
				ws = r.Workspace
			}
		}
		for _, r := range runs {
			if convID == "" && r.ConversationID != "" {
				convID = strings.TrimSpace(r.ConversationID)
			}
			if harness == "" && r.Harness != "" {
				harness = r.Harness
			}
			if hostname == "" && r.Hostname != "" {
				hostname = r.Hostname
			}
			if ws == "" && r.Workspace != "" {
				ws = r.Workspace
			}
		}
		canon := contract.CanonicalLaunchHarness(harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(harness)
		}
		updatedAt := latest.CreatedAt
		if latest.UpdatedUnix > 0 {
			updatedAt = time.Unix(toUnixSeconds(latest.UpdatedUnix), 0).UTC().Format(time.RFC3339)
		}
		items = append(items, contract.SessionLaunchContextItem{
			Kind:           "session",
			ID:             sid,
			SessionID:      sid,
			ConversationID: convID,
			Title:          title,
			Harness:        hID,
			Hostname:       strings.TrimSpace(hostname),
			Workspace:      contract.CleanLocalWorkspacePath(ws),
			UpdatedAt:      updatedAt,
			RunCount:       len(runs),
		})
	}

	for _, raw := range runIDs {
		rid := strings.TrimSpace(raw)
		if rid == "" || seenRun[rid] {
			continue
		}
		seenRun[rid] = true
		if len(items) >= contract.MaxLaunchContextItems {
			return nil, fmt.Errorf("at most %d context items may be selected", contract.MaxLaunchContextItems)
		}
		r, err := s.store.GetRun(ctx, rid)
		if err != nil {
			return nil, fmt.Errorf("%w: run %s", ErrNotFound, rid)
		}
		canon := contract.CanonicalLaunchHarness(r.Harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(r.Harness)
		}
		updatedAt := r.CreatedAt
		if r.UpdatedUnix > 0 {
			updatedAt = time.Unix(toUnixSeconds(r.UpdatedUnix), 0).UTC().Format(time.RFC3339)
		}
		items = append(items, contract.SessionLaunchContextItem{
			Kind:           "run",
			ID:             r.ID,
			SessionID:      strings.TrimSpace(r.SessionID),
			ConversationID: strings.TrimSpace(r.ConversationID),
			ShareID:        r.ID,
			Title:          firstNonEmpty(strings.TrimSpace(r.RunName), contract.PromptTitle(r.Prompt), strings.TrimSpace(r.SessionTitle), r.ID),
			Harness:        hID,
			Hostname:       strings.TrimSpace(r.Hostname),
			Workspace:      contract.CleanLocalWorkspacePath(r.Workspace),
			UpdatedAt:      updatedAt,
		})
	}
	seenSteps := map[string]bool{}
	for _, raw := range stepRefs {
		rid, stepNum, ok := contract.ParseLaunchStepRef(raw)
		if !ok {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			return nil, fmt.Errorf("invalid context_steps reference %q (expected run_id:step)", strings.TrimSpace(raw))
		}
		key := fmt.Sprintf("%s:%d", rid, stepNum)
		if seenSteps[key] {
			continue
		}
		seenSteps[key] = true
		if len(items) >= contract.MaxLaunchContextItems {
			return nil, fmt.Errorf("at most %d context items may be selected", contract.MaxLaunchContextItems)
		}
		r, err := s.store.GetRun(ctx, rid)
		if err != nil {
			return nil, fmt.Errorf("%w: run %s", ErrNotFound, rid)
		}
		canon := contract.CanonicalLaunchHarness(r.Harness)
		hID := canon.ID
		if hID == "" {
			hID = strings.TrimSpace(r.Harness)
		}
		updatedAt := r.CreatedAt
		if r.UpdatedUnix > 0 {
			updatedAt = time.Unix(toUnixSeconds(r.UpdatedUnix), 0).UTC().Format(time.RFC3339)
		}
		items = append(items, contract.SessionLaunchContextItem{
			Kind:           "run",
			ID:             r.ID,
			SessionID:      strings.TrimSpace(r.SessionID),
			ConversationID: strings.TrimSpace(r.ConversationID),
			ShareID:        r.ID,
			Title:          firstNonEmpty(strings.TrimSpace(r.RunName), contract.PromptTitle(r.Prompt), strings.TrimSpace(r.SessionTitle), r.ID),
			Harness:        hID,
			Hostname:       strings.TrimSpace(r.Hostname),
			Workspace:      contract.CleanLocalWorkspacePath(r.Workspace),
			UpdatedAt:      updatedAt,
			Step:           stepNum,
		})
	}
	return items, nil
}

func (s *Server) handleCancelLaunch(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeJSONErr(w, http.StatusForbidden, "cancel launch is only available from loopback")
		return
	}
	if !isSameOriginLocalRequest(r) {
		writeJSONErr(w, http.StatusForbidden, "cross-origin cancel launch request rejected")
		return
	}
	if !s.checkLocalLaunchCSRF(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !contract.IsSafeLaunchID(id) {
		writeJSONErr(w, http.StatusBadRequest, "invalid launch id")
		return
	}
	job, canceled, err := s.store.CancelSessionLaunch(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "launch not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !canceled {
		writeJSONErr(w, http.StatusConflict, fmt.Sprintf("launch is already %s and cannot be canceled", job.Status))
		return
	}
	if s.hub != nil {
		s.hub.notifyReason("launch_updated")
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "launch": job})
}

func (s *Server) handleClaimSessionLaunches(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	if strings.TrimSpace(s.cfg.Token) == "" {
		if !isLoopbackRemoteAddr(r.RemoteAddr) {
			writeJSONErr(w, http.StatusForbidden, "session launch claim is only available from loopback without a bearer token")
			return
		}
		if !isSameOriginLocalRequest(r) {
			writeJSONErr(w, http.StatusForbidden, "cross-origin or non-loopback-Host claim request rejected")
			return
		}
	}
	var req contract.ClaimSessionLaunchesRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if contract.NormalizeHostname(req.Hostname) == "" {
		writeJSONErr(w, http.StatusBadRequest, "hostname is required")
		return
	}
	machineID := strings.TrimSpace(req.MachineID)
	if machineID != "" && !contract.IsSafeLaunchID(machineID) {
		writeJSONErr(w, http.StatusBadRequest, "invalid machine_id")
		return
	}
	hasSidecar, hasCLI := classifyClaimModes(req.Modes)
	if hasCLI {
		if err := s.store.TouchHostDaemon(r.Context(), req.Hostname, req.CLIVersion, machineID); err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if hasSidecar {
		becameOnline, err := s.store.TouchHostSidecar(r.Context(), req.Hostname, req.CLIVersion, machineID)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if becameOnline && s.hub != nil {
			s.hub.notifyReason("launch_updated")
		}
	}
	claimed, err := s.store.ClaimSessionLaunchesWithModes(r.Context(), req.Hostname, req.Limit, machineID, req.Modes)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, contract.ClaimSessionLaunchesResponse{OK: true, Launches: claimed})
}

func (s *Server) handleUpdateSessionLaunchStatus(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	if strings.TrimSpace(s.cfg.Token) == "" {
		if !isLoopbackRemoteAddr(r.RemoteAddr) {
			writeJSONErr(w, http.StatusForbidden, "session launch status is only available from loopback without a bearer token")
			return
		}
		if !isSameOriginLocalRequest(r) {
			writeJSONErr(w, http.StatusForbidden, "cross-origin or non-loopback-Host status request rejected")
			return
		}
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !contract.IsSafeLaunchID(id) {
		writeJSONErr(w, http.StatusBadRequest, "invalid launch id")
		return
	}
	var req contract.UpdateSessionLaunchStatusRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	job, err := s.store.UpdateSessionLaunchStatus(r.Context(), id, req)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "launch not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.hub != nil {
		s.hub.notifyReason("launch_updated")
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "launch": job})
}

type localLaunchPageData struct {
	Header    template.HTML
	BaseURL   string
	CSRFToken string
}

var localLaunchPageTmpl = template.Must(template.New("local_launch").Parse(
	strings.NewReplacer("__FAVICON__", "", "__APP_HEAD__", localHeadLinks).Replace(viewer.LaunchPageTemplate),
))

func (s *Server) handleLaunchPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	if strings.TrimSpace(s.cfg.Token) == "" && isLoopbackRemoteAddr(r.RemoteAddr) && !isLoopbackHostHeader(r.Host) {
		http.Error(w, "non-loopback Host header rejected", http.StatusForbidden)
		return
	}
	var buf bytes.Buffer
	if err := localLaunchPageTmpl.Execute(&buf, localLaunchPageData{
		Header:    s.localPageHeader(r.Context(), "launch"),
		BaseURL:   s.baseURL(r),
		CSRFToken: s.launchCSRF,
	}); err != nil {
		http.Error(w, "render launch: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}
