package api

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/mcp"
	"github.com/23Step/23step/server/internal/preview"
	"github.com/23Step/23step/server/internal/tenant"
)

type blobFrames struct{ s *Server }

func (b blobFrames) Manifest(ctx context.Context, id string) (contract.Manifest, error) {
	return b.s.manifest(ctx, id)
}

func (b blobFrames) Annotation(ctx context.Context, id string, seq int) (contract.Annotation, error) {
	ann, ok, err := b.s.readAnnotation(ctx, id, seq)
	if err != nil || !ok {
		return contract.Annotation{Seq: seq, Strokes: []contract.Stroke{}, Notes: []contract.Pin{}}, err
	}
	return ann, nil
}

func (b blobFrames) Comments(ctx context.Context, id string) ([]contract.Comment, error) {
	thread, err := b.s.readThread(ctx, id)
	if err != nil {
		return nil, err
	}
	return thread.Comments, nil
}

func (b blobFrames) Image(ctx context.Context, id, branch string, seq int) ([]byte, error) {
	rc, err := b.s.openFrameResolved(ctx, id, branch, seq)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	buf, err := io.ReadAll(io.LimitReader(rc, mcp.MaxImageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(buf) > mcp.MaxImageBytes {
		return nil, io.ErrUnexpectedEOF
	}
	return buf, nil
}

func (s *Server) mcpHandler() http.Handler {
	return (&mcp.Server{
		DB:           s.accounts,
		Frames:       blobFrames{s: s},
		Plans:        s.plans,
		Memory:       s.mcpMemoryProvider(),
		PublicURL:    s.publicBase,
		AppURL:       s.appURL,
		OAuthIssuer:  s.oauthIssuer(),
		AllowedHosts: s.allowedHosts,
		SignMedia: func(p tenant.Principal, runID, branch string, seq int) (string, error) {
			return s.signMedia(p, runID, branch, seq)
		},
		ReapStale: func(ctx context.Context, orgID, runID string) {
			now := time.Now().UTC()
			if runID != "" {
				s.maybeReapSingleRun(ctx, orgID, runID, now)
				return
			}
			s.reapStaleOrgRuns(ctx, orgID, now)
		},
		Preview: func(ctx context.Context, runID string) (mcp.StepPreview, error) {
			res, err := s.ensurePreview(ctx, runID)
			if err != nil {
				return mcp.StepPreview{}, err
			}
			return mcp.StepPreview{MIME: res.MIME, Bytes: res.Image, Seqs: res.Seqs, DurationMS: res.DurationMS, Entries: len(res.Seqs)}, nil
		},
		Sheet: func(ctx context.Context, runID string, n int) (mcp.StepSheet, error) {
			cells, err := s.runSheetCells(ctx, runID)
			if err != nil {
				return mcp.StepSheet{}, err
			}
			body, mime, slice, err := s.ensureSheet(ctx, runID, cells, n, preview.SheetW)
			if err != nil {
				if err == errNotFound {
					return mcp.StepSheet{}, tenant.ErrNotFound
				}
				return mcp.StepSheet{}, err
			}
			seqs := make([]int, 0, len(slice))
			kinds := make([]string, 0, len(slice))
			labels := make([]string, 0, len(slice))
			for _, c := range slice {
				seqs = append(seqs, c.Seq)
				kinds = append(kinds, c.Kind)
				labels = append(labels, c.Title)
			}
			return mcp.StepSheet{MIME: mime, Bytes: body, Seqs: seqs, Kinds: kinds, Labels: labels}, nil
		},
		NotifyRunUpdated: func(orgID, runID string) {
			s.invalidateRunCache(runID)
			s.notifyLive(orgID, "run_updated", runID)
		},
		NotifyPluginUpdated: func(orgID, pluginID, targetID string) {
			s.notifyLive(orgID, pluginID+"_updated", targetID)
		},
		NotifyUserQuestion: func(orgID, kind, runID string) {
			s.notifyLive(orgID, kind, runID)
		},
		SubscribeUserQuestion: func(orgID, questionID string) (<-chan struct{}, func()) {
			if s.live == nil || orgID == "" {
				return nil, func() {}
			}
			rawCh, unsub := s.live.subscribe(orgID)
			out := make(chan struct{}, 4)
			done := make(chan struct{})
			go func() {
				for {
					select {
					case <-done:
						return
					case sig := <-rawCh:
						if sig.Kind != "user_question_answered" {
							continue
						}
						if sig.TargetID != "" && questionID != "" && sig.TargetID != questionID {
							continue
						}
						select {
						case out <- struct{}{}:
						default:
						}
					}
				}
			}()
			return out, func() {
				unsub()
				close(done)
			}
		},
		LiveNotifyHealthy: func() bool {
			if s.accounts == nil || !s.accounts.IsPostgres() {
				return true
			}
			return s.live != nil && s.live.pgHealthy.Load()
		},
		MaxAskWaitSeconds: s.maxAskWaitSeconds,
		RecordRunEstimate: func(orgID, runID string, pct, estSteps, estSecs int) {
			if s.live == nil {
				return
			}
			curWork := 0
			if run, err := s.accounts.GetRun(context.Background(), tenant.Principal{OrgID: orgID, Session: true}, runID); err == nil {
				curWork = (run.EventCount+1)/2 + run.CommandCount + run.FrameCount
			}
			s.live.setRunEstimate(runID, pct, estSteps, estSecs, curWork)
		},
	}).Handler()
}
