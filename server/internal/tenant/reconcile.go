package tenant

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// OpenRunsForOwner returns unfinalized runs owned by owner in p.OrgID, optionally
// scoped to runs with an empty or matching hostname.
func (d *DB) OpenRunsForOwner(ctx context.Context, p Principal, owner, hostname string, limit int) ([]RunMeta, error) {
	owner = strings.ToLower(strings.TrimSpace(owner))
	hostname = contract.CleanHostname(hostname)
	if p.OrgID == "" || owner == "" {
		return nil, nil
	}
	if limit < 1 || limit > 200 {
		limit = 100
	}
	q := `SELECT ` + runBaseSelect + ` FROM runs WHERE runs.org_id = ? AND lower(runs.owner_email) = ? AND runs.finalized = 0`
	args := []any{p.OrgID, owner}
	if hostname != "" {
		q += ` AND (runs.hostname = '' OR lower(runs.hostname) = ?)`
		args = append(args, strings.ToLower(hostname))
	}
	q += ` ORDER BY runs.created_unix DESC, runs.id DESC LIMIT ?`
	args = append(args, limit)
	runs, err := d.listRunsFast(ctx, p.OrgID, q, args...)
	if err != nil || hostname == "" {
		return runs, err
	}
	filtered := runs[:0]
	for _, r := range runs {
		if r.Hostname == "" || strings.EqualFold(r.Hostname, hostname) {
			filtered = append(filtered, r)
		}
	}
	return filtered, nil
}

// RunsForSessionOrConv returns all runs (open and finalized) for owner in orgID
// matching sessionID (or legacy runs with empty session_id and matching convID), ordered oldest-first.
// Scoping by session_id when non-empty prevents distinct child `-bg-task-*` / `-wakeup-*`
// sessions sharing the same conversation_id from being conflated with foreground turns.
func (d *DB) RunsForSessionOrConv(ctx context.Context, orgID, owner, sessionID, convID string) ([]RunMeta, error) {
	orgID = strings.TrimSpace(orgID)
	owner = strings.ToLower(strings.TrimSpace(owner))
	sessionID = strings.TrimSpace(sessionID)
	convID = contract.CleanMetaText(convID, 128)
	if orgID == "" || owner == "" || (sessionID == "" && convID == "") {
		return nil, nil
	}
	var cond string
	args := []any{orgID, owner}
	if sessionID != "" && convID != "" {
		cond = `runs.session_id = ? OR (runs.session_id = '' AND runs.conversation_id = ?)`
		args = append(args, sessionID, convID)
	} else if sessionID != "" {
		cond = `runs.session_id = ?`
		args = append(args, sessionID)
	} else {
		cond = `runs.conversation_id = ?`
		args = append(args, convID)
	}
	q := `SELECT ` + runBaseSelect + ` FROM runs WHERE runs.org_id = ? AND lower(runs.owner_email) = ? AND (` + cond + `) ORDER BY runs.created_unix ASC, runs.id ASC LIMIT 200`
	return d.listRunsFast(ctx, orgID, q, args...)
}

// LatestForegroundParentRun resolves a foreground parent run in parentSessionID or parentConvID
// so background subagents and cloud agents can link via previous_run_id.
func (d *DB) LatestForegroundParentRun(ctx context.Context, orgID, owner, parentSessionID, parentConvID string, beforeUnixNano int64) (RunMeta, error) {
	runs, err := d.RunsForSessionOrConv(ctx, orgID, owner, parentSessionID, parentConvID)
	if err != nil {
		return RunMeta{}, err
	}
	var bestBefore *RunMeta
	var latestAny *RunMeta
	var bestBgBefore *RunMeta
	var latestBgAny *RunMeta
	cutoff := beforeUnixNano
	if cutoff > 0 {
		cutoff += int64(5 * time.Second)
	}
	for i := range runs {
		r := runs[i]
		rCopy := r
		if r.IsBackground {
			latestBgAny = &rCopy
			if cutoff <= 0 || r.CreatedUnix <= cutoff {
				bestBgBefore = &rCopy
			}
			continue
		}
		latestAny = &rCopy
		if cutoff <= 0 || r.CreatedUnix <= cutoff {
			bestBefore = &rCopy
		}
	}
	if bestBefore != nil {
		return *bestBefore, nil
	}
	if latestAny != nil {
		return *latestAny, nil
	}
	if bestBgBefore != nil {
		return *bestBgBefore, nil
	}
	if latestBgAny != nil {
		return *latestBgAny, nil
	}
	return RunMeta{}, ErrNotFound
}

// UpdateSessionRunsMeta applies non-empty session/agent/git metadata to all runs in
// (p.OrgID, owner) matching sessionID or convID, returning the IDs of runs whose
// stored row actually changed (so steady-state reconciliation performs zero writes).
func (d *DB) UpdateSessionRunsMeta(ctx context.Context, p Principal, owner, sessionID, convID string, in RunSessionMetaUpdate, hostname string) ([]string, error) {
	owner = strings.ToLower(strings.TrimSpace(owner))
	sessionID = strings.TrimSpace(sessionID)
	convID = contract.CleanMetaText(convID, 128)
	if p.OrgID == "" || owner == "" || (sessionID == "" && convID == "") {
		return nil, nil
	}
	redactPII := d.OrgRedactPII(ctx, p.OrgID)
	metaConv := contract.CleanMetaText(in.ConversationID, 128)
	if metaConv == "" {
		metaConv = convID
	}
	sessTitle := contract.CleanSessionTitlePII(in.SessionTitle, redactPII)
	agentName := contract.CleanMetaText(in.AgentName, 80)
	agentRole := contract.CleanMetaText(in.AgentRole, 120)
	gitRepo := contract.CleanMetaText(in.GitRepo, 200)
	gitBranch := contract.CleanMetaText(in.GitBranch, 120)
	workspace := contract.CleanMetaText(in.Workspace, 300)
	host := contract.CleanHostname(hostname)

	if metaConv == "" && sessTitle == "" && agentName == "" && agentRole == "" && !in.Killed && gitRepo == "" && gitBranch == "" && workspace == "" && host == "" {
		return nil, nil
	}

	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var cond string
	args := []any{p.OrgID, owner}
	if sessionID != "" && convID != "" {
		cond = `session_id = ? OR (session_id = '' AND conversation_id = ?)`
		args = append(args, sessionID, convID)
	} else if sessionID != "" {
		cond = `session_id = ?`
		args = append(args, sessionID)
	} else {
		cond = `conversation_id = ?`
		args = append(args, convID)
	}
	rows, err := tx.QueryContext(ctx, d.rebind(`
		SELECT id, conversation_id, session_title, agent_name, agent_role, killed, git_repo, git_branch, workspace, hostname, is_background
		FROM runs
		WHERE org_id = ? AND lower(owner_email) = ? AND (`+cond+`)
		ORDER BY created_unix ASC, id ASC LIMIT 200`), args...)
	if err != nil {
		return nil, err
	}
	type curRow struct {
		id, conv, title, agName, agRole, repo, branch, ws, host string
		killed, isBg                                            bool
	}
	var existing []curRow
	for rows.Next() {
		var r curRow
		var kInt, bgInt int
		if serr := rows.Scan(&r.id, &r.conv, &r.title, &r.agName, &r.agRole, &kInt, &r.repo, &r.branch, &r.ws, &r.host, &bgInt); serr != nil {
			rows.Close()
			return nil, serr
		}
		r.killed = kInt != 0
		r.isBg = bgInt != 0
		existing = append(existing, r)
	}
	if rerr := rows.Err(); rerr != nil {
		rows.Close()
		return nil, rerr
	}
	rows.Close()

	var changed []string
	for _, r := range existing {
		nextConv := r.conv
		if nextConv == "" && metaConv != "" {
			nextConv = metaConv
		}
		nextTitle := r.title
		if sessTitle != "" && sessTitle != r.title {
			nextTitle = sessTitle
		}
		nextAgName := r.agName
		if nextAgName == "" && agentName != "" {
			nextAgName = agentName
		}
		nextAgRole := r.agRole
		if nextAgRole == "" && agentRole != "" {
			nextAgRole = agentRole
		}
		nextKilled := r.killed
		// Only propagate session-level killed onto the latest run or single-run session;
		// per-run killed flags are applied separately via MarkRunKilled.
		if in.Killed && len(existing) == 1 {
			nextKilled = true
		}
		nextRepo := r.repo
		if gitRepo != "" && (nextRepo == "" || nextRepo != gitRepo) {
			nextRepo = gitRepo
		}
		nextBranch := r.branch
		if gitBranch != "" && nextBranch == "" {
			nextBranch = gitBranch
		}
		nextWS := r.ws
		if workspace != "" && nextWS == "" {
			nextWS = workspace
		}
		nextHost := r.host
		if host != "" && nextHost == "" {
			nextHost = host
		}
		if nextConv == r.conv && nextTitle == r.title && nextAgName == r.agName && nextAgRole == r.agRole &&
			nextKilled == r.killed && nextRepo == r.repo && nextBranch == r.branch && nextWS == r.ws && nextHost == r.host {
			continue
		}
		if _, uerr := tx.ExecContext(ctx, d.rebind(`
			UPDATE runs SET
				conversation_id = ?, session_title = ?, agent_name = ?, agent_role = ?,
				killed = ?, git_repo = ?, git_branch = ?, workspace = ?, hostname = ?
			WHERE id = ? AND org_id = ?`),
			nextConv, nextTitle, nextAgName, nextAgRole,
			boolInt(nextKilled), nextRepo, nextBranch, nextWS, nextHost,
			r.id, p.OrgID); uerr != nil {
			return nil, uerr
		}
		changed = append(changed, r.id)
	}
	if len(changed) == 0 {
		return nil, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return changed, nil
}

// MarkRunKilled marks a single run as killed when not already set, returning true if updated.
func (d *DB) MarkRunKilled(ctx context.Context, p Principal, runID string) (bool, error) {
	if err := d.OwnRun(ctx, p, runID); err != nil {
		return false, err
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, d.rebind(`UPDATE runs SET killed = 1 WHERE id = ? AND org_id = ? AND killed = 0`), runID, p.OrgID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// TraceEnrichment describes metadata fields to backfill onto one existing trace_events row.
type TraceEnrichment struct {
	EventID         string
	Model           string
	Status          string
	DurationMS      int64
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	TotalTokens     int64
}

// EnrichTraceEvents backfills metadata across multiple existing trace_events rows
// for one run inside a single transaction and recomputes the run summary once.
func (d *DB) EnrichTraceEvents(ctx context.Context, p Principal, runID string, items []TraceEnrichment) (int, error) {
	if p.OrgID == "" || runID == "" || len(items) == 0 {
		return 0, nil
	}
	filtered := make([]TraceEnrichment, 0, len(items))
	for _, it := range items {
		if it.EventID == "" {
			continue
		}
		it.Model = contract.CleanMetaText(it.Model, 120)
		it.Status = contract.CleanMetaText(it.Status, 80)
		if it.Model == "" && it.Status == "" && it.DurationMS <= 0 && it.InputTokens <= 0 && it.OutputTokens <= 0 && it.CacheReadTokens <= 0 && it.TotalTokens <= 0 {
			continue
		}
		filtered = append(filtered, it)
	}
	if len(filtered) == 0 {
		return 0, nil
	}

	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	updated := 0
	for _, it := range filtered {
		var ev TraceEvent
		var truncInt, redInt int
		err := tx.QueryRowContext(ctx, d.rebind(`
			SELECT id, org_id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
			       text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
			       truncated, redacted, span_id
			FROM trace_events
			WHERE id = ? AND org_id = ? AND run_id = ?`), it.EventID, p.OrgID, runID).Scan(
			&ev.ID, &ev.OrgID, &ev.RunID, &ev.Kind, &ev.Ts, &ev.TsUnix, &ev.DurationMS,
			&ev.ToolName, &ev.Harness, &ev.Model, &ev.Hostname, &ev.Status,
			&ev.Text, &ev.Args, &ev.Result,
			&ev.InputTokens, &ev.OutputTokens, &ev.CacheReadTokens, &ev.TotalTokens,
			&truncInt, &redInt, &ev.SpanID,
		)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}

		nextModel := ev.Model
		if it.Model != "" && (ev.Model == "" || (len(it.Model) > len(ev.Model) && strings.HasPrefix(it.Model, ev.Model+"-"))) {
			nextModel = it.Model
		}
		nextStatus := ev.Status
		if it.Status != "" && (ev.Status == "" || strings.EqualFold(ev.Status, "ok") || strings.EqualFold(ev.Status, "status_code_ok")) {
			nextStatus = it.Status
		}
		nextDur := ev.DurationMS
		if it.DurationMS > 0 && ev.DurationMS == 0 {
			nextDur = it.DurationMS
		}
		nextIn, nextOut, nextCache, nextTot := ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens, ev.TotalTokens
		if ev.InputTokens == 0 && ev.OutputTokens == 0 && ev.CacheReadTokens == 0 && ev.TotalTokens == 0 && (it.InputTokens > 0 || it.OutputTokens > 0 || it.CacheReadTokens > 0 || it.TotalTokens > 0) {
			nextIn = it.InputTokens
			nextOut = it.OutputTokens
			nextCache = it.CacheReadTokens
			nextTot = contract.ResolveTotalTokens(it.InputTokens, it.CacheReadTokens, it.OutputTokens, it.TotalTokens)
		}

		if nextModel == ev.Model && nextStatus == ev.Status && nextDur == ev.DurationMS &&
			nextIn == ev.InputTokens && nextOut == ev.OutputTokens && nextCache == ev.CacheReadTokens && nextTot == ev.TotalTokens {
			continue
		}

		// Replace via DELETE + INSERT inside the transaction so Postgres forced RLS
		// (trace_events_delete + trace_events_insert) enforces org ownership cleanly.
		if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM trace_events WHERE id = ? AND org_id = ? AND run_id = ?`), it.EventID, p.OrgID, runID); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO trace_events (
				id, org_id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
				text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
				truncated, redacted, span_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			ev.ID, ev.OrgID, ev.RunID, ev.Kind, ev.Ts, ev.TsUnix, nextDur,
			ev.ToolName, ev.Harness, nextModel, ev.Hostname, nextStatus,
			ev.Text, ev.Args, ev.Result,
			nextIn, nextOut, nextCache, nextTot,
			truncInt, redInt, ev.SpanID); err != nil {
			return 0, err
		}
		updated++
	}
	if updated == 0 {
		return 0, nil
	}
	if err := d.recomputeRunSummaryTx(ctx, tx, p.OrgID, runID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

// EnrichTraceEvent backfills missing model, status, duration, or token counts onto an
// existing trace_events row without duplicating the event. Returns true if updated.
func (d *DB) EnrichTraceEvent(ctx context.Context, p Principal, runID, eventID, model, status string, durationMS, inputTok, outputTok, cacheTok, totalTok int64) (bool, error) {
	n, err := d.EnrichTraceEvents(ctx, p, runID, []TraceEnrichment{{
		EventID:         eventID,
		Model:           model,
		Status:          status,
		DurationMS:      durationMS,
		InputTokens:     inputTok,
		OutputTokens:    outputTok,
		CacheReadTokens: cacheTok,
		TotalTokens:     totalTok,
	}})
	return n > 0, err
}

// UpgradeTracePromptText upgrades an existing user_prompt trace_events row when
// a richer variant of the same prompt (such as resolved @[ITEM] links or an
// untruncated transcript_full prompt) arrives during reconciliation.
func (d *DB) UpgradeTracePromptText(ctx context.Context, p Principal, runID, eventID, text string, redacted, truncated bool) (bool, error) {
	if p.OrgID == "" || runID == "" || eventID == "" || strings.TrimSpace(text) == "" {
		return false, nil
	}
	tx, err := d.begin(ctx, p.OrgID)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var ev TraceEvent
	var truncInt, redInt int
	err = tx.QueryRowContext(ctx, d.rebind(`
		SELECT id, org_id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
		       text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
		       truncated, redacted, span_id
		FROM trace_events
		WHERE id = ? AND org_id = ? AND run_id = ?`), eventID, p.OrgID, runID).Scan(
		&ev.ID, &ev.OrgID, &ev.RunID, &ev.Kind, &ev.Ts, &ev.TsUnix, &ev.DurationMS,
		&ev.ToolName, &ev.Harness, &ev.Model, &ev.Hostname, &ev.Status,
		&ev.Text, &ev.Args, &ev.Result,
		&ev.InputTokens, &ev.OutputTokens, &ev.CacheReadTokens, &ev.TotalTokens,
		&truncInt, &redInt, &ev.SpanID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !PrefersPromptText(text, ev.Text) {
		return false, nil
	}
	nextTrunc := boolInt(truncated)
	nextRed := boolInt(redInt != 0 || redacted)
	if _, err := tx.ExecContext(ctx, d.rebind(`DELETE FROM trace_events WHERE id = ? AND org_id = ? AND run_id = ?`), eventID, p.OrgID, runID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO trace_events (
			id, org_id, run_id, kind, ts, ts_unix, duration_ms, tool_name, harness, model, hostname, status,
			text, args, result, input_tokens, output_tokens, cache_read_tokens, total_tokens,
			truncated, redacted, span_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		ev.ID, ev.OrgID, ev.RunID, ev.Kind, ev.Ts, ev.TsUnix, ev.DurationMS,
		ev.ToolName, ev.Harness, ev.Model, ev.Hostname, ev.Status,
		text, ev.Args, ev.Result,
		ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens, ev.TotalTokens,
		nextTrunc, nextRed, ev.SpanID); err != nil {
		return false, err
	}
	if err := d.recomputeRunSummaryTx(ctx, tx, p.OrgID, runID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
