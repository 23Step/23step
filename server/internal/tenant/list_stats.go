package tenant

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
)

const runBaseSelect = `runs.id, runs.org_id, runs.owner_email, runs.name, runs.source, runs.visibility, runs.discoverability, runs.share_id, runs.screen_w, runs.screen_h, runs.created_at, runs.created_unix, runs.finalized, runs.correlation_id, runs.key_id, runs.prompt, runs.prompt_redacted, runs.prompt_truncated, runs.session_id, runs.previous_run_id, runs.retention_days, runs.retention_forever, runs.is_background, runs.background_kind, runs.hostname, runs.conversation_id, runs.session_title, runs.agent_name, runs.agent_role, runs.killed, runs.git_repo, runs.git_branch, runs.workspace, runs.summary_synced, runs.frame_count, runs.screenshot_count, runs.command_count, runs.failed_command_count, runs.event_count, runs.substantive_event_count, runs.empty_heartbeat_count, runs.tool_error_count, runs.other_error_count, runs.input_tokens, runs.output_tokens, runs.cache_read_tokens, runs.total_tokens, runs.primary_harness, runs.primary_model, runs.first_window_title, runs.first_app, runs.latest_description, runs.min_span_unix, runs.max_span_unix, runs.last_activity_unix, runs.usage_summary, runs.manifest_synced, runs.finalized_at, runs.outcome, runs.outcome_detail, runs.min_frame_ts, runs.max_frame_ts, runs.preview_seq, runs.preview_branch, runs.preview_trigger, runs.preview_app, runs.preview_window, runs.preview_has_thumb, runs.preview_ready, runs.media_purged_at`

func scanBaseRun(scan func(dest ...any) error) (RunMeta, error) {
	var run RunMeta
	var fin, redacted, truncated, retForever, isBg, killed int
	var sumSynced, manSynced, pvHasThumb, pvReady int
	var retDays sql.NullInt64
	err := scan(
		&run.ID, &run.OrgID, &run.OwnerEmail, &run.Name, &run.Source,
		&run.Visibility, &run.Discoverability, &run.ShareID,
		&run.ScreenW, &run.ScreenH, &run.CreatedAt, &run.CreatedUnix,
		&fin, &run.CorrelationID, &run.KeyID,
		&run.Prompt, &redacted, &truncated, &run.SessionID, &run.PreviousRunID,
		&retDays, &retForever, &isBg, &run.BackgroundKind, &run.Hostname,
		&run.ConversationID, &run.SessionTitle, &run.AgentName, &run.AgentRole, &killed, &run.GitRepo, &run.GitBranch, &run.Workspace,
		&sumSynced, &run.FrameCount, &run.ScreenshotCount, &run.CommandCount, &run.FailedCommandCount,
		&run.EventCount, &run.SubstantiveEvents, &run.EmptyHeartbeats,
		&run.ToolErrorCount, &run.OtherErrorCount,
		&run.InputTokens, &run.OutputTokens, &run.CacheReadTokens, &run.TotalTokens,
		&run.Harness, &run.Model, &run.WindowTitle, &run.App, &run.Description,
		&run.MinSpanUnix, &run.MaxSpanUnix, &run.LastActivityUnix, &run.UsageSummaryJSON,
		&manSynced, &run.FinalizedAt, &run.Outcome, &run.OutcomeDetail, &run.MinFrameTS, &run.MaxFrameTS,
		&run.PreviewSeq, &run.PreviewBranch, &run.PreviewTrigger, &run.PreviewApp, &run.PreviewWindow, &pvHasThumb, &pvReady, &run.MediaPurgedAt,
	)
	run.Finalized = fin != 0
	run.PromptRedacted = redacted != 0
	run.PromptTruncated = truncated != 0
	run.RetentionForever = retForever != 0
	run.IsBackground = isBg != 0
	run.Killed = killed != 0
	run.SummarySynced = sumSynced != 0
	run.ManifestSynced = manSynced != 0
	run.PreviewHasThumb = pvHasThumb != 0
	run.PreviewReady = pvReady != 0
	run.ErrorCount = run.FailedCommandCount + run.ToolErrorCount + run.OtherErrorCount
	if retDays.Valid && !run.RetentionForever {
		n := int(retDays.Int64)
		run.RetentionDays = &n
	}
	return run, err
}

// listRunsFast scans pre-aggregated run columns in a single indexed query
// (performing zero child-table scans when summary_synced = 1) and lazily
// hydrates any legacy unsynced rows in the same transaction.
func (d *DB) listRunsFast(ctx context.Context, orgID, q string, args ...any) ([]RunMeta, error) {
	var out []RunMeta
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(q), args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			run, err := scanBaseRun(rows.Scan)
			if err != nil {
				rows.Close()
				return err
			}
			out = append(out, run)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(out) == 0 {
			return nil
		}
		var unsyncedIdx []int
		var unsyncedIDs []string
		for i := range out {
			if !out[i].SummarySynced {
				unsyncedIdx = append(unsyncedIdx, i)
				unsyncedIDs = append(unsyncedIDs, out[i].ID)
			}
		}
		if len(unsyncedIdx) == 0 {
			return nil
		}
		unsyncedSlice := make([]RunMeta, len(unsyncedIdx))
		for k, idx := range unsyncedIdx {
			unsyncedSlice[k] = out[idx]
		}
		if err := d.hydrateRunMetas(ctx, qx, orgID, unsyncedSlice); err != nil {
			return err
		}
		for k, idx := range unsyncedIdx {
			out[idx] = unsyncedSlice[k]
		}
		_ = d.recomputeRunSummariesTx(ctx, qx, orgID, unsyncedIDs)
		return nil
	})
	return out, err
}

func (d *DB) hydrateRunMetas(ctx context.Context, qx sqlExec, orgID string, runs []RunMeta) error {
	idxByID := make(map[string][]int, len(runs))
	ids := make([]string, 0, len(runs))
	for i := range runs {
		id := runs[i].ID
		if _, seen := idxByID[id]; !seen {
			ids = append(ids, id)
		}
		idxByID[id] = append(idxByID[id], i)
	}
	inClause, inArgs := buildInClause(orgID, ids)

	// 1. Scan lightweight trace_events columns (no TOASTed text/args/result) in one index pass
	// to compute EventCount, error counts, token sums, and primary Harness + Model.
	type metaTraceAccum struct {
		cnt         int
		toolErrCnt  int
		otherErrCnt int
		inTok       int64
		outTok      int64
		cacheTok    int64
		totTok      int64
		hostname    string
		id          traceIdentityAccum
	}
	accByID := make(map[string]*metaTraceAccum, len(ids))
	tRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT run_id, kind, status, harness, model, hostname, input_tokens, output_tokens, cache_read_tokens, total_tokens
		FROM trace_events
		WHERE org_id = ? AND run_id IN (`+inClause+`)
		ORDER BY run_id, ts_unix, id`), inArgs...)
	if err != nil {
		return err
	}
	for tRows.Next() {
		var runID, kind, status, harness, model, teHost string
		var inTok, outTok, cacheTok, totTok int64
		if err := tRows.Scan(&runID, &kind, &status, &harness, &model, &teHost, &inTok, &outTok, &cacheTok, &totTok); err != nil {
			tRows.Close()
			return err
		}
		ac := accByID[runID]
		if ac == nil {
			ac = &metaTraceAccum{}
			accByID[runID] = ac
		}
		ac.cnt++
		if contract.IsTraceErrorStatus(status) {
			if kind == "tool_call" || kind == "tool_result" {
				ac.toolErrCnt++
			} else {
				ac.otherErrCnt++
			}
		}
		ac.inTok += inTok
		ac.outTok += outTok
		ac.cacheTok += cacheTok
		ac.totTok += totTok
		if ac.hostname == "" && teHost != "" {
			ac.hostname = teHost
		}
		ac.id.observe(harness, model, summaryEntryTotalTokens(inTok, cacheTok, outTok, totTok))
	}
	if err := tRows.Err(); err != nil {
		tRows.Close()
		return err
	}
	tRows.Close()
	for runID, ac := range accByID {
		for _, idx := range idxByID[runID] {
			runs[idx].EventCount = ac.cnt
			runs[idx].ToolErrorCount = ac.toolErrCnt
			runs[idx].ErrorCount += ac.toolErrCnt + ac.otherErrCnt
			runs[idx].InputTokens = ac.inTok
			runs[idx].OutputTokens = ac.outTok
			runs[idx].CacheReadTokens = ac.cacheTok
			runs[idx].TotalTokens = ac.totTok
			runs[idx].Harness = ac.id.harness
			runs[idx].Model = ac.id.model
			if runs[idx].Hostname == "" && ac.hostname != "" {
				runs[idx].Hostname = ac.hostname
			}
		}
	}

	// 2. Aggregate commands count and failed commands count in one scan.
	cRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT run_id, COUNT(1), COALESCE(SUM(CASE WHEN exit_code IS NOT NULL AND exit_code <> 0 THEN 1 ELSE 0 END), 0), COALESCE(MAX(NULLIF(hostname, '')), '')
		FROM commands
		WHERE org_id = ? AND run_id IN (`+inClause+`)
		GROUP BY run_id`), inArgs...)
	if err != nil {
		return err
	}
	for cRows.Next() {
		var runID, cmdHost string
		var cnt, failedCnt int
		if err := cRows.Scan(&runID, &cnt, &failedCnt, &cmdHost); err != nil {
			cRows.Close()
			return err
		}
		for _, idx := range idxByID[runID] {
			runs[idx].CommandCount = cnt
			runs[idx].FailedCommandCount = failedCnt
			runs[idx].ErrorCount += failedCnt
			if runs[idx].Hostname == "" && cmdHost != "" {
				runs[idx].Hostname = cmdHost
			}
		}
	}
	if err := cRows.Err(); err != nil {
		cRows.Close()
		return err
	}
	cRows.Close()

	// 3. Hydrate frame_meta count, screenshot count, earliest non-empty window_title & app, and latest non-empty description.
	fRows, err := qx.QueryContext(ctx, d.rebind(`
		SELECT run_id, branch_id, seq, app, window_title, description, hostname
		FROM frame_meta
		WHERE org_id = ? AND run_id IN (`+inClause+`)
		ORDER BY run_id, seq ASC`), inArgs...)
	if err != nil {
		return err
	}
	for fRows.Next() {
		var runID, branchID, app, winTitle, desc, fmHost string
		var seq int
		if err := fRows.Scan(&runID, &branchID, &seq, &app, &winTitle, &desc, &fmHost); err != nil {
			fRows.Close()
			return err
		}
		isFrame := seq > 0
		isShot := isFrame && !(branchID == "" && seq > contract.ArtifactSeqBase && app == "Artifact")
		for _, idx := range idxByID[runID] {
			if isFrame {
				runs[idx].FrameCount++
			}
			if isShot {
				runs[idx].ScreenshotCount++
			}
			if runs[idx].WindowTitle == "" && winTitle != "" {
				runs[idx].WindowTitle = winTitle
			}
			if runs[idx].App == "" && app != "" {
				runs[idx].App = app
			}
			if runs[idx].Hostname == "" && fmHost != "" {
				runs[idx].Hostname = fmHost
			}
			if desc != "" {
				runs[idx].Description = desc
			}
		}
	}
	if err := fRows.Err(); err != nil {
		fRows.Close()
		return err
	}
	fRows.Close()
	return nil
}

func buildInClause(orgID string, ids []string) (string, []any) {
	var b strings.Builder
	args := make([]any, 0, 1+len(ids))
	args = append(args, orgID)
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('?')
		args = append(args, id)
	}
	return b.String(), args
}

// RunListSummary holds compact, slice-projected command and telemetry aggregates
// for a single run so /app/steps and /app/live/events can summarize 50 runs in
// one database round-trip without detoasting large tool payloads.
type RunListSummary struct {
	CommandCount       int
	FailedCommandCount int
	FirstCommand       string
	LatestCmdNS        int64
	LatestCmdText      string
	HasLatestCmd       bool

	TraceCount           int
	SubstantiveTraceCnt  int
	EmptySessionHeartCnt int
	ToolErrorCount       int
	OtherTraceErrorCount int

	PromptSampleRaw     string
	ThoughtSampleRaw    string
	ToolName            string
	ToolResultSampleRaw string
	ToolStatus          string
	ResponseSampleRaw   string
	FallbackKind        string
	FallbackTextRaw     string

	StatusEvents []contract.TraceEvent

	MinSpanStart time.Time
	MaxSpanEnd   time.Time
	HasSpan      bool

	Model             string
	Harness           string
	Hostname          string
	ThoughtCount      int
	ThoughtRunes      int
	ToolCount         int
	LogicalToolCount  int
	EditCount         int
	VerifyCount       int
	LastVerifyPassed  bool
	LastActionFailed  bool
	PlanTotal         int
	PlanDone          int
	PlanActive        int
	PlanStepTitle     string
	ActionsSincePlan  int
	HasAIEstimate     bool
	AIEstimatePct     int
	AIEstimatedSteps  int
	AIEstimatedSecs   int
	ActionsSinceAIEst int
	HasResponse       bool
	CommitReady       bool
	CommitBranch      string
	LatestTraceNS     int64
	LatestTraceKind   string
	LatestTraceTool   string
	LatestTraceText   string
	LatestTraceArgs   string
	LatestTraceResult string
	HasLatestTrace    bool
}

func (r *RunListSummary) addSpan(ts string, durMS int64) {
	sp, ok := contract.EntrySpanFromTS(ts, durMS)
	if !ok || sp.Start.IsZero() {
		return
	}
	end := sp.End
	if end.Before(sp.Start) {
		end = sp.Start
	}
	if !r.HasSpan || sp.Start.Before(r.MinSpanStart) {
		r.MinSpanStart = sp.Start
	}
	if !r.HasSpan || end.After(r.MaxSpanEnd) {
		r.MaxSpanEnd = end
	}
	r.HasSpan = true
}

type indexedStatusEv struct {
	idx int
	ev  contract.TraceEvent
}

type traceIdentityAccum struct {
	harness       string
	model         string
	harnessTokens map[string]int64
	modelTokens   map[string]int64
	topHarnessTok int64
	topModelTok   int64
}

func (a *traceIdentityAccum) observe(harness, model string, tokTotal int64) {
	if cleanH := strings.TrimSpace(harness); cleanH != "" {
		if a.harnessTokens == nil {
			a.harnessTokens = make(map[string]int64)
		}
		a.harnessTokens[cleanH] += tokTotal
		if a.harnessTokens[cleanH] >= a.topHarnessTok {
			a.topHarnessTok = a.harnessTokens[cleanH]
			a.harness = cleanH
		}
	}
	if cleanM := strings.TrimSpace(model); cleanM != "" {
		if a.modelTokens == nil {
			a.modelTokens = make(map[string]int64)
		}
		a.modelTokens[cleanM] += tokTotal
		if a.modelTokens[cleanM] >= a.topModelTok {
			a.topModelTok = a.modelTokens[cleanM]
			a.model = cleanM
		}
	}
}

// ResolveTraceHarnessAndModel returns the primary harness and model for a slice
// of trace events ordered chronologically, matching hydrateRunMetas and BatchRunSummaries.
func ResolveTraceHarnessAndModel(events []TraceEvent) (harness, model string) {
	var acc traceIdentityAccum
	for _, ev := range events {
		acc.observe(ev.Harness, ev.Model, summaryEntryTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens))
	}
	return acc.harness, acc.model
}

type runSummaryBuilder struct {
	sum               RunListSummary
	id                traceIdentityAccum
	toolCallsOnly     int
	toolResultsOnly   int
	lastToolWasVerify bool
	taskAccum         contract.TaskPlanAccum
	hasExplicitPlan   bool
	hasPrompt         bool
	hasThought        bool
	hasToolResult     bool
	hasFallback       bool
	sessionStatuses   []indexedStatusEv
	lastNonEmpty      indexedStatusEv
	hasLastNonEmpty   bool
}

// BatchRunSummaries fetches compact command and trace summaries for all runIDs
// in a single RLS-scoped transaction.
func (d *DB) BatchRunSummaries(ctx context.Context, orgID string, runIDs []string) (map[string]*RunListSummary, error) {
	out := make(map[string]*RunListSummary, len(runIDs))
	if orgID == "" || len(runIDs) == 0 {
		return out, nil
	}
	seen := make(map[string]*runSummaryBuilder, len(runIDs))
	ids := make([]string, 0, len(runIDs))
	for _, id := range runIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] != nil {
			continue
		}
		seen[id] = &runSummaryBuilder{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return out, nil
	}
	inClause, inArgs := buildInClause(orgID, ids)

	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		cRows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT run_id, started_at, duration_ms, exit_code, SUBSTR(command, 1, 2000), hostname
			FROM commands
			WHERE org_id = ? AND run_id IN (`+inClause+`)
			ORDER BY run_id, started_at, seq`), inArgs...)
		if err != nil {
			return err
		}
		for cRows.Next() {
			var runID, startedAt, cmd, cmdHost string
			var dur, exitCode sql.NullInt64
			if err := cRows.Scan(&runID, &startedAt, &dur, &exitCode, &cmd, &cmdHost); err != nil {
				cRows.Close()
				return err
			}
			b := seen[runID]
			if b == nil {
				continue
			}
			if b.sum.Hostname == "" && cmdHost != "" {
				b.sum.Hostname = cmdHost
			}
			cmdIdx := b.sum.CommandCount
			b.sum.CommandCount++
			isVerifyCmd := contract.IsVerifyCommand(cmd)
			if isVerifyCmd {
				b.sum.VerifyCount++
			}
			if exitCode.Valid && exitCode.Int64 != 0 {
				b.sum.FailedCommandCount++
				b.sum.LastActionFailed = true
				if isVerifyCmd {
					b.sum.LastVerifyPassed = false
				}
			} else if exitCode.Valid && exitCode.Int64 == 0 {
				b.sum.LastActionFailed = false
				if isVerifyCmd {
					b.sum.LastVerifyPassed = true
				}
			}
			if cmdIdx == 0 {
				b.sum.FirstCommand = cmd
			}
			durMS := int64(0)
			if dur.Valid {
				durMS = dur.Int64
			}
			b.sum.addSpan(startedAt, durMS)

			ns := parseSummaryTimeNano(startedAt)
			if ns == 0 {
				ns = int64(1000 + cmdIdx)
			}
			if !b.sum.HasLatestCmd || ns >= b.sum.LatestCmdNS {
				b.sum.LatestCmdNS = ns
				b.sum.LatestCmdText = cmd
				b.sum.HasLatestCmd = true
			}
		}
		if err := cRows.Err(); err != nil {
			cRows.Close()
			return err
		}
		cRows.Close()

		statusNeedsRes := `te.kind IN ('tool_result', 'session') OR LOWER(TRIM(te.status)) NOT IN ('', 'ok', 'status_code_ok', 'status_code_unset')`
		planToolArgsExpr := `CASE WHEN LOWER(TRIM(te.status)) IN (` + waitingStatusSQLSet + `) THEN SUBSTR(te.args, 1, 4096) WHEN te.kind = 'tool_call' THEN (CASE WHEN LOWER(te.tool_name) LIKE '%step%' OR LOWER(te.tool_name) LIKE '%todo%' OR LOWER(te.tool_name) LIKE '%plan%' OR LOWER(te.tool_name) LIKE '%task%' OR LOWER(te.tool_name) LIKE '%question%' OR LOWER(te.tool_name) LIKE '%ask%' OR LOWER(te.tool_name) LIKE '%input%' THEN SUBSTR(te.args, 1, 4096) ELSE SUBSTR(te.args, 1, 240) END) ELSE '' END`
		tRows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT te.run_id, te.kind, te.ts, te.ts_unix, te.duration_ms, te.tool_name, te.harness, te.model, te.hostname, te.status,
			       SUBSTR(te.text, 1, 2600),
			       `+planToolArgsExpr+`,
			       CASE WHEN `+statusNeedsRes+` THEN SUBSTR(te.result, 1, 1000) ELSE '' END,
			       CASE WHEN te.kind = 'session' THEN (`+d.nonEmptySessionFlagExpr()+`) ELSE 1 END,
			       te.input_tokens, te.output_tokens, te.cache_read_tokens, te.total_tokens
			FROM trace_events te
			WHERE te.org_id = ? AND te.run_id IN (`+inClause+`)
			ORDER BY te.run_id, te.ts_unix, te.id`), inArgs...)
		if err != nil {
			return err
		}
		for tRows.Next() {
			var runID, kind, ts, toolName, harness, model, teHost, status, text, args, result string
			var tsUnix, durMS int64
			var nonEmptySession int
			var inTok, outTok, cacheTok, totTok int64
			if err := tRows.Scan(
				&runID, &kind, &ts, &tsUnix, &durMS,
				&toolName, &harness, &model, &teHost, &status,
				&text, &args, &result, &nonEmptySession,
				&inTok, &outTok, &cacheTok, &totTok,
			); err != nil {
				tRows.Close()
				return err
			}
			b := seen[runID]
			if b == nil {
				continue
			}
			evIdx := b.sum.TraceCount
			b.sum.TraceCount++
			if contract.IsTraceErrorStatus(status) {
				if kind == "tool_call" || kind == "tool_result" {
					b.sum.ToolErrorCount++
				} else {
					b.sum.OtherTraceErrorCount++
				}
			}

			tokTotal := summaryEntryTotalTokens(inTok, cacheTok, outTok, totTok)
			if kind == "session" && nonEmptySession == 0 && tokTotal == 0 {
				b.sum.EmptySessionHeartCnt++
			} else {
				b.sum.SubstantiveTraceCnt++
			}
			b.sum.addSpan(ts, durMS)

			trimmedText := strings.TrimSpace(text)
			if !b.hasPrompt && kind == "user_prompt" && trimmedText != "" {
				b.sum.PromptSampleRaw = text
				b.hasPrompt = true
			}
			if !b.hasThought && kind == "thought" && trimmedText != "" {
				b.sum.ThoughtSampleRaw = text
				b.hasThought = true
			}
			if !b.hasToolResult && kind == "tool_result" {
				tName := strings.TrimSpace(toolName)
				resTxt := strings.TrimSpace(result)
				if resTxt == "" && trimmedText != tName {
					resTxt = trimmedText
				}
				if tName != "" || resTxt != "" {
					b.sum.ToolName = tName
					b.sum.ToolResultSampleRaw = resTxt
					b.sum.ToolStatus = status
					b.hasToolResult = true
				}
			}
			if kind == "assistant_response" && trimmedText != "" {
				b.sum.ResponseSampleRaw = text
			}
			if !b.hasFallback && trimmedText != "" {
				b.sum.FallbackKind = kind
				b.sum.FallbackTextRaw = text
				b.hasFallback = true
			}

			trimmedStatus := strings.TrimSpace(status)
			if kind == "session" && !contract.IsWaitingForUserStatus(trimmedStatus) && (trimmedStatus != "" || trimmedText != "") {
				b.sessionStatuses = append(b.sessionStatuses, indexedStatusEv{
					idx: evIdx,
					ev:  contract.TraceEvent{Kind: kind, Status: status, Text: text, Result: result},
				})
			}
			if !(kind == "session" && trimmedText == "" && trimmedStatus == "") {
				evArgs := ""
				if (kind == "tool_call" && contract.IsAskUserQuestionTool(toolName)) || contract.IsWaitingForUserStatus(status) {
					evArgs = args
				}
				b.lastNonEmpty = indexedStatusEv{
					idx: evIdx,
					ev:  contract.TraceEvent{Kind: kind, Ts: ts, ToolName: toolName, Status: status, Text: text, Args: evArgs, Result: result},
				}
				b.hasLastNonEmpty = true
			}

			b.id.observe(harness, model, tokTotal)
			b.sum.Harness = b.id.harness
			b.sum.Model = b.id.model
			if b.sum.Hostname == "" && teHost != "" {
				b.sum.Hostname = teHost
			}
			if contract.IsCommitReadyTraceKind(kind) {
				if sig, ok := contract.ParseCommitReadyText(text); ok {
					b.sum.CommitReady = sig.Ready
					if sig.Ready {
						if sig.Branch != "" {
							b.sum.CommitBranch = sig.Branch
						}
					} else {
						b.sum.CommitBranch = ""
					}
				}
			}
			switch kind {
			case "thought":
				b.sum.ThoughtCount++
				b.sum.ThoughtRunes += utf8.RuneCountInString(text)
				if b.sum.PlanTotal > 0 {
					b.sum.ActionsSincePlan++
				}
				if b.sum.HasAIEstimate {
					b.sum.ActionsSinceAIEst++
				}
				if sig, ok := contract.ParseAIEstimateText(text, false); ok {
					b.sum.HasAIEstimate = true
					b.sum.ActionsSinceAIEst = 0
					if sig.HasPct {
						b.sum.AIEstimatePct = sig.Pct
					}
					if sig.HasSteps {
						b.sum.AIEstimatedSteps = sig.EstimatedSteps
					}
					if sig.HasDuration {
						b.sum.AIEstimatedSecs = sig.EstimatedSeconds
					}
					if sig.HasInlinePlan && !b.hasExplicitPlan {
						b.sum.PlanTotal = sig.PlanTotal
						b.sum.PlanDone = sig.PlanDone
						b.sum.PlanActive = 1
						b.sum.ActionsSincePlan = 0
					}
				}
			case "tool_call":
				b.sum.ToolCount++
				b.toolCallsOnly++
				if contract.IsEditToolName(toolName) {
					b.sum.EditCount++
				}
				isVerifyTool := contract.IsShellToolName(toolName) && contract.IsVerifyCommand(args)
				b.lastToolWasVerify = isVerifyTool
				if isVerifyTool {
					b.sum.VerifyCount++
				}
				if pp, ok := contract.ParsePlanToolCall(toolName, args); ok && pp.Valid {
					b.hasExplicitPlan = true
					b.sum.PlanTotal = pp.Total
					b.sum.PlanDone = pp.Done
					b.sum.PlanActive = pp.Active
					if pp.ActiveTitle != "" {
						b.sum.PlanStepTitle = pp.ActiveTitle
					}
					b.sum.ActionsSincePlan = 0
				} else if pp, ok := b.taskAccum.Observe(toolName, args); ok && pp.Valid && !b.hasExplicitPlan {
					b.sum.PlanTotal = pp.Total
					b.sum.PlanDone = pp.Done
					b.sum.PlanActive = pp.Active
					if pp.ActiveTitle != "" {
						b.sum.PlanStepTitle = pp.ActiveTitle
					}
					b.sum.ActionsSincePlan = 0
				} else {
					if b.sum.PlanTotal > 0 {
						b.sum.ActionsSincePlan++
					}
					if b.sum.HasAIEstimate {
						b.sum.ActionsSinceAIEst++
					}
				}
				if contract.IsTraceErrorStatus(status) {
					b.sum.LastActionFailed = true
					if isVerifyTool {
						b.sum.LastVerifyPassed = false
					}
				}
			case "tool_result":
				b.sum.ToolCount++
				b.toolResultsOnly++
				isVerifyRes := b.lastToolWasVerify || (contract.IsShellToolName(toolName) && contract.IsVerifyCommand(args))
				b.lastToolWasVerify = false
				if contract.IsTraceErrorStatus(status) {
					b.sum.LastActionFailed = true
					if isVerifyRes {
						b.sum.LastVerifyPassed = false
					}
				} else {
					b.sum.LastActionFailed = false
					if isVerifyRes || (b.sum.VerifyCount > 0 && contract.IsShellToolName(toolName) && strings.Contains(strings.ToLower(result), "pass")) {
						b.sum.LastVerifyPassed = true
					}
				}
			case "assistant_response":
				b.sum.HasResponse = true
			}

			switch kind {
			case "user_prompt", "thought", "tool_call", "tool_result", "subagent", "assistant_response":
				ns := tsUnix
				if ns == 0 {
					ns = parseSummaryTimeNano(ts)
				}
				if ns == 0 {
					ns = int64(2000 + evIdx)
				}
				if !b.sum.HasLatestTrace || ns >= b.sum.LatestTraceNS {
					b.sum.LatestTraceNS = ns
					b.sum.LatestTraceKind = kind
					b.sum.LatestTraceTool = toolName
					b.sum.LatestTraceText = text
					b.sum.LatestTraceArgs = args
					b.sum.LatestTraceResult = result
					b.sum.HasLatestTrace = true
				}
			}
		}
		if err := tRows.Err(); err != nil {
			tRows.Close()
			return err
		}
		tRows.Close()
		return nil
	})
	if err != nil {
		return nil, err
	}

	for _, id := range ids {
		b := seen[id]
		if b.toolCallsOnly >= b.toolResultsOnly {
			b.sum.LogicalToolCount = b.toolCallsOnly
		} else {
			b.sum.LogicalToolCount = b.toolResultsOnly
		}
		if len(b.sessionStatuses) > 0 || b.hasLastNonEmpty {
			evs := make([]contract.TraceEvent, 0, len(b.sessionStatuses)+1)
			for _, item := range b.sessionStatuses {
				evs = append(evs, item.ev)
			}
			if b.hasLastNonEmpty && (len(b.sessionStatuses) == 0 || b.sessionStatuses[len(b.sessionStatuses)-1].idx != b.lastNonEmpty.idx) {
				evs = append(evs, b.lastNonEmpty.ev)
			}
			b.sum.StatusEvents = evs
		}
		cp := b.sum
		out[id] = &cp
	}
	return out, nil
}

func summaryEntryTotalTokens(inTok, cacheTok, outTok, totTok int64) int64 {
	if totTok > 0 {
		if sum := inTok + outTok; totTok < sum {
			return sum
		}
		return totTok
	}
	if sum := inTok + cacheTok + outTok; sum > 0 {
		return sum
	}
	return 0
}

func parseSummaryTimeNano(s string) int64 {
	if t, ok := contract.ParseStepTime(s); ok {
		return t.UnixNano()
	}
	return 0
}
