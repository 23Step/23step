package localserver

import (
	"context"
	"sort"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	maxRootSessionWalkDepth = 16
	maxSessionExpandDepth   = 8
	maxSessionExpandRuns    = 500
)

func effectiveLocalSessionID(r RunRecord) string {
	if s := strings.TrimSpace(r.SessionID); s != "" {
		return s
	}
	return "run:" + r.ID
}

// stripSyntheticChildSessionSuffix strips hook-generated child session suffixes
// (e.g. "-wakeup-...", "-bg-task-...", and "-bg-..." for command/schedule/wakeup/workflow
// background runs) so orphaned or out-of-window background tasks fold back into their
// parent session ID.
func stripSyntheticChildSessionSuffix(sid, bgKind string) (string, bool) {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return "", false
	}
	cut := -1
	for _, marker := range []string{"-wakeup-", "-bg-task-"} {
		if idx := strings.Index(sid, marker); idx > 0 && (cut < 0 || idx < cut) {
			cut = idx
		}
	}
	if cut > 0 {
		return sid[:cut], true
	}
	switch strings.ToLower(strings.TrimSpace(bgKind)) {
	case "command", "schedule", "wakeup", "workflow":
		if idx := strings.Index(sid, "-bg-"); idx > 0 {
			return sid[:idx], true
		}
	}
	return sid, false
}

func escapeSQLiteLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// resolveRootSessionIDsCore maps each run ID in runs to its canonical root session ID.
// Foreground runs keep their own session ID; background runs (wakeups, subagents,
// background commands, schedules) fold into their parent foreground session via:
//  1. Walking previous_run_id (in-batch first, then optional ancestorLookup) up to 16 hops.
//  2. Matching a foreground run sharing the same conversation_id (in-batch or convForegroundLookup).
//  3. Stripping synthetic child session suffixes ("-wakeup-*", "-bg-task-*", "-bg-*").
//  4. Falling back to the root-most ancestor's or run's own session ID.
func resolveRootSessionIDsCore(
	runs []RunRecord,
	ancestorLookup func(id string) (RunRecord, bool),
	convForegroundLookup func(convID string) (string, bool),
) map[string]string {
	if len(runs) == 0 {
		return nil
	}
	byID := make(map[string]RunRecord, len(runs))
	fgSIDByConv := make(map[string]string)
	convChecked := make(map[string]bool)

	// Process oldest-to-newest when seeding fgSIDByConv so the earliest foreground
	// session ID wins deterministically if multiple foreground runs exist.
	for _, r := range runs {
		if r.ID != "" {
			byID[r.ID] = r
		}
	}
	for _, r := range runs {
		if r.IsBackground {
			continue
		}
		cid := strings.TrimSpace(r.ConversationID)
		sid := strings.TrimSpace(r.SessionID)
		if cid == "" || sid == "" {
			continue
		}
		if _, exists := fgSIDByConv[cid]; !exists {
			fgSIDByConv[cid] = sid
			convChecked[cid] = true
		}
	}

	lookupConvFg := func(convID string) string {
		cid := strings.TrimSpace(convID)
		if cid == "" {
			return ""
		}
		if sid, ok := fgSIDByConv[cid]; ok {
			return sid
		}
		if convChecked[cid] {
			return ""
		}
		convChecked[cid] = true
		if convForegroundLookup != nil {
			if sid, ok := convForegroundLookup(cid); ok && strings.TrimSpace(sid) != "" {
				sid = strings.TrimSpace(sid)
				fgSIDByConv[cid] = sid
				return sid
			}
		}
		return ""
	}

	missingAncestor := make(map[string]bool)
	out := make(map[string]string, len(runs))
	for _, r := range runs {
		if !r.IsBackground {
			out[r.ID] = effectiveLocalSessionID(r)
			continue
		}

		// 1. Walk previous_run_id up to maxRootSessionWalkDepth hops.
		cur := r
		seen := map[string]bool{cur.ID: true}
		resolved := ""
		for depth := 0; depth < maxRootSessionWalkDepth; depth++ {
			pid := strings.TrimSpace(cur.PreviousRunID)
			if pid == "" || seen[pid] {
				break
			}
			seen[pid] = true
			par, ok := byID[pid]
			if !ok && !missingAncestor[pid] && ancestorLookup != nil {
				par, ok = ancestorLookup(pid)
				if ok && par.ID != "" {
					byID[par.ID] = par
					if !par.IsBackground && strings.TrimSpace(par.ConversationID) != "" && strings.TrimSpace(par.SessionID) != "" {
						cid := strings.TrimSpace(par.ConversationID)
						if _, exists := fgSIDByConv[cid]; !exists {
							fgSIDByConv[cid] = strings.TrimSpace(par.SessionID)
							convChecked[cid] = true
						}
					}
				} else {
					missingAncestor[pid] = true
					ok = false
				}
			}
			if !ok {
				break
			}
			cur = par
			if !cur.IsBackground && strings.TrimSpace(cur.SessionID) != "" {
				resolved = strings.TrimSpace(cur.SessionID)
				break
			}
		}

		// 2. Fall back to foreground session sharing conversation_id (handles dangling/empty previous_run_id).
		if resolved == "" {
			if sid := lookupConvFg(cur.ConversationID); sid != "" {
				resolved = sid
			} else if sid := lookupConvFg(r.ConversationID); sid != "" {
				resolved = sid
			}
		}

		// 3. Fall back to stripping synthetic child session suffixes ("-wakeup-*", "-bg-task-*", "-bg-*").
		if resolved == "" {
			if base, stripped := stripSyntheticChildSessionSuffix(cur.SessionID, cur.BackgroundKind); stripped && base != "" {
				resolved = base
			} else if base, stripped := stripSyntheticChildSessionSuffix(r.SessionID, r.BackgroundKind); stripped && base != "" {
				resolved = base
			}
		}

		// 4. Final fallback: root-most ancestor's session ID or the run's own effective session ID.
		if resolved == "" {
			if s := strings.TrimSpace(cur.SessionID); s != "" {
				resolved = s
			} else {
				resolved = effectiveLocalSessionID(r)
			}
		}
		out[r.ID] = resolved
	}
	return out
}

// ResolveRootSessionIDs maps each run ID in runs to its canonical root session ID,
// using SQLite lookups for any ancestor runs or foreground conversations outside runs.
func (s *Store) ResolveRootSessionIDs(ctx context.Context, runs []RunRecord) map[string]string {
	if len(runs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return resolveRootSessionIDsCore(
		runs,
		func(id string) (RunRecord, bool) {
			r, err := s.getRunLocked(ctx, id)
			if err != nil {
				return RunRecord{}, false
			}
			return r, true
		},
		func(convID string) (string, bool) {
			var sid string
			err := s.db.QueryRowContext(
				ctx,
				`SELECT session_id FROM runs WHERE conversation_id = ? AND is_background = 0 AND session_id != '' ORDER BY created_unix ASC, id ASC LIMIT 1`,
				convID,
			).Scan(&sid)
			if err != nil || strings.TrimSpace(sid) == "" {
				return "", false
			}
			return strings.TrimSpace(sid), true
		},
	)
}

func (s *Store) queryRunsLocked(ctx context.Context, query string, args ...any) ([]RunRecord, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunRecord
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) querySyntheticChildRunsLocked(ctx context.Context, baseSID string) ([]RunRecord, error) {
	baseSID = strings.TrimSpace(baseSID)
	if baseSID == "" {
		return nil, nil
	}
	esc := escapeSQLiteLike(baseSID)
	cands, err := s.queryRunsLocked(
		ctx,
		`SELECT `+runSelectCols+` FROM runs WHERE is_background = 1 AND (session_id LIKE ? ESCAPE '\' OR session_id LIKE ? ESCAPE '\') ORDER BY created_unix ASC, id ASC LIMIT 500`,
		esc+`-wakeup-%`,
		esc+`-bg-%`,
	)
	if err != nil {
		return nil, err
	}
	out := make([]RunRecord, 0, len(cands))
	for _, r := range cands {
		if base, ok := stripSyntheticChildSessionSuffix(r.SessionID, r.BackgroundKind); ok && base == baseSID {
			out = append(out, r)
		}
	}
	return out, nil
}

// sessionRunsLocked loads all runs belonging to sessionID ordered chronologically,
// expanding linked background tasks/wakeups/subagents via previous_run_id, shared
// foreground conversation_id, and synthetic child session suffixes.
//
// When expandUpward is true (used by read/view/graph paths), opening a child wakeup
// or subagent session ID walks up to include its parent foreground session as well.
// When expandUpward is false (used by DeleteSession), expansion only goes downward so
// explicitly deleting a child session ID never deletes its parent foreground session.
func (s *Store) sessionRunsLocked(ctx context.Context, sessionID string, expandUpward bool) ([]RunRecord, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, nil
	}

	byID := make(map[string]RunRecord)
	seenSessions := make(map[string]bool)
	expandedSessions := make(map[string]bool)
	expandedSynthBase := make(map[string]bool)
	expandedFgConvs := make(map[string]bool)
	pendingFgConvs := make([]string, 0)
	pendingSynthBases := make([]string, 0)

	addRun := func(r RunRecord) bool {
		if r.ID == "" {
			return false
		}
		if _, exists := byID[r.ID]; exists {
			return false
		}
		if len(byID) >= maxSessionExpandRuns {
			return false
		}
		byID[r.ID] = r
		if sid := strings.TrimSpace(r.SessionID); sid != "" {
			seenSessions[sid] = true
			if !r.IsBackground && !expandedSynthBase[sid] {
				pendingSynthBases = append(pendingSynthBases, sid)
			}
		}
		if !r.IsBackground {
			if cid := strings.TrimSpace(r.ConversationID); cid != "" && !expandedFgConvs[cid] {
				pendingFgConvs = append(pendingFgConvs, cid)
			}
		}
		return true
	}

	loadExactSession := func(sid string) ([]RunRecord, error) {
		sid = strings.TrimSpace(sid)
		if sid == "" || expandedSessions[sid] {
			return nil, nil
		}
		expandedSessions[sid] = true
		seenSessions[sid] = true
		rows, err := s.queryRunsLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE session_id = ? ORDER BY created_unix ASC, id ASC LIMIT 500`, sid)
		if err != nil {
			return nil, err
		}
		var added []RunRecord
		for _, r := range rows {
			if addRun(r) {
				added = append(added, r)
			}
		}
		return added, nil
	}

	loadSyntheticBase := func(baseSID string) ([]RunRecord, error) {
		baseSID = strings.TrimSpace(baseSID)
		if baseSID == "" || expandedSynthBase[baseSID] {
			return nil, nil
		}
		expandedSynthBase[baseSID] = true
		rows, err := s.querySyntheticChildRunsLocked(ctx, baseSID)
		if err != nil {
			return nil, err
		}
		var added []RunRecord
		for _, r := range rows {
			if addRun(r) {
				added = append(added, r)
			}
		}
		return added, nil
	}

	// 1. Seed initial runs matching sessionID directly, by synthetic suffix, or by conversation_id.
	if strings.HasPrefix(sessionID, "run:") {
		rid := strings.TrimSpace(strings.TrimPrefix(sessionID, "run:"))
		if !contract.ValidRunID(rid) {
			return nil, nil
		}
		r, err := s.getRunLocked(ctx, rid)
		if err != nil {
			return nil, err
		}
		addRun(r)
	} else {
		if _, err := loadExactSession(sessionID); err != nil {
			return nil, err
		}
		if _, err := loadSyntheticBase(sessionID); err != nil {
			return nil, err
		}
		if len(byID) == 0 {
			convRows, err := s.queryRunsLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE conversation_id = ? ORDER BY created_unix ASC, id ASC LIMIT 200`, sessionID)
			if err != nil {
				return nil, err
			}
			for _, r := range convRows {
				addRun(r)
			}
		}
	}

	if len(byID) == 0 {
		return nil, nil
	}

	// 2. Optionally walk upward if all matched runs are background (e.g. opening a wakeup/subagent link).
	if expandUpward {
		hasFg := false
		for _, r := range byID {
			if !r.IsBackground {
				hasFg = true
				break
			}
		}
		if !hasFg {
			seeds := make([]RunRecord, 0, len(byID))
			for _, r := range byID {
				seeds = append(seeds, r)
			}
			for _, seed := range seeds {
				cur := seed
				seenUp := map[string]bool{cur.ID: true}
				for depth := 0; depth < maxRootSessionWalkDepth && len(byID) < maxSessionExpandRuns; depth++ {
					pid := strings.TrimSpace(cur.PreviousRunID)
					if pid == "" || seenUp[pid] {
						break
					}
					seenUp[pid] = true
					par, err := s.getRunLocked(ctx, pid)
					if err != nil {
						break
					}
					addRun(par)
					cur = par
					if !cur.IsBackground {
						break
					}
				}
				if cid := strings.TrimSpace(cur.ConversationID); cid != "" {
					if fgRows, err := s.queryRunsLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE conversation_id = ? AND is_background = 0 ORDER BY created_unix ASC, id ASC LIMIT 200`, cid); err == nil {
						for _, fr := range fgRows {
							addRun(fr)
						}
					}
				}
				if base, stripped := stripSyntheticChildSessionSuffix(cur.SessionID, cur.BackgroundKind); stripped && base != "" {
					_, _ = loadExactSession(base)
					_, _ = loadSyntheticBase(base)
				}
			}
			// Load all sibling runs for any newly discovered foreground sessions.
			var fgSessions []string
			for _, r := range byID {
				if !r.IsBackground {
					if sid := strings.TrimSpace(r.SessionID); sid != "" && !expandedSessions[sid] {
						fgSessions = append(fgSessions, sid)
					}
				}
			}
			for _, sid := range fgSessions {
				_, _ = loadExactSession(sid)
			}
		}
	}

	// 3. Include background runs sharing a discovered foreground conversation_id or synthetic base session_id.
	drainForegroundLinked := func() []string {
		var addedIDs []string
		for len(pendingFgConvs) > 0 || len(pendingSynthBases) > 0 {
			for len(pendingFgConvs) > 0 {
				cid := pendingFgConvs[0]
				pendingFgConvs = pendingFgConvs[1:]
				if expandedFgConvs[cid] {
					continue
				}
				expandedFgConvs[cid] = true
				if bgRows, err := s.queryRunsLocked(ctx, `SELECT `+runSelectCols+` FROM runs WHERE conversation_id = ? AND is_background = 1 ORDER BY created_unix ASC, id ASC LIMIT 500`, cid); err == nil {
					for _, br := range bgRows {
						if addRun(br) {
							addedIDs = append(addedIDs, br.ID)
						}
					}
				}
			}
			for len(pendingSynthBases) > 0 {
				baseSID := pendingSynthBases[0]
				pendingSynthBases = pendingSynthBases[1:]
				if added, err := loadSyntheticBase(baseSID); err == nil {
					for _, ar := range added {
						addedIDs = append(addedIDs, ar.ID)
					}
				}
			}
		}
		return addedIDs
	}
	_ = drainForegroundLinked()

	// 4. Expand downward along previous_run_id to include all linked subagents, wakeups, and bg tasks.
	frontier := make([]string, 0, len(byID))
	for id := range byID {
		frontier = append(frontier, id)
	}
	for depth := 0; depth < maxSessionExpandDepth && len(frontier) > 0 && len(byID) < maxSessionExpandRuns; depth++ {
		var nextFrontier []string
		for start := 0; start < len(frontier) && len(byID) < maxSessionExpandRuns; start += 200 {
			end := start + 200
			if end > len(frontier) {
				end = len(frontier)
			}
			chunk := frontier[start:end]
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
			args := make([]any, len(chunk))
			for i, id := range chunk {
				args[i] = id
			}
			children, err := s.queryRunsLocked(
				ctx,
				`SELECT `+runSelectCols+` FROM runs WHERE previous_run_id IN (`+placeholders+`) ORDER BY created_unix ASC, id ASC LIMIT 500`,
				args...,
			)
			if err != nil || len(children) == 0 {
				continue
			}
			for _, ch := range children {
				if _, exists := byID[ch.ID]; exists {
					continue
				}
				chSID := strings.TrimSpace(ch.SessionID)
				if !ch.IsBackground && chSID != "" && !seenSessions[chSID] {
					// Do not cross into a distinct foreground session.
					continue
				}
				if addRun(ch) {
					nextFrontier = append(nextFrontier, ch.ID)
				}
				// Include subsequent turns belonging to the same background subagent/task session.
				if ch.IsBackground && chSID != "" && !expandedSessions[chSID] {
					if subRuns, serr := loadExactSession(chSID); serr == nil {
						for _, sr := range subRuns {
							nextFrontier = append(nextFrontier, sr.ID)
						}
					}
				}
			}
		}
		if extra := drainForegroundLinked(); len(extra) > 0 {
			nextFrontier = append(nextFrontier, extra...)
		}
		frontier = nextFrontier
	}

	out := make([]RunRecord, 0, len(byID))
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

// canonicalSessionIDForRuns selects the canonical root session ID for a loaded
// session run slice (preferring a foreground run's session_id over a child/wakeup ID).
func canonicalSessionIDForRuns(requestedSID string, runs []RunRecord) string {
	req := strings.TrimSpace(requestedSID)
	for _, r := range runs {
		if !r.IsBackground {
			if sid := strings.TrimSpace(r.SessionID); sid != "" {
				return sid
			}
		}
	}
	if req != "" {
		for _, r := range runs {
			if base, stripped := stripSyntheticChildSessionSuffix(r.SessionID, r.BackgroundKind); stripped && base == req {
				return req
			}
		}
	}
	if len(runs) > 0 {
		if base, stripped := stripSyntheticChildSessionSuffix(runs[0].SessionID, runs[0].BackgroundKind); stripped && base != "" {
			return base
		}
	}
	if req != "" {
		return req
	}
	if len(runs) > 0 {
		return effectiveLocalSessionID(runs[0])
	}
	return ""
}
