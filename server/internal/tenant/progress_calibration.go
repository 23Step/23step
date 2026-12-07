package tenant

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// ProgressSample represents the observed step work and duration of one completed
// run from the organization's dashboard history, used to calibrate live progress.
type ProgressSample struct {
	IsBackground bool
	Model        string
	Harness      string
	WorkSteps    int
	DurationMS   int64
	OutputTokens int64
}

// CollectProgressSamples loads up to limit recent completed, non-aborted runs
// for orgID in a single indexed scan on runs (zero child-table queries).
func (d *DB) CollectProgressSamples(ctx context.Context, orgID string, limit int) ([]ProgressSample, error) {
	if d == nil || orgID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 400 {
		limit = 240
	}
	out := make([]ProgressSample, 0, 64)
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT runs.is_background, runs.primary_model, runs.primary_harness,
			       runs.frame_count, runs.screenshot_count, runs.command_count,
			       runs.substantive_event_count, runs.event_count,
			       runs.output_tokens, runs.min_span_unix, runs.max_span_unix,
			       runs.created_at, runs.finalized_at, runs.usage_summary
			FROM runs
			WHERE runs.org_id = ?
			  AND runs.finalized = 1
			  AND runs.killed = 0
			  AND runs.outcome NOT IN ('error', 'quota_exceeded', 'stopped_by_user')
			ORDER BY runs.created_unix DESC, runs.id DESC
			LIMIT ?`), orgID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()

		for rows.Next() {
			var isBg int
			var model, harness, createdAt, finalizedAt, usageJSON string
			var frameCnt, shotCnt, cmdCnt, subEvCnt, evCnt int
			var outTok, minSpanUnix, maxSpanUnix int64
			if err := rows.Scan(
				&isBg, &model, &harness,
				&frameCnt, &shotCnt, &cmdCnt,
				&subEvCnt, &evCnt,
				&outTok, &minSpanUnix, &maxSpanUnix,
				&createdAt, &finalizedAt, &usageJSON,
			); err != nil {
				return err
			}

			frames := shotCnt
			if frames <= 0 && frameCnt > 0 {
				frames = frameCnt
			}

			workSteps := 0
			if usageJSON != "" && usageJSON != "{}" {
				var us struct {
					Thoughts  int `json:"thoughts"`
					ToolCalls int `json:"tool_calls"`
				}
				if json.Unmarshal([]byte(usageJSON), &us) == nil && (us.Thoughts > 0 || us.ToolCalls > 0) {
					workSteps = us.Thoughts + us.ToolCalls + cmdCnt + frames
				}
			}
			if workSteps <= 0 {
				evBase := subEvCnt
				if evBase <= 0 && evCnt > 0 {
					evBase = evCnt
				}
				// Approximate thoughts + deduplicated tool calls when usage_summary was empty.
				approxTraceSteps := (evBase + 1) / 2
				workSteps = approxTraceSteps + cmdCnt + frames
			}

			var durMS int64
			if minSpanUnix > 0 && maxSpanUnix >= minSpanUnix {
				durMS = (maxSpanUnix - minSpanUnix) / int64(time.Millisecond)
			}
			if finAt, ok1 := contract.ParseStepTime(finalizedAt); ok1 {
				if crAt, ok2 := contract.ParseStepTime(createdAt); ok2 && finAt.After(crAt) {
					wallMS := finAt.Sub(crAt).Milliseconds()
					// Prefer span timing when wallMS reflects a long idle reaper gap,
					// otherwise take wallMS when spans were point-in-time.
					if durMS <= 0 || (wallMS > durMS && wallMS <= 30*60*1000 && wallMS <= durMS*4+15000) {
						durMS = wallMS
					}
				}
			}
			if workSteps <= 0 && durMS < 500 {
				continue
			}
			// Guard against stale unreaped multi-hour outliers skewing expectations.
			if durMS > 45*60*1000 {
				durMS = 45 * 60 * 1000
			}
			out = append(out, ProgressSample{
				IsBackground: isBg != 0,
				Model:        strings.TrimSpace(model),
				Harness:      strings.TrimSpace(harness),
				WorkSteps:    workSteps,
				DurationMS:   durMS,
				OutputTokens: outTok,
			})
		}
		return rows.Err()
	})
	return out, err
}
