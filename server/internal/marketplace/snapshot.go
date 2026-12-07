package marketplace

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/reviewkit"
	"github.com/23Step/23step/server/internal/tenant"
	"go.temporal.io/sdk/activity"
)

// RecordActivityHeartbeat safely emits a Temporal activity heartbeat when ctx belongs to a
// live Temporal worker or test activity environment, no-opping in direct Go unit invocations.
func RecordActivityHeartbeat(ctx context.Context, details ...any) {
	if ctx != nil && activity.IsActivity(ctx) {
		activity.RecordHeartbeat(ctx, details...)
	}
}

// ObjectReader provides read/write access to run manifests, thumbnails, annotations,
// and 7-day claim-check overflow blobs without coupling marketplace to HTTP handlers.
type ObjectReader interface {
	ReadManifest(ctx context.Context, runID string) (contract.Manifest, bool)
	ReadThumbJPEG(ctx context.Context, runID, branch string, seq int) ([]byte, error)
	ListAnnotations(ctx context.Context, runID string) (map[string][]byte, error)
	PutOverflow(ctx context.Context, key string, data []byte) error
	GetOverflow(ctx context.Context, key string) ([]byte, error)
}

const (
	maxKeyframesPerSession = 8
	maxKeyframeRawBytes    = 48 * 1024
	maxTraceTextChars      = 6000
	maxCommandChars        = 2000
)

func clipUTF8(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxChars {
		return s
	}
	// Preserve UTF-8 rune boundary cleanly.
	count := 0
	for idx := range s {
		if count >= maxChars {
			return s[:idx] + " …[truncated]"
		}
		count++
	}
	return s
}

// AssembleSessionSnapshot packages every run, prompt, trace event, diff, command,
// comment, frame sidecar, and representative JPEG keyframe for sessionID inside orgID.
func AssembleSessionSnapshot(
	ctx context.Context,
	db *tenant.DB,
	objs ObjectReader,
	orgID, sessionID, triggerSource, targetPlugin string,
) (SessionSnapshotV1, tenant.SessionPublication, error) {
	runs, err := db.AllSessionRunsForOrg(ctx, orgID, sessionID)
	if err != nil {
		return SessionSnapshotV1{}, tenant.SessionPublication{}, err
	}
	return AssembleSessionSnapshotFromRuns(
		ctx, db, objs,
		orgID, orgID, sessionID,
		runs,
		triggerSource, targetPlugin,
		"", "", "",
	)
}

// AssembleSessionSnapshotFromRuns packages an explicit slice of runs belonging to
// sourceOrgID into a SessionSnapshotV1 scoped to targetOrgID / targetSessionID.
// When sourceOrgID != targetOrgID (cross-org review of a public shared step), only
// runs with Visibility == "public" are included so private sibling runs can never leak.
func AssembleSessionSnapshotFromRuns(
	ctx context.Context,
	db *tenant.DB,
	objs ObjectReader,
	sourceOrgID, targetOrgID, targetSessionID string,
	runs []tenant.RunMeta,
	triggerSource, targetPlugin string,
	overrideOwnerEmail, overrideVisibility, overrideDiscoverability string,
) (SessionSnapshotV1, tenant.SessionPublication, error) {
	sourceOrgID = strings.TrimSpace(sourceOrgID)
	targetOrgID = strings.TrimSpace(targetOrgID)
	if targetOrgID == "" {
		targetOrgID = sourceOrgID
	}
	crossOrg := sourceOrgID != "" && targetOrgID != "" && sourceOrgID != targetOrgID
	if crossOrg {
		filtered := make([]tenant.RunMeta, 0, len(runs))
		for _, rm := range runs {
			if strings.EqualFold(strings.TrimSpace(rm.Visibility), contract.VisPublic) {
				filtered = append(filtered, rm)
			}
		}
		runs = filtered
	}
	if len(runs) == 0 {
		return SessionSnapshotV1{}, tenant.SessionPublication{}, tenant.ErrNotFound
	}

	grouped := tenant.GroupRunsIntoSessions(runs)
	var sg tenant.SessionGroup
	if len(grouped) > 0 {
		sg = grouped[0]
		for _, cand := range grouped {
			if cand.SessionID == targetSessionID {
				sg = cand
				break
			}
		}
	}

	ownerEmail := sg.OwnerEmail
	if strings.TrimSpace(overrideOwnerEmail) != "" {
		ownerEmail = strings.TrimSpace(overrideOwnerEmail)
	}
	visibility := sg.Visibility
	if strings.TrimSpace(overrideVisibility) != "" {
		visibility = strings.TrimSpace(overrideVisibility)
	}
	discoverability := sg.Discoverability
	if strings.TrimSpace(overrideDiscoverability) != "" {
		discoverability = strings.TrimSpace(overrideDiscoverability)
	}

	snap := SessionSnapshotV1{
		SchemaVersion:   1,
		OrgID:           targetOrgID,
		SessionID:       targetSessionID,
		ConversationID:  sg.ConversationID,
		TriggerSource:   triggerSource,
		TargetPlugin:    targetPlugin,
		Title:           sg.Title,
		OwnerEmail:      ownerEmail,
		Visibility:      visibility,
		Discoverability: discoverability,
		Hostname:        sg.Hostname,
		Harness:         sg.Harness,
		Model:           sg.Model,
		GitRepo:         sg.GitRepo,
		GitBranch:       sg.GitBranch,
		Workspace:       sg.Workspace,
		RunCount:        len(runs),
	}
	if snap.Visibility == "" {
		snap.Visibility = contract.VisPrivate
	}
	if snap.Discoverability == "" {
		snap.Discoverability = contract.DiscHidden
	}

	type keyframeCand struct {
		kf       SnapshotKeyframe
		priority int
		tsUnix   int64
	}
	var kfCands []keyframeCand

	var minStart time.Time
	var maxEnd time.Time
	var latestRunID string
	var lastFinUnix int64

	readOrgID := sourceOrgID
	if readOrgID == "" {
		readOrgID = targetOrgID
	}

	snapRuns := make([]SnapshotRun, 0, len(runs))
	for _, rm := range runs {
		if err := ctx.Err(); err != nil {
			return SessionSnapshotV1{}, tenant.SessionPublication{}, err
		}
		latestRunID = rm.ID
		if t, ok := contract.ParseStepTime(rm.CreatedAt); ok {
			if minStart.IsZero() || t.Before(minStart) {
				minStart = t
			}
			if t.After(maxEnd) {
				maxEnd = t
			}
		}
		if t, ok := contract.ParseStepTime(rm.FinalizedAt); ok {
			if t.After(maxEnd) {
				maxEnd = t
			}
			if u := t.Unix(); u > lastFinUnix {
				lastFinUnix = u
			}
		}
		if rm.LastActivityUnix > 0 {
			actSec := rm.LastActivityUnix / int64(time.Second)
			if actSec > lastFinUnix {
				lastFinUnix = actSec
			}
		}

		snap.TotalInputTokens += rm.InputTokens
		snap.TotalOutputTokens += rm.OutputTokens
		snap.TotalCacheReadTokens += rm.CacheReadTokens
		snap.TotalTokens += rm.TotalTokens
		snap.ErrorCount += rm.FailedCommandCount + rm.ToolErrorCount + rm.OtherErrorCount

		traces, _ := db.ListTraceEvents(ctx, readOrgID, rm.ID)
		cmds, _ := db.ListCommands(ctx, readOrgID, rm.ID)
		var man contract.Manifest
		hasMan := false
		if objs != nil {
			man, hasMan = objs.ReadManifest(ctx, rm.ID)
		}

		sTraces := make([]SnapshotTrace, 0, len(traces))
		for _, te := range traces {
			sTraces = append(sTraces, SnapshotTrace{
				ID:           te.ID,
				Kind:         te.Kind,
				Ts:           te.Ts,
				DurationMS:   te.DurationMS,
				ToolName:     te.ToolName,
				Status:       te.Status,
				Model:        te.Model,
				Text:         clipUTF8(te.Text, maxTraceTextChars),
				Args:         clipArgs(te.Args, maxTraceTextChars),
				Result:       clipUTF8(te.Result, maxTraceTextChars),
				InputTokens:  te.InputTokens,
				OutputTokens: te.OutputTokens,
			})
			if snap.Harness == "" && te.Harness != "" {
				snap.Harness = te.Harness
			}
			if snap.Model == "" && te.Model != "" {
				snap.Model = te.Model
			}
		}

		sCmds := make([]SnapshotCommand, 0, len(cmds))
		for _, c := range cmds {
			sCmds = append(sCmds, SnapshotCommand{
				Seq:        c.Seq,
				BranchID:   c.BranchID,
				Command:    clipUTF8(c.Command, maxCommandChars),
				Cwd:        c.Cwd,
				Shell:      c.Shell,
				ExitCode:   c.ExitCode,
				StartedAt:  c.StartedAt,
				DurationMS: c.DurationMS,
				Note:       c.Note,
			})
		}

		var sFrames []SnapshotFrame
		if hasMan && len(man.Frames) > 0 {
			sFrames = make([]SnapshotFrame, 0, len(man.Frames))
			for idx, f := range man.Frames {
				artKind := ""
				artName := ""
				if f.Artifact != nil {
					artKind = f.Artifact.Kind
					artName = f.Artifact.Name
				}
				sFrames = append(sFrames, SnapshotFrame{
					Seq:          f.Seq,
					BranchID:     f.Branch,
					Ts:           f.Ts,
					Trigger:      f.Trigger,
					X:            f.X,
					Y:            f.Y,
					KeyCategory:  f.KeyCategory,
					App:          f.App,
					WindowTitle:  f.WindowTitle,
					URL:          f.URL,
					Description:  f.Description,
					Title:        artName,
					ArtifactKind: artKind,
					ArtifactName: artName,
				})
				if artKind == "" {
					snap.ScreenshotCount++
				}
				thumbPath := fmt.Sprintf("/runs/%s/thumb/%d", rm.ID, f.Seq)
				fullPath := fmt.Sprintf("/runs/%s/frames/%d", rm.ID, f.Seq)
				if rm.ShareID != "" {
					thumbPath = fmt.Sprintf("/s/%s/thumb/%d", rm.ShareID, f.Seq)
					fullPath = fmt.Sprintf("/s/%s/frames/%d", rm.ShareID, f.Seq)
				}
				if f.Branch != "" {
					thumbPath += "?branch=" + f.Branch
					fullPath += "?branch=" + f.Branch
				}
				prio := 1
				if idx == 0 || idx == len(man.Frames)-1 {
					prio = 3 // First & final visual state of a run are high-signal before/after frames!
				} else if f.Description != "" || f.URL != "" {
					prio = 2
				}
				var tsUnix int64
				if t, ok := contract.ParseStepTime(f.Ts); ok {
					tsUnix = t.UnixNano()
				}
				caption := strings.TrimSpace(f.Description)
				if caption == "" {
					caption = strings.TrimSpace(artName)
				}
				if caption == "" {
					caption = strings.TrimSpace(f.WindowTitle)
				}
				kfCands = append(kfCands, keyframeCand{
					priority: prio,
					tsUnix:   tsUnix,
					kf: SnapshotKeyframe{
						RunID:     rm.ID,
						ShareID:   rm.ShareID,
						BranchID:  f.Branch,
						Seq:       f.Seq,
						Timestamp: f.Ts,
						Trigger:   f.Trigger,
						X:         f.X,
						Y:         f.Y,
						ScreenW:   rm.ScreenW,
						ScreenH:   rm.ScreenH,
						Caption:   caption,
						App:       f.App,
						Window:    f.WindowTitle,
						URL:       f.URL,
						ThumbPath: thumbPath,
						FullPath:  fullPath,
					},
				})
			}
		} else if rm.ScreenshotCount > 0 {
			snap.ScreenshotCount += rm.ScreenshotCount
		}

		snap.StepCount += len(sTraces) + len(sCmds) + len(sFrames)

		var sComments []SnapshotComment
		if objs != nil {
			if anns, aerr := objs.ListAnnotations(ctx, rm.ID); aerr == nil {
				sComments = extractSnapshotComments(anns)
			}
		}

		var runDurMS int64
		if t0, ok0 := contract.ParseStepTime(rm.CreatedAt); ok0 {
			if t1, ok1 := contract.ParseStepTime(rm.FinalizedAt); ok1 && t1.After(t0) {
				runDurMS = t1.Sub(t0).Milliseconds()
			}
		}

		snapRuns = append(snapRuns, SnapshotRun{
			RunID:           rm.ID,
			ShareID:         rm.ShareID,
			Name:            rm.Name,
			ScreenW:         rm.ScreenW,
			ScreenH:         rm.ScreenH,
			IsBackground:    rm.IsBackground,
			BackgroundKind:  rm.BackgroundKind,
			AgentName:       rm.AgentName,
			AgentRole:       rm.AgentRole,
			Harness:         rm.Harness,
			Model:           rm.Model,
			GitRepo:         rm.GitRepo,
			GitBranch:       rm.GitBranch,
			Workspace:       rm.Workspace,
			CreatedAt:       rm.CreatedAt,
			FinalizedAt:     rm.FinalizedAt,
			DurationMS:      runDurMS,
			Outcome:         rm.Outcome,
			OutcomeDetail:   rm.OutcomeDetail,
			Killed:          rm.Killed,
			InputTokens:     rm.InputTokens,
			OutputTokens:    rm.OutputTokens,
			CacheReadTokens: rm.CacheReadTokens,
			TotalTokens:     rm.TotalTokens,
			Prompt:          clipUTF8(rm.Prompt, maxTraceTextChars),
			Traces:          sTraces,
			Commands:        sCmds,
			Frames:          sFrames,
			Comments:        sComments,
		})
	}
	snap.Runs = snapRuns
	RedactSnapshot(&snap)

	if snap.Title == "" {
		for _, r := range snapRuns {
			if !r.IsBackground && strings.TrimSpace(r.Name) != "" {
				snap.Title = r.Name
				break
			}
		}
		if snap.Title == "" {
			snap.Title = targetSessionID
		}
	}
	if !minStart.IsZero() {
		snap.CreatedAt = minStart.UTC().Format(time.RFC3339)
	} else {
		snap.CreatedAt = runs[0].CreatedAt
	}
	if !maxEnd.IsZero() {
		snap.CompletedAt = maxEnd.UTC().Format(time.RFC3339)
		if !minStart.IsZero() && maxEnd.After(minStart) {
			snap.DurationMS = maxEnd.Sub(minStart).Milliseconds()
		}
	} else {
		snap.CompletedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if lastFinUnix == 0 {
		lastFinUnix = time.Now().UTC().Unix()
	}

	// Pick up to maxKeyframesPerSession evenly across priority & timeline, embedding base64 JPEG thumbnails.
	if len(kfCands) > 0 {
		sort.SliceStable(kfCands, func(i, j int) bool {
			if kfCands[i].priority != kfCands[j].priority {
				return kfCands[i].priority > kfCands[j].priority
			}
			return kfCands[i].tsUnix < kfCands[j].tsUnix
		})
		if len(kfCands) > maxKeyframesPerSession {
			kfCands = kfCands[:maxKeyframesPerSession]
		}
		sort.SliceStable(kfCands, func(i, j int) bool {
			return kfCands[i].tsUnix < kfCands[j].tsUnix
		})
		keyframes := make([]SnapshotKeyframe, 0, len(kfCands))
		for _, c := range kfCands {
			if err := ctx.Err(); err != nil {
				return SessionSnapshotV1{}, tenant.SessionPublication{}, err
			}
			kf := c.kf
			if objs != nil {
				if raw, terr := objs.ReadThumbJPEG(ctx, kf.RunID, kf.BranchID, kf.Seq); terr == nil && len(raw) > 0 && len(raw) <= maxKeyframeRawBytes {
					kf.JPEGBase64 = base64.StdEncoding.EncodeToString(raw)
				}
			}
			keyframes = append(keyframes, kf)
		}
		snap.Keyframes = keyframes
	}

	pub := tenant.SessionPublication{
		OrgID:             targetOrgID,
		SessionID:         targetSessionID,
		RunCount:          len(runs),
		LatestRunID:       latestRunID,
		LastFinalizedUnix: lastFinUnix,
	}
	return snap, pub, nil
}

func extractSnapshotComments(anns map[string][]byte) []SnapshotComment {
	var out []SnapshotComment
	if len(anns) == 0 {
		return nil
	}
	keys := make([]string, 0, len(anns))
	for k := range anns {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var parsed struct {
			Comment string `json:"comment"`
			Notes   []struct {
				Author    string `json:"author"`
				Text      string `json:"text"`
				CreatedAt string `json:"created_at"`
			} `json:"notes"`
			Comments []struct {
				Author string `json:"author"`
				Body   string `json:"body"`
				Text   string `json:"text"`
				At     string `json:"created_at"`
			} `json:"comments"`
		}
		if err := json.Unmarshal(anns[k], &parsed); err != nil {
			continue
		}
		if strings.TrimSpace(parsed.Comment) != "" {
			out = append(out, SnapshotComment{Target: k, Body: strings.TrimSpace(parsed.Comment)})
		}
		for _, pin := range parsed.Notes {
			if strings.TrimSpace(pin.Text) != "" {
				out = append(out, SnapshotComment{Target: k, Author: pin.Author, Body: pin.Text, At: pin.CreatedAt})
			}
		}
		for _, cm := range parsed.Comments {
			txt := strings.TrimSpace(cm.Body)
			if txt == "" {
				txt = strings.TrimSpace(cm.Text)
			}
			if txt != "" {
				out = append(out, SnapshotComment{Target: k, Author: cm.Author, Body: txt, At: cm.At})
			}
		}
	}
	return out
}

// StoreSnapshotEnvelope persists SessionSnapshotV1 into object storage as a claim-check blob
// whenever objs is configured so Temporal workflow histories carry only a compact pointer.
func StoreSnapshotEnvelope(ctx context.Context, snap SessionSnapshotV1, objs ObjectReader, now time.Time) (SessionEnvelope, error) {
	fullJSON, err := json.Marshal(snap)
	if err != nil {
		return SessionEnvelope{}, err
	}
	env := SessionEnvelope{
		OrgID:           snap.OrgID,
		SessionID:       snap.SessionID,
		SessionRevision: snap.SessionRevision,
		TriggerSource:   snap.TriggerSource,
		TargetPlugin:    snap.TargetPlugin,
		AnalysisDepth:   snap.AnalysisDepth,
		Published:       true,
	}
	if objs != nil {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		key := fmt.Sprintf(
			"marketplace-sessions/%s/%s-r%d-%d.json",
			sanitizeObjectSegment(snap.OrgID),
			sanitizeObjectSegment(snap.SessionID),
			snap.SessionRevision,
			now.UTC().UnixNano(),
		)
		if perr := objs.PutOverflow(ctx, key, fullJSON); perr == nil {
			env.SnapshotKey = key
			return env, nil
		}
	}
	env.InlinePayload = fullJSON
	return env, nil
}

// HydrateEnvelope loads SessionSnapshotV1 from a Temporal SessionEnvelope's GCS claim-check key
// (falling back to InlinePayload in standalone unit tests without an ObjectReader).
func HydrateEnvelope(ctx context.Context, env SessionEnvelope, objs ObjectReader) (SessionSnapshotV1, error) {
	var snap SessionSnapshotV1
	if env.SnapshotKey != "" && objs != nil {
		raw, err := objs.GetOverflow(ctx, env.SnapshotKey)
		if err != nil {
			return SessionSnapshotV1{}, err
		}
		if err := json.Unmarshal(raw, &snap); err != nil {
			return SessionSnapshotV1{}, err
		}
	} else if len(env.InlinePayload) > 0 {
		var err error
		snap, err = HydrateSnapshot(ctx, env.InlinePayload, objs)
		if err != nil {
			return SessionSnapshotV1{}, err
		}
	} else {
		return SessionSnapshotV1{}, fmt.Errorf("empty session envelope for %s/%s", env.OrgID, env.SessionID)
	}
	if env.SessionID != "" && snap.SessionID == "" {
		snap.SessionID = env.SessionID
	}
	if env.OrgID != "" && snap.OrgID == "" {
		snap.OrgID = env.OrgID
	}
	if env.TriggerSource != "" {
		snap.TriggerSource = env.TriggerSource
	}
	if env.TargetPlugin != "" {
		snap.TargetPlugin = env.TargetPlugin
	}
	if env.AnalysisDepth != "" {
		snap.AnalysisDepth = env.AnalysisDepth
	}
	if env.SessionRevision > snap.SessionRevision {
		snap.SessionRevision = env.SessionRevision
	}
	if snap.SessionRevision < 1 {
		snap.SessionRevision = 1
	}
	return snap, nil
}

// HydrateSnapshot resolves claim-check overflow transparently when a serialized snapshot
// references OverflowObjectKey in object storage.
func HydrateSnapshot(ctx context.Context, raw []byte, objs ObjectReader) (SessionSnapshotV1, error) {
	var snap SessionSnapshotV1
	if err := json.Unmarshal(raw, &snap); err != nil {
		return SessionSnapshotV1{}, err
	}
	if snap.OverflowObjectKey != "" && len(snap.Runs) == 0 && objs != nil {
		fullBytes, err := objs.GetOverflow(ctx, snap.OverflowObjectKey)
		if err != nil {
			return snap, err
		}
		var full SessionSnapshotV1
		if err := json.Unmarshal(fullBytes, &full); err != nil {
			return snap, err
		}
		RedactSnapshot(&full)
		return full, nil
	}
	RedactSnapshot(&snap)
	return snap, nil
}

func sanitizeObjectSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 96 {
		out = out[:96]
	}
	if out == "" {
		return "session"
	}
	return out
}

func clipArgs(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxChars {
		return s
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(s), &obj); err != nil || obj == nil {
		return clipUTF8(s, maxChars)
	}
	for budget := maxChars; budget >= 64; budget = budget * 2 / 3 {
		clipped := clipJSONValue(obj, budget).(map[string]any)
		clipped["_truncated"] = true
		raw, err := json.Marshal(clipped)
		if err == nil && len([]rune(string(raw))) <= maxChars+256 {
			return string(raw)
		}
	}
	return clipUTF8(s, maxChars)
}

func clipJSONValue(v any, budget int) any {
	switch t := v.(type) {
	case string:
		r := []rune(t)
		if len(r) > budget {
			return string(r[:budget]) + " …[truncated]"
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = clipJSONValue(vv, budget)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			out[i] = clipJSONValue(vv, budget)
		}
		return out
	default:
		return v
	}
}

// RedactSnapshot masks high-confidence live credentials across all snapshot
// fields (preserving JSON validity in Args and leaving Go/TS code identifiers
// and test fixtures intact), while recording exact credential kinds and sources
// in snap.Redactions / snap.RedactionSources so security plugins still flag them.
func RedactSnapshot(snap *SessionSnapshotV1) {
	if snap == nil {
		return
	}
	counts := map[string]int{}
	var sources []string
	seenSrc := map[string]bool{}
	record := func(hits []reviewkit.Hit, src string) []string {
		if len(hits) == 0 {
			return nil
		}
		seenKind := map[string]bool{}
		var kinds []string
		for _, h := range hits {
			counts[h.Kind]++
			if !seenKind[h.Kind] {
				seenKind[h.Kind] = true
				kinds = append(kinds, h.Kind)
			}
			if reviewkit.IsCredentialKind(h.Kind) && src != "" {
				entry := fmt.Sprintf("%s (%s)", reviewkit.HumanKindLabel(h.Kind), src)
				if !seenSrc[entry] && len(sources) < 20 {
					seenSrc[entry] = true
					sources = append(sources, entry)
				}
			}
		}
		return kinds
	}
	merge := func(a, b []string) []string {
		for _, k := range b {
			dup := false
			for _, x := range a {
				if x == k {
					dup = true
					break
				}
			}
			if !dup {
				a = append(a, k)
			}
		}
		return a
	}

	var h []reviewkit.Hit
	snap.Title, h = reviewkit.RedactSecrets(snap.Title)
	record(h, "session title")
	for ri := range snap.Runs {
		run := &snap.Runs[ri]
		runLabel := fmt.Sprintf("run #%d", ri+1)
		run.Name, h = reviewkit.RedactSecrets(run.Name)
		record(h, runLabel+" title")
		run.OutcomeDetail, h = reviewkit.RedactSecrets(run.OutcomeDetail)
		record(h, runLabel+" outcome")
		run.Prompt, h = reviewkit.RedactSecrets(run.Prompt)
		run.PromptRedacted = merge(run.PromptRedacted, record(h, runLabel+" prompt"))
		for ti := range run.Traces {
			tr := &run.Traces[ti]
			src := fmt.Sprintf("%s trace %s", runLabel, nonEmpty(tr.ToolName, tr.Kind))
			var kinds []string
			tr.Text, h = reviewkit.RedactSecrets(tr.Text)
			kinds = merge(kinds, record(h, src))
			tr.Args, h = reviewkit.RedactJSONSecrets(tr.Args)
			kinds = merge(kinds, record(h, src))
			tr.Result, h = reviewkit.RedactSecrets(tr.Result)
			kinds = merge(kinds, record(h, src))
			tr.Redacted = merge(tr.Redacted, kinds)
		}
		for ci := range run.Commands {
			c := &run.Commands[ci]
			src := fmt.Sprintf("%s command #%d", runLabel, c.Seq)
			c.Command, h = reviewkit.RedactSecrets(c.Command)
			c.Redacted = merge(c.Redacted, record(h, src))
			c.Note, h = reviewkit.RedactSecrets(c.Note)
			c.Redacted = merge(c.Redacted, record(h, src))
		}
		for ci := range run.Comments {
			run.Comments[ci].Body, h = reviewkit.RedactSecrets(run.Comments[ci].Body)
			record(h, runLabel+" comment")
		}
	}
	if len(counts) > 0 {
		if snap.Redactions == nil {
			snap.Redactions = map[string]int{}
		}
		for k, n := range counts {
			snap.Redactions[k] += n
		}
	}
	for _, entry := range sources {
		dup := false
		for _, ex := range snap.RedactionSources {
			if ex == entry {
				dup = true
				break
			}
		}
		if !dup {
			snap.RedactionSources = append(snap.RedactionSources, entry)
		}
	}
}
