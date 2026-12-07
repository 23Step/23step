package tenant

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
)

// SessionGroup summarizes one agent conversation session (foreground runs plus
// any linked background tasks/subagents).
type SessionGroup struct {
	SessionID            string
	ConversationID       string
	Title                string
	OwnerEmail           string
	Hostname             string
	Harness              string
	Model                string
	GitRepo              string
	GitBranch            string
	Workspace            string
	Visibility           string
	Discoverability      string
	MixedVisibility      bool
	MixedDiscoverability bool
	AgentNames           []string
	RunCount        int
	ForegroundCount int
	BackgroundCount int
	StepCount       int
	ScreenshotCount int
	ErrorCount      int
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	TotalTokens     int64
	Running         bool
	Killed          bool
	CreatedAt       string
	CreatedUnix     int64
	UpdatedAt       string
	UpdatedUnix     int64
	LatestShareID   string
	LatestRunID     string
	Runs            []RunMeta
}

// EffectiveSessionID returns the canonical session identifier for a run.
func EffectiveSessionID(r RunMeta) string {
	if s := strings.TrimSpace(r.SessionID); s != "" {
		return s
	}
	return "run:" + r.ID
}

// GroupRunsIntoSessions groups a slice of visible runs into ordered SessionGroups
// (newest activity first), attaching background tasks/subagents to their parent
// foreground session when their previous_run_id resolves inside the batch.
func GroupRunsIntoSessions(runs []RunMeta) []SessionGroup {
	if len(runs) == 0 {
		return nil
	}
	byRunID := make(map[string]RunMeta, len(runs))
	for _, r := range runs {
		byRunID[r.ID] = r
	}

	resolveRootSession := func(r RunMeta) string {
		if r.IsBackground && r.PreviousRunID != "" {
			cur := r
			seen := map[string]bool{cur.ID: true}
			for depth := 0; depth < 16 && cur.PreviousRunID != ""; depth++ {
				if seen[cur.PreviousRunID] {
					break
				}
				seen[cur.PreviousRunID] = true
				par, ok := byRunID[cur.PreviousRunID]
				if !ok {
					break
				}
				cur = par
				if !cur.IsBackground && strings.TrimSpace(cur.SessionID) != "" {
					return strings.TrimSpace(cur.SessionID)
				}
			}
			if strings.TrimSpace(cur.SessionID) != "" {
				return strings.TrimSpace(cur.SessionID)
			}
		}
		return EffectiveSessionID(r)
	}

	groups := make(map[string]*SessionGroup)
	var order []string
	agentSeen := make(map[string]map[string]bool)
	visSeen := make(map[string]map[string]bool)
	discSeen := make(map[string]map[string]bool)

	// Process oldest-to-newest first so title/conversation_id/first-prompt order is chronological,
	// then sort SessionGroups newest-updated-first at the end.
	chron := make([]RunMeta, len(runs))
	copy(chron, runs)
	sort.SliceStable(chron, func(i, j int) bool {
		if chron[i].CreatedUnix != chron[j].CreatedUnix {
			return chron[i].CreatedUnix < chron[j].CreatedUnix
		}
		return chron[i].ID < chron[j].ID
	})

	for _, r := range chron {
		sid := resolveRootSession(r)
		rVis := r.Visibility
		if rVis == "" {
			rVis = contract.VisPrivate
		}
		rDisc := r.Discoverability
		if rDisc == "" {
			rDisc = contract.DiscHidden
		}
		g := groups[sid]
		if g == nil {
			g = &SessionGroup{
				SessionID:       sid,
				OwnerEmail:      r.OwnerEmail,
				Visibility:      rVis,
				Discoverability: rDisc,
				CreatedAt:       r.CreatedAt,
				CreatedUnix:     r.CreatedUnix,
			}
			groups[sid] = g
			order = append(order, sid)
			agentSeen[sid] = map[string]bool{}
			visSeen[sid] = map[string]bool{}
			discSeen[sid] = map[string]bool{}
		}
		visSeen[sid][rVis] = true
		discSeen[sid][rDisc] = true
		g.Runs = append(g.Runs, r)
		g.RunCount++
		if r.IsBackground {
			g.BackgroundCount++
		} else {
			g.ForegroundCount++
		}
		entries := r.FrameCount + r.CommandCount + r.EventCount
		g.StepCount += entries
		g.ScreenshotCount += r.ScreenshotCount
		g.ErrorCount += r.ErrorCount
		g.InputTokens += r.InputTokens
		g.OutputTokens += r.OutputTokens
		g.CacheReadTokens += r.CacheReadTokens
		g.TotalTokens += contract.ResolveTotalTokens(r.InputTokens, r.CacheReadTokens, r.OutputTokens, r.TotalTokens)
		if !r.Finalized {
			g.Running = true
		}
		if r.Killed && !r.IsBackground {
			g.Killed = true
		} else if r.Killed && g.ForegroundCount == 0 {
			g.Killed = true
		}
		if !r.IsBackground {
			if r.SessionTitle != "" {
				g.Title = r.SessionTitle
			}
			if r.ConversationID != "" && g.ConversationID == "" {
				g.ConversationID = r.ConversationID
			}
		} else {
			if g.Title == "" && r.SessionTitle != "" {
				g.Title = r.SessionTitle
			}
			if g.ConversationID == "" && r.ConversationID != "" {
				g.ConversationID = r.ConversationID
			}
		}
		if r.Hostname != "" && g.Hostname == "" {
			g.Hostname = r.Hostname
		}
		if r.Harness != "" && (g.Harness == "" || !r.IsBackground) {
			g.Harness = r.Harness
		}
		if r.Model != "" && (g.Model == "" || !r.IsBackground) {
			g.Model = r.Model
		}
		if r.GitRepo != "" && g.GitRepo == "" {
			g.GitRepo = r.GitRepo
		}
		if r.GitBranch != "" && g.GitBranch == "" {
			g.GitBranch = r.GitBranch
		}
		if r.Workspace != "" && g.Workspace == "" {
			g.Workspace = r.Workspace
		}
		for _, ag := range []string{strings.TrimSpace(r.AgentRole), strings.TrimSpace(r.AgentName)} {
			if ag == "" {
				continue
			}
			low := strings.ToLower(ag)
			if !agentSeen[sid][low] {
				agentSeen[sid][low] = true
				g.AgentNames = append(g.AgentNames, ag)
			}
			break
		}
		if r.CreatedUnix >= g.UpdatedUnix {
			g.UpdatedUnix = r.CreatedUnix
			g.UpdatedAt = r.CreatedAt
			if !r.IsBackground || g.LatestRunID == "" {
				g.LatestRunID = r.ID
				if r.ShareID != "" {
					g.LatestShareID = r.ShareID
				}
			}
		}
		if !r.IsBackground {
			g.LatestRunID = r.ID
			if r.ShareID != "" {
				g.LatestShareID = r.ShareID
			}
			g.Visibility = rVis
			g.Discoverability = rDisc
		}
	}

	out := make([]SessionGroup, 0, len(order))
	for _, sid := range order {
		g := groups[sid]
		g.MixedVisibility = len(visSeen[sid]) > 1
		g.MixedDiscoverability = len(discSeen[sid]) > 1
		if g.Title == "" {
			for _, r := range g.Runs {
				if !r.IsBackground {
					t := strings.TrimSpace(r.Name)
					if t == "" {
						t = contract.PromptTitle(r.Prompt)
					}
					if t != "" {
						g.Title = t
						break
					}
				}
			}
		}
		if g.Title == "" && len(g.Runs) > 0 {
			r0 := g.Runs[0]
			g.Title = strings.TrimSpace(r0.Name)
			if g.Title == "" {
				g.Title = contract.PromptTitle(r0.Prompt)
			}
		}
		if g.Title == "" {
			g.Title = g.SessionID
		}
		out = append(out, *g)
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Running != out[j].Running {
			return out[i].Running
		}
		if out[i].UpdatedUnix != out[j].UpdatedUnix {
			return out[i].UpdatedUnix > out[j].UpdatedUnix
		}
		return out[i].SessionID > out[j].SessionID
	})
	return out
}

// SessionRuns loads all visible runs belonging to sessionID (either directly by
// session_id, by "run:<id>" fallback, or as linked background tasks of runs in
// that session). Direct session lookup enforces run visibility (CanViewPromptChain)
// rather than feed discoverability, so unlisted (hidden) sessions shared with
// squad/team/org/public can be opened by link.
func (d *DB) SessionRuns(ctx context.Context, p Principal, sessionID string) ([]RunMeta, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, ErrNotFound
	}
	if strings.HasPrefix(sessionID, "run:") {
		rid := strings.TrimPrefix(sessionID, "run:")
		run, err := d.GetRun(ctx, p, rid)
		if err != nil {
			return nil, err
		}
		if !d.CanViewPromptChain(ctx, p, run) {
			return nil, ErrNotFound
		}
		chain, err := d.PromptChain(ctx, run)
		if err != nil {
			return []RunMeta{run}, nil
		}
		var vis []RunMeta
		for _, cr := range chain {
			if d.CanViewPromptChain(ctx, p, cr) {
				vis = append(vis, cr)
			}
		}
		return vis, nil
	}
	var direct []RunMeta
	bySess, serr := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.session_id = ? ORDER BY runs.created_unix, runs.id LIMIT 200`, p.OrgID, sessionID)
	if serr != nil {
		return nil, serr
	}
	for _, r := range bySess {
		if d.CanViewPromptChain(ctx, p, r) {
			direct = append(direct, r)
		}
	}
	if len(direct) == 0 {
		// Also allow lookup by raw conversation_id.
		byConv, cerr := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.conversation_id = ? ORDER BY runs.created_unix, runs.id LIMIT 64`, p.OrgID, sessionID)
		if cerr == nil {
			for _, r := range byConv {
				if d.CanViewPromptChain(ctx, p, r) {
					direct = append(direct, r)
				}
			}
		}
	}
	if len(direct) == 0 {
		return nil, ErrNotFound
	}
	// Expand via PromptChain from the first foreground run so linked subagents/background tasks are included.
	anchor := direct[0]
	for _, r := range direct {
		if !r.IsBackground {
			anchor = r
			break
		}
	}
	chain, err := d.PromptChain(ctx, anchor)
	if err != nil || len(chain) == 0 {
		sort.SliceStable(direct, func(i, j int) bool {
			if direct[i].CreatedUnix != direct[j].CreatedUnix {
				return direct[i].CreatedUnix < direct[j].CreatedUnix
			}
			return direct[i].ID < direct[j].ID
		})
		return direct, nil
	}
	byID := make(map[string]RunMeta, len(chain)+len(direct))
	for _, r := range direct {
		if d.CanViewPromptChain(ctx, p, r) {
			byID[r.ID] = r
		}
	}
	for _, r := range chain {
		if d.CanViewPromptChain(ctx, p, r) {
			byID[r.ID] = r
		}
	}
	out := make([]RunMeta, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedUnix != out[j].CreatedUnix {
			return out[i].CreatedUnix < out[j].CreatedUnix
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// PublicSessionRuns loads publicly shared runs (visibility == 'public') for
// sessionID across organizations so unauthenticated or external viewers can
// open public session links.
func (d *DB) PublicSessionRuns(ctx context.Context, sessionID string) ([]RunMeta, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, ErrNotFound
	}
	var direct []RunMeta
	if strings.HasPrefix(sessionID, "run:") {
		rid := strings.TrimPrefix(sessionID, "run:")
		found, err := d.listRunsFast(ctx, "", `SELECT `+runBaseSelect+` FROM runs WHERE runs.id = ? AND runs.visibility = 'public' LIMIT 1`, rid)
		if err != nil || len(found) == 0 {
			return nil, ErrNotFound
		}
		direct = found
	} else {
		bySess, err := d.listRunsFast(ctx, "", `SELECT `+runBaseSelect+` FROM runs WHERE runs.visibility = 'public' AND runs.session_id = ? ORDER BY runs.created_unix, runs.id LIMIT 200`, sessionID)
		if err != nil {
			return nil, err
		}
		direct = bySess
		if len(direct) == 0 {
			byConv, cerr := d.listRunsFast(ctx, "", `SELECT `+runBaseSelect+` FROM runs WHERE runs.visibility = 'public' AND runs.conversation_id = ? ORDER BY runs.created_unix, runs.id LIMIT 64`, sessionID)
			if cerr == nil {
				direct = byConv
			}
		}
	}
	if len(direct) == 0 {
		return nil, ErrNotFound
	}
	anchor := direct[0]
	for _, r := range direct {
		if !r.IsBackground {
			anchor = r
			break
		}
	}
	byID := make(map[string]RunMeta, len(direct))
	for _, r := range direct {
		if r.Visibility == contract.VisPublic {
			byID[r.ID] = r
		}
	}
	if anchor.OrgID != "" {
		if chain, cerr := d.PromptChain(ctx, anchor); cerr == nil {
			for _, cr := range chain {
				if cr.Visibility == contract.VisPublic {
					byID[cr.ID] = cr
				}
			}
		}
	}
	if len(byID) == 0 {
		return nil, ErrNotFound
	}
	out := make([]RunMeta, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedUnix != out[j].CreatedUnix {
			return out[i].CreatedUnix < out[j].CreatedUnix
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// SessionHasAnyRun reports whether sessionID exists in orgID (regardless of
// caller visibility), allowing callers to distinguish 403 Forbidden from 404.
func (d *DB) SessionHasAnyRun(ctx context.Context, orgID, sessionID string) bool {
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)
	if orgID == "" || sessionID == "" {
		return false
	}
	var found int
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		if strings.HasPrefix(sessionID, "run:") {
			rid := strings.TrimPrefix(sessionID, "run:")
			return qx.QueryRowContext(ctx, d.rebind(`SELECT 1 FROM runs WHERE org_id = ? AND id = ? LIMIT 1`), orgID, rid).Scan(&found)
		}
		qerr := qx.QueryRowContext(ctx, d.rebind(`SELECT 1 FROM runs WHERE org_id = ? AND (session_id = ? OR conversation_id = ?) LIMIT 1`), orgID, sessionID, sessionID).Scan(&found)
		return qerr
	})
	return err == nil && found == 1
}

// DeletableSessionRuns resolves all runs in sessionID (including linked
// subagent and background task runs) that p is authorized to delete. Returns
// ErrNotFound when no runs exist for sessionID in p.OrgID, or ErrForbidden
// when runs exist in p.OrgID but p may not delete any of them.
func (d *DB) DeletableSessionRuns(ctx context.Context, p Principal, sessionID string) ([]RunMeta, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(sessionID) > 128 {
		return nil, ErrNotFound
	}
	if p.UploadRun != "" || strings.TrimSpace(p.OrgID) == "" {
		return nil, ErrForbidden
	}
	var direct []RunMeta
	if strings.HasPrefix(sessionID, "run:") {
		rid := strings.TrimPrefix(sessionID, "run:")
		anchor, err := d.GetRun(ctx, p, rid)
		if err != nil {
			return nil, err
		}
		direct = []RunMeta{anchor}
	} else {
		bySess, err := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.session_id = ? ORDER BY runs.created_unix, runs.id LIMIT 500`, p.OrgID, sessionID)
		if err != nil {
			return nil, err
		}
		direct = bySess
		if len(direct) == 0 {
			byConv, cerr := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.conversation_id = ? ORDER BY runs.created_unix, runs.id LIMIT 200`, p.OrgID, sessionID)
			if cerr == nil {
				direct = byConv
			}
		}
		if len(direct) == 0 {
			return nil, ErrNotFound
		}
	}

	const maxSessionDeleteRuns = 500
	byID := make(map[string]RunMeta, len(direct))
	seenSessions := map[string]bool{}
	frontier := make([]string, 0, len(direct))
	for _, r := range direct {
		if !d.MayDelete(ctx, p, r) {
			continue
		}
		byID[r.ID] = r
		frontier = append(frontier, r.ID)
		if s := strings.TrimSpace(r.SessionID); s != "" {
			seenSessions[s] = true
		}
	}
	if len(byID) == 0 {
		return nil, ErrForbidden
	}

	for depth := 0; depth < 8 && len(frontier) > 0 && len(byID) < maxSessionDeleteRuns; depth++ {
		inClause, inArgs := buildInClause(p.OrgID, frontier)
		q := `SELECT ` + runBaseSelect + ` FROM runs WHERE runs.org_id = ? AND runs.previous_run_id IN (` + inClause + `) ORDER BY runs.created_unix, runs.id LIMIT 200`
		children, err := d.listRunsFast(ctx, p.OrgID, q, inArgs...)
		if err != nil || len(children) == 0 {
			break
		}
		var nextFrontier []string
		var newSubSessions []string
		for _, ch := range children {
			if _, seen := byID[ch.ID]; seen {
				continue
			}
			if !d.MayDelete(ctx, p, ch) {
				continue
			}
			if len(byID) >= maxSessionDeleteRuns {
				break
			}
			byID[ch.ID] = ch
			nextFrontier = append(nextFrontier, ch.ID)
			if s := strings.TrimSpace(ch.SessionID); s != "" && !seenSessions[s] {
				seenSessions[s] = true
				newSubSessions = append(newSubSessions, s)
			}
		}
		for _, subSess := range newSubSessions {
			if len(byID) >= maxSessionDeleteRuns {
				break
			}
			subRuns, serr := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.session_id = ? ORDER BY runs.created_unix, runs.id LIMIT 100`, p.OrgID, subSess)
			if serr != nil {
				continue
			}
			for _, sr := range subRuns {
				if _, seen := byID[sr.ID]; seen {
					continue
				}
				if !d.MayDelete(ctx, p, sr) {
					continue
				}
				if len(byID) >= maxSessionDeleteRuns {
					break
				}
				byID[sr.ID] = sr
				nextFrontier = append(nextFrontier, sr.ID)
			}
		}
		frontier = nextFrontier
	}

	out := make([]RunMeta, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedUnix != out[j].CreatedUnix {
			return out[i].CreatedUnix < out[j].CreatedUnix
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// SetSessionAccessForRun updates visibility and/or discoverability across all
// runs owned by p in the session containing anchorRunID, returning the updated
// runs and canonical session ID.
func (d *DB) SetSessionAccessForRun(ctx context.Context, p Principal, anchorRunID, visibility, discoverability string, setVis, setDisc bool) ([]RunMeta, string, error) {
	if setVis && !contract.ValidVisibility(visibility) {
		return nil, "", ErrScope
	}
	if setDisc && !contract.ValidDiscoverability(discoverability) {
		return nil, "", ErrScope
	}
	if setVis && setDisc && !contract.VisibilityAllowsDiscoverability(visibility, discoverability) {
		return nil, "", ErrScope
	}
	anchor, err := d.GetRun(ctx, p, anchorRunID)
	if err != nil {
		return nil, "", err
	}
	owner := strings.ToLower(strings.TrimSpace(p.Email))
	if owner == "" || !strings.EqualFold(owner, anchor.OwnerEmail) {
		return nil, "", ErrForbidden
	}
	chain, err := d.PromptChain(ctx, anchor)
	if err != nil {
		chain = []RunMeta{anchor}
	}
	rootSessionID := EffectiveSessionID(anchor)
	for _, r := range chain {
		if !r.IsBackground && strings.TrimSpace(r.SessionID) != "" {
			rootSessionID = strings.TrimSpace(r.SessionID)
			break
		}
	}
	byID := make(map[string]RunMeta, len(chain))
	for _, r := range chain {
		if strings.EqualFold(r.OwnerEmail, owner) {
			byID[r.ID] = r
		}
	}
	if !strings.HasPrefix(rootSessionID, "run:") {
		if more, merr := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.session_id = ? AND lower(runs.owner_email) = ? ORDER BY runs.created_unix, runs.id LIMIT 500`, p.OrgID, rootSessionID, owner); merr == nil {
			for _, r := range more {
				byID[r.ID] = r
			}
		}
	}
	updated, err := d.applyAccessToOwnedRuns(ctx, p, byID, visibility, discoverability, setVis, setDisc)
	if err != nil {
		return nil, "", err
	}
	d.SyncLastLookFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncShipLogFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncLoreFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncStrideFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncDebtRadarFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncPolygraphFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncAuditFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncSchemaWatchFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncTestForgeFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncGuideCraftFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncTechRadarFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncSkilledFromSessionRuns(ctx, p.OrgID, rootSessionID)
	d.SyncMemoryFromSessionRuns(ctx, p.OrgID, rootSessionID)
	return updated, rootSessionID, nil
}

// SetSessionAccess updates visibility and/or discoverability across all runs
// owned by p in sessionID.
func (d *DB) SetSessionAccess(ctx context.Context, p Principal, sessionID, visibility, discoverability string, setVis, setDisc bool) ([]RunMeta, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, ErrNotFound
	}
	if strings.HasPrefix(sessionID, "run:") {
		runs, _, err := d.SetSessionAccessForRun(ctx, p, strings.TrimPrefix(sessionID, "run:"), visibility, discoverability, setVis, setDisc)
		return runs, err
	}
	if setVis && !contract.ValidVisibility(visibility) {
		return nil, ErrScope
	}
	if setDisc && !contract.ValidDiscoverability(discoverability) {
		return nil, ErrScope
	}
	if setVis && setDisc && !contract.VisibilityAllowsDiscoverability(visibility, discoverability) {
		return nil, ErrScope
	}
	owner := strings.ToLower(strings.TrimSpace(p.Email))
	if owner == "" {
		return nil, ErrForbidden
	}
	direct, err := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.session_id = ? AND lower(runs.owner_email) = ? ORDER BY runs.created_unix, runs.id LIMIT 500`, p.OrgID, sessionID, owner)
	if err != nil {
		return nil, err
	}
	if len(direct) == 0 {
		byConv, cerr := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.conversation_id = ? AND lower(runs.owner_email) = ? ORDER BY runs.created_unix, runs.id LIMIT 200`, p.OrgID, sessionID, owner)
		if cerr == nil {
			direct = byConv
		}
	}
	if len(direct) == 0 {
		if d.SessionHasAnyRun(ctx, p.OrgID, sessionID) {
			return nil, ErrForbidden
		}
		return nil, ErrNotFound
	}
	byID := make(map[string]RunMeta, len(direct))
	var anchor RunMeta
	hasAnchor := false
	for _, r := range direct {
		byID[r.ID] = r
		if !hasAnchor || (!r.IsBackground && anchor.IsBackground) {
			anchor = r
			hasAnchor = true
		}
	}
	if hasAnchor {
		if chain, cerr := d.PromptChain(ctx, anchor); cerr == nil {
			for _, cr := range chain {
				if strings.EqualFold(cr.OwnerEmail, owner) {
					byID[cr.ID] = cr
				}
			}
		}
	}
	updated, err := d.applyAccessToOwnedRuns(ctx, p, byID, visibility, discoverability, setVis, setDisc)
	if err != nil {
		return nil, err
	}
	d.SyncLastLookFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncShipLogFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncLoreFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncStrideFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncDebtRadarFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncPolygraphFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncAuditFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncSchemaWatchFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncTestForgeFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncGuideCraftFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncTechRadarFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncSkilledFromSessionRuns(ctx, p.OrgID, sessionID)
	d.SyncMemoryFromSessionRuns(ctx, p.OrgID, sessionID)
	return updated, nil
}

func (d *DB) applyAccessToOwnedRuns(ctx context.Context, p Principal, byID map[string]RunMeta, visibility, discoverability string, setVis, setDisc bool) ([]RunMeta, error) {
	if len(byID) == 0 {
		return nil, ErrNotFound
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	type rowUpdate struct {
		id   string
		vis  string
		disc string
	}
	updates := make([]rowUpdate, 0, len(ids))
	anyAllowsDisc := false

	for _, id := range ids {
		var curVis, curDisc string
		qerr := tx.QueryRowContext(ctx, d.rebind(`SELECT visibility, discoverability FROM runs WHERE id = ? AND org_id = ?`), id, p.OrgID).Scan(&curVis, &curDisc)
		if errors.Is(qerr, sql.ErrNoRows) {
			continue
		}
		if qerr != nil {
			return nil, qerr
		}
		if curVis == "" {
			curVis = contract.VisPrivate
		}
		if curDisc == "" {
			curDisc = contract.DiscHidden
		}
		nextVis := curVis
		if setVis {
			nextVis = visibility
		}
		if contract.VisibilityAllowsDiscoverability(nextVis, discoverability) {
			anyAllowsDisc = true
		}
		nextDisc := curDisc
		if setDisc {
			if setVis {
				nextDisc = discoverability
			} else {
				nextDisc = contract.ClampDiscoverability(nextVis, discoverability)
			}
		} else {
			nextDisc = contract.ClampDiscoverability(nextVis, nextDisc)
		}
		if !contract.VisibilityAllowsDiscoverability(nextVis, nextDisc) {
			return nil, ErrScope
		}
		updates = append(updates, rowUpdate{id: id, vis: nextVis, disc: nextDisc})
	}
	if len(updates) == 0 {
		return nil, ErrNotFound
	}
	if setDisc && !setVis && !anyAllowsDisc {
		return nil, ErrScope
	}
	for _, u := range updates {
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE runs SET visibility = ?, discoverability = ?, session_access_set = 1 WHERE id = ? AND org_id = ?`), u.vis, u.disc, u.id, p.OrgID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	out := make([]RunMeta, 0, len(updates))
	for _, u := range updates {
		if r, gerr := d.GetRun(ctx, p, u.id); gerr == nil {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedUnix != out[j].CreatedUnix {
			return out[i].CreatedUnix < out[j].CreatedUnix
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// ResolveOwnedSessionRuns resolves all runs in sessionID (and any explicit runIDs)
// owned by p inside p.OrgID. Returns ErrNotFound when no matching runs exist in
// p.OrgID, or ErrForbidden when matching runs exist but belong to another owner.
func (d *DB) ResolveOwnedSessionRuns(ctx context.Context, p Principal, sessionID string, runIDs []string) ([]RunMeta, error) {
	sessionID = strings.TrimSpace(sessionID)
	if strings.TrimSpace(p.OrgID) == "" || p.UploadRun != "" {
		return nil, ErrForbidden
	}
	if sessionID == "" && len(runIDs) == 0 {
		return nil, ErrNotFound
	}
	if len(sessionID) > 128 {
		return nil, ErrNotFound
	}
	owner := strings.ToLower(strings.TrimSpace(p.Email))
	if !p.Session && owner == "" {
		if org, err := d.Org(ctx, p.OrgID); err == nil {
			owner = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
		}
	}
	isOwned := func(r RunMeta) bool {
		if owner != "" && strings.EqualFold(strings.TrimSpace(r.OwnerEmail), owner) {
			return true
		}
		return !p.Session && strings.TrimSpace(r.OwnerEmail) == ""
	}

	byID := make(map[string]RunMeta)
	sawAny := false
	addIfOwned := func(r RunMeta) {
		sawAny = true
		if isOwned(r) {
			byID[r.ID] = r
		}
	}

	if strings.HasPrefix(sessionID, "run:") {
		rid := strings.TrimSpace(strings.TrimPrefix(sessionID, "run:"))
		if contract.ValidRunID(rid) {
			if found, err := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.id = ? LIMIT 1`, p.OrgID, rid); err == nil {
				for _, r := range found {
					addIfOwned(r)
				}
			}
		}
	} else if sessionID != "" {
		bySess, err := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.session_id = ? ORDER BY runs.created_unix, runs.id LIMIT 500`, p.OrgID, sessionID)
		if err != nil {
			return nil, err
		}
		for _, r := range bySess {
			addIfOwned(r)
		}
		if len(bySess) == 0 {
			if byConv, cerr := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.conversation_id = ? ORDER BY runs.created_unix, runs.id LIMIT 200`, p.OrgID, sessionID); cerr == nil {
				for _, r := range byConv {
					addIfOwned(r)
				}
			}
		}
	}

	var extraIDs []string
	seenExtra := make(map[string]bool)
	for _, rawID := range runIDs {
		rid := strings.TrimSpace(rawID)
		if !contract.ValidRunID(rid) || seenExtra[rid] {
			continue
		}
		if _, exists := byID[rid]; exists {
			continue
		}
		seenExtra[rid] = true
		extraIDs = append(extraIDs, rid)
	}
	if len(extraIDs) > 0 {
		inClause, inArgs := buildInClause(p.OrgID, extraIDs)
		if extra, err := d.listRunsFast(ctx, p.OrgID, `SELECT `+runBaseSelect+` FROM runs WHERE runs.org_id = ? AND runs.id IN (`+inClause+`) ORDER BY runs.created_unix, runs.id`, inArgs...); err == nil {
			for _, r := range extra {
				addIfOwned(r)
			}
		}
	}

	if len(byID) == 0 {
		if sawAny || (sessionID != "" && d.SessionHasAnyRun(ctx, p.OrgID, sessionID)) {
			return nil, ErrForbidden
		}
		return nil, ErrNotFound
	}
	out := make([]RunMeta, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedUnix != out[j].CreatedUnix {
			return out[i].CreatedUnix < out[j].CreatedUnix
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// SetSessionBackground moves owned runs in sessionID to the background (background=true)
// or restores manually backgrounded runs back to foreground/Live (background=false).
func (d *DB) SetSessionBackground(ctx context.Context, p Principal, sessionID string, runIDs []string, background bool) ([]RunMeta, error) {
	runs, err := d.ResolveOwnedSessionRuns(ctx, p, sessionID, runIDs)
	if err != nil {
		return nil, err
	}
	type rowUpdate struct {
		id     string
		isBg   bool
		bgKind string
	}
	var updates []rowUpdate
	for _, r := range runs {
		if background {
			nextKind := strings.TrimSpace(r.BackgroundKind)
			if nextKind == "" {
				nextKind = "background"
			}
			if r.IsBackground && r.BackgroundKind == nextKind {
				continue
			}
			updates = append(updates, rowUpdate{id: r.ID, isBg: true, bgKind: nextKind})
			continue
		}
		kindLow := strings.ToLower(strings.TrimSpace(r.BackgroundKind))
		if kindLow != "" && kindLow != "background" {
			continue
		}
		if kindLow == "" && !contract.HasHumanPrompt(r.Prompt) {
			continue
		}
		if !r.IsBackground && r.BackgroundKind == "" {
			continue
		}
		updates = append(updates, rowUpdate{id: r.ID, isBg: false, bgKind: ""})
	}
	if len(updates) == 0 {
		return nil, nil
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, u := range updates {
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE runs SET is_background = ?, background_kind = ? WHERE id = ? AND org_id = ?`), boolInt(u.isBg), u.bgKind, u.id, p.OrgID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := make([]RunMeta, 0, len(updates))
	for _, u := range updates {
		if r, gerr := d.GetRun(ctx, p, u.id); gerr == nil {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedUnix != out[j].CreatedUnix {
			return out[i].CreatedUnix < out[j].CreatedUnix
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
