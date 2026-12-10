package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/prpreview"
	"github.com/23Step/23step/server/internal/tenant"
)

var (
	replayBadgeSVGBytes = []byte(lastlook.RenderReplayBadgeSVG())
	replayBadgeSVGETag  = func() string {
		sum := sha256.Sum256(replayBadgeSVGBytes)
		return `"` + hex.EncodeToString(sum[:8]) + `"`
	}()
)

// pluginBadgeSVG returns an unauthenticated HTTP handler serving live 24px SVG
// status/score pills for GET /<short>/{id}/badge.svg and
// GET /app/marketplace/<plugin>/{id}/badge.svg across all 11 session plugins.
// Responses contain only generic plugin names, numeric scores/counts, and status
// labels (never filenames, prompts, repo names, or PII) with no-cache + ETag
// headers so GitHub/GitLab image proxies always display fresh results.
func (s *Server) pluginBadgeSVG(pluginID string) http.HandlerFunc {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" || len(id) > 128 || s.accounts == nil {
			http.NotFound(w, r)
			return
		}
		meta, err := s.accounts.GetPluginBadgeMeta(r.Context(), pid, id)
		if err != nil {
			if errors.Is(err, tenant.ErrNotFound) {
				http.NotFound(w, r)
				return
			}
			s.fail(w, err)
			return
		}

		in := lastlook.PluginBadgeInput{
			PluginID:       pid,
			Status:         meta.Status,
			Verdict:        meta.Verdict,
			Score:          meta.Score,
			ScoreSet:       meta.ScoreSet,
			PrimaryCount:   meta.PrimaryCount,
			SecondaryCount: meta.SecondaryCount,
			TertiaryCount:  meta.TertiaryCount,
		}
		if !meta.FoundDoc {
			in.Status = tenant.LastLookStatusQueued
			if meta.OrgID != "" {
				now := time.Now().UTC()
				sub, serr := s.accounts.GetPluginSubscription(r.Context(), meta.OrgID, pid)
				if serr != nil || !sub.Active(now) || !sub.Enabled {
					in.Status = "paused"
				} else if exhausted, _, _, _, cerr := s.accounts.CheckOrgAICreditsForDepth(r.Context(), meta.OrgID, pid, sub.EffectiveAnalysisDepth(), now); cerr == nil && exhausted {
					in.Status = "out_of_credits"
				} else if strings.EqualFold(sub.EffectiveTriggerMode(now), tenant.TriggerModeOnDemand) {
					in.Status = "on_demand"
				}
			}
		} else if meta.Status == tenant.LastLookStatusFailed && isAICreditLimitError(meta.ErrorMessage) {
			in.Status = "out_of_credits"
		} else if pid == tenant.PluginLastLook && (in.Status == tenant.LastLookStatusQueued || in.Status == tenant.LastLookStatusProcessing) && meta.OrgID != "" && meta.SessionID != "" {
			now := time.Now().UTC()
			timeout := s.effectiveLastLookStaleTimeout()
			if meta.UpdatedUnix <= 0 || now.Sub(time.Unix(0, meta.UpdatedUnix).UTC()) >= timeout {
				staleBefore := now.Add(-timeout).UnixNano()
				if updated, merr := s.accounts.MarkStaleLastLookFailed(r.Context(), meta.OrgID, meta.SessionID, staleBefore, lastlookStalePendingReason); merr == nil && updated {
					log.Printf("lastlook badge marked stale %s doc failed (org=%s session=%s)", in.Status, meta.OrgID, meta.SessionID)
					s.notifyLive(meta.OrgID, "lastlook_failed", meta.SessionID)
					in.Status = tenant.LastLookStatusFailed
					meta.UpdatedUnix = now.UnixNano()
				}
			}
		} else if pid == tenant.PluginPolygraph && (in.Status == tenant.PolygraphStatusQueued || in.Status == tenant.PolygraphStatusProcessing) && meta.OrgID != "" && meta.SessionID != "" && meta.UpdatedUnix > 0 {
			cutoff := time.Now().UTC().Add(-polygraphStalePendingAfter).UnixNano()
			if meta.UpdatedUnix <= cutoff {
				if updated, merr := s.accounts.MarkStalePolygraphFailed(r.Context(), meta.OrgID, meta.SessionID, cutoff, "Polygraph audit timed out."); merr == nil && updated {
					in.Status = tenant.PolygraphStatusFailed
					meta.UpdatedUnix = time.Now().UTC().UnixNano()
				}
			}
		}
		if pid == tenant.PluginLastLook && meta.FoundDoc && meta.Status == tenant.LastLookStatusReady && strings.TrimSpace(meta.SectionsJSON) != "" {
			var sc lastlook.StructuredLastLook
			if json.Unmarshal([]byte(meta.SectionsJSON), &sc) == nil {
				if sc.Score > 0 {
					in.Score = sc.Score
					in.ScoreSet = true
				}
				mustReadCount := 0
				for _, item := range sc.DiffTriage {
					if item.Tier == lastlook.TierMustRead {
						mustReadCount++
					}
				}
				riskCount := 0
				findings := sc.WhatLastLookCaught
				if len(findings) == 0 {
					findings = sc.WhatsTheLastLook
				}
				for _, f := range findings {
					if !strings.EqualFold(strings.TrimSpace(f.Severity), "verified") {
						riskCount++
					}
				}
				in.PrimaryCount = mustReadCount
				in.SecondaryCount = riskCount
			}
		}

		etag := fmt.Sprintf(`"%s:%s:%s:%d:%t:%d:%d:%d:%d:%d"`,
			in.Status, pid, in.Verdict, in.Score, in.ScoreSet,
			in.PrimaryCount, in.SecondaryCount, in.TertiaryCount,
			meta.SessionRevision, meta.UpdatedUnix,
		)
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate, max-age=0")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")
		w.Header().Set("ETag", etag)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		svg := lastlook.RenderPluginBadgeSVG(in)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(svg))
	}
}

// replayBadgeSVG serves GET /badge/replay.svg, the static 24px companion pill
// paired with live plugin status badges in PR Sync footers.
func (s *Server) replayBadgeSVG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("ETag", replayBadgeSVGETag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == replayBadgeSVGETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(replayBadgeSVGBytes)
}

// pluginPreviewSVG returns an unauthenticated HTTP handler serving rich,
// plugin-specific PR preview SVG cards for GET /<short>/{id}/preview.svg and
// GET /app/marketplace/<plugin>/{id}/preview.svg across all 12 session plugins.
// Cards auto-update live with no-cache + ETag headers and enforce the org's
// PR Sync privacy setting (PreviewHidePaths) plus secret/email redaction.
func (s *Server) pluginPreviewSVG(pluginID string) http.HandlerFunc {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" || len(id) > 128 || s.accounts == nil {
			http.NotFound(w, r)
			return
		}
		meta, err := s.accounts.GetPluginPreviewMeta(r.Context(), pid, id)
		if err != nil {
			if errors.Is(err, tenant.ErrNotFound) {
				http.NotFound(w, r)
				return
			}
			s.fail(w, err)
			return
		}

		in := prpreview.PluginInput{
			PluginID:        pid,
			Status:          meta.Status,
			Title:           meta.Title,
			Subtitle:        meta.Subtitle,
			Verdict:         meta.Verdict,
			Score:           meta.Score,
			ScoreSet:        meta.ScoreSet,
			RunCount:        meta.RunCount,
			StepCount:       meta.StepCount,
			ScreenshotCount: meta.ScreenshotCount,
			PrimaryCount:    meta.PrimaryCount,
			SecondaryCount:  meta.SecondaryCount,
			TertiaryCount:   meta.TertiaryCount,
			ExtraCount:      meta.ExtraCount,
			Summary:         meta.Summary,
			SectionsJSON:    meta.SectionsJSON,
		}

		now := time.Now().UTC()
		if !meta.FoundDoc {
			in.Status = tenant.LastLookStatusQueued
			if meta.OrgID != "" {
				sub, serr := s.accounts.GetPluginSubscription(r.Context(), meta.OrgID, pid)
				if serr != nil || !sub.Active(now) || !sub.Enabled {
					in.Status = "paused"
				} else if exhausted, _, _, _, cerr := s.accounts.CheckOrgAICreditsForDepth(r.Context(), meta.OrgID, pid, sub.EffectiveAnalysisDepth(), now); cerr == nil && exhausted {
					in.Status = "out_of_credits"
				} else if strings.EqualFold(sub.EffectiveTriggerMode(now), tenant.TriggerModeOnDemand) {
					in.Status = "on_demand"
				}
			}
		} else if strings.EqualFold(meta.Status, tenant.LastLookStatusFailed) && isAICreditLimitError(meta.ErrorMessage) {
			in.Status = "out_of_credits"
		} else if pid == tenant.PluginLastLook && (in.Status == tenant.LastLookStatusQueued || in.Status == tenant.LastLookStatusProcessing) && meta.OrgID != "" && meta.SessionID != "" {
			timeout := s.effectiveLastLookStaleTimeout()
			if meta.UpdatedUnix <= 0 || now.Sub(time.Unix(0, meta.UpdatedUnix).UTC()) >= timeout {
				staleBefore := now.Add(-timeout).UnixNano()
				if updated, merr := s.accounts.MarkStaleLastLookFailed(r.Context(), meta.OrgID, meta.SessionID, staleBefore, lastlookStalePendingReason); merr == nil && updated {
					s.notifyLive(meta.OrgID, "lastlook_failed", meta.SessionID)
					in.Status = tenant.LastLookStatusFailed
					meta.UpdatedUnix = now.UnixNano()
				}
			}
		} else if pid == tenant.PluginPolygraph && (in.Status == tenant.PolygraphStatusQueued || in.Status == tenant.PolygraphStatusProcessing) && meta.OrgID != "" && meta.SessionID != "" && meta.UpdatedUnix > 0 {
			cutoff := now.Add(-polygraphStalePendingAfter).UnixNano()
			if meta.UpdatedUnix <= cutoff {
				if updated, merr := s.accounts.MarkStalePolygraphFailed(r.Context(), meta.OrgID, meta.SessionID, cutoff, "Polygraph audit timed out."); merr == nil && updated {
					in.Status = tenant.PolygraphStatusFailed
					meta.UpdatedUnix = now.UnixNano()
				}
			}
		}

		hidePaths := false
		if meta.OrgID != "" {
			if prSub, perr := s.accounts.GetPluginSubscription(r.Context(), meta.OrgID, tenant.PluginPRSync); perr == nil {
				hidePaths = tenant.ParsePRSyncConfig(prSub.ConfigJSON).PreviewHidePaths
			}
		}
		if q := strings.TrimSpace(r.URL.Query().Get("hide_paths")); q == "1" || strings.EqualFold(q, "true") {
			hidePaths = true
		}

		secHash := sha256.Sum256([]byte(meta.SectionsJSON + "|" + meta.Title + "|" + meta.Summary))
		etag := fmt.Sprintf(`"pv:%s:%s:%s:%d:%t:%d:%d:%d:%t:%d:%d:%s"`,
			in.Status, pid, in.Verdict, in.Score, in.ScoreSet,
			in.PrimaryCount, in.SecondaryCount, in.TertiaryCount,
			hidePaths, meta.SessionRevision, meta.UpdatedUnix,
			hex.EncodeToString(secHash[:6]),
		)
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate, max-age=0")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")
		w.Header().Set("ETag", etag)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		svg := prpreview.RenderPluginPreviewSVG(in, prpreview.Options{HidePaths: hidePaths})
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(svg))
	}
}

// codeStampRequiresPaidPlan reports whether this server edition gates CodeStamp
// behind a paid Cloud plan (Pro, Team, or Enterprise). Self-hosted OSS (AGPL-3.0)
// and self-hosted Enterprise keep direct CodeStamp PR badges available for
// authenticated accounts.
func (s *Server) codeStampRequiresPaidPlan() bool {
	return s != nil && strings.EqualFold(strings.TrimSpace(s.edition), "cloud")
}

// codeStampAllowedForOrg reports whether orgID is allowed to enable, configure,
// and stamp new CodeStamp badges/links on this server.
func (s *Server) codeStampAllowedForOrg(ctx context.Context, orgID string) bool {
	if !s.codeStampRequiresPaidPlan() {
		return true
	}
	if s == nil || s.accounts == nil || strings.TrimSpace(orgID) == "" {
		return false
	}
	org, err := s.accounts.Org(ctx, orgID)
	if err != nil {
		return false
	}
	return org.Paid()
}

// stepCodeStampSVG serves GET /s/{id}/codestamp.svg, the single unified live
// CodeStamp SVG card for a shared step. GitHub/GitLab image proxies can fetch
// the SVG without cookies; clicking through to `/s/{id}` requires signing in
// with a 23step account to view the replay or run plugins.
func (s *Server) stepCodeStampSVG(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 128 || !contract.ValidShareID(id) || s.accounts == nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	share, err := s.shareByID(ctx, id)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	share = s.effectiveShare(ctx, share)
	sourceOrgID := s.resolveSourceOrgForRun(ctx, share.RunID)
	if sourceOrgID == "" {
		http.NotFound(w, r)
		return
	}
	// On 23step Cloud, CodeStamp requires a paid plan (Pro, Team, or Enterprise).
	// Historical already-stamped shares keep rendering their existing PR SVGs
	// even if the org later downgrades so merged PRs never show broken images,
	// while new unstamped shares on Free Cloud return 402 Payment Required.
	if s.codeStampRequiresPaidPlan() && !s.codeStampAllowedForOrg(ctx, sourceOrgID) && !share.CodeStamp {
		writeErr(w, http.StatusPaymentRequired, "CodeStamp requires a paid 23step Cloud plan (Pro, Team, or Enterprise)")
		return
	}
	if !share.CodeStamp {
		share.CodeStamp = true
		_ = s.saveShare(ctx, share)
	}
	readP := tenant.Principal{OrgID: sourceOrgID, Scopes: map[string]bool{tenant.ScopeRead: true}}
	runMeta, err := s.accounts.GetRun(ctx, readP, share.RunID)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}

	now := time.Now().UTC()
	cfg := tenant.DefaultPRSyncConfig()
	if prSub, perr := s.accounts.GetPluginSubscription(ctx, sourceOrgID, tenant.PluginPRSync); perr == nil {
		cfg = tenant.ParsePRSyncConfig(prSub.ConfigJSON)
	}
	hidePaths := cfg.PreviewHidePaths
	if q := strings.TrimSpace(r.URL.Query().Get("hide_paths")); q == "1" || strings.EqualFold(q, "true") {
		hidePaths = true
	}
	compactOnly := !cfg.IncludePRPreviews
	if q := strings.TrimSpace(r.URL.Query().Get("compact")); q == "1" || strings.EqualFold(q, "true") {
		compactOnly = true
	}

	baseSessionID := effectiveLastLookSessionID(runMeta.SessionID, runMeta.ID)
	activeSpecs := s.activePRSyncPlugins(ctx, sourceOrgID, runMeta.OwnerEmail, baseSessionID, cfg, now)

	// Include LastLook automatically if an auto-LastLook / on-demand LastLook doc already
	// exists for this session and LastLook wasn't explicitly disabled in CodeStamp config.
	hasLastLookSpec := false
	for _, sp := range activeSpecs {
		if sp.ID == tenant.PluginLastLook {
			hasLastLookSpec = true
			break
		}
	}
	if !hasLastLookSpec && cfg.IncludeLastLookBadge && baseSessionID != "" {
		if _, foundLastLook, _ := s.accounts.GetPluginPreviewMetaForSession(ctx, sourceOrgID, tenant.PluginLastLook, baseSessionID); foundLastLook {
			if lastlookSpec, ok := tenant.PRSyncPluginByID(tenant.PluginLastLook); ok {
				activeSpecs = append([]tenant.PRSyncPluginSpec{lastlookSpec}, activeSpecs...)
			}
		}
	}

	sessionRuns, _ := s.accounts.AllSessionRunsForOrg(ctx, sourceOrgID, baseSessionID)
	runCount := len(sessionRuns)
	if runCount == 0 {
		runCount = 1
	}
	finalized := runMeta.Finalized
	for _, rm := range sessionRuns {
		if rm.Finalized {
			finalized = true
			break
		}
	}
	if !finalized {
		if man, okMan := (serverObjectReader{srv: s}).ReadManifest(ctx, share.RunID); okMan && man.Finalized {
			finalized = true
		}
	}

	in := prpreview.CodeStampInput{
		StepTitle:    runMeta.Name,
		RunCount:     runCount,
		Finalized:    finalized,
		SourcePublic: strings.EqualFold(strings.TrimSpace(share.Visibility), contract.VisPublic),
		CompactOnly:  compactOnly,
	}

	var etagBuf strings.Builder
	fmt.Fprintf(&etagBuf, "cs:%s:%t:%t:%t:%t:%d:%s", id, finalized, in.SourcePublic, compactOnly, hidePaths, runCount, runMeta.Name)

	var primaryPreview *prpreview.PluginInput
	for _, sp := range activeSpecs {
		meta, found, merr := s.accounts.GetPluginPreviewMetaForSession(ctx, sourceOrgID, sp.ID, baseSessionID)
		if merr != nil {
			continue
		}
		st := meta.Status
		if !found {
			st = tenant.LastLookStatusQueued
			sub, serr := s.accounts.GetPluginSubscription(ctx, sourceOrgID, sp.ID)
			if serr != nil || !sub.Active(now) || !sub.Enabled {
				st = "paused"
			} else if exhausted, _, _, _, cerr := s.accounts.CheckOrgAICreditsForDepth(ctx, sourceOrgID, sp.ID, sub.EffectiveAnalysisDepth(), now); cerr == nil && exhausted {
				st = "out_of_credits"
			} else if strings.EqualFold(sub.EffectiveTriggerMode(now), tenant.TriggerModeOnDemand) {
				st = "on_demand"
			}
		} else if strings.EqualFold(meta.Status, tenant.LastLookStatusFailed) && isAICreditLimitError(meta.ErrorMessage) {
			st = "out_of_credits"
		} else if sp.ID == tenant.PluginLastLook && (st == tenant.LastLookStatusQueued || st == tenant.LastLookStatusProcessing) {
			timeout := s.effectiveLastLookStaleTimeout()
			if meta.UpdatedUnix <= 0 || now.Sub(time.Unix(0, meta.UpdatedUnix).UTC()) >= timeout {
				staleBefore := now.Add(-timeout).UnixNano()
				if updated, smerr := s.accounts.MarkStaleLastLookFailed(ctx, sourceOrgID, baseSessionID, staleBefore, lastlookStalePendingReason); smerr == nil && updated {
					s.notifyLive(sourceOrgID, "lastlook_failed", baseSessionID)
					st = tenant.LastLookStatusFailed
					meta.UpdatedUnix = now.UnixNano()
				}
			}
		} else if sp.ID == tenant.PluginPolygraph && (st == tenant.PolygraphStatusQueued || st == tenant.PolygraphStatusProcessing) && meta.UpdatedUnix > 0 {
			cutoff := now.Add(-polygraphStalePendingAfter).UnixNano()
			if meta.UpdatedUnix <= cutoff {
				if updated, smerr := s.accounts.MarkStalePolygraphFailed(ctx, sourceOrgID, baseSessionID, cutoff, "Polygraph audit timed out."); smerr == nil && updated {
					st = tenant.PolygraphStatusFailed
					meta.UpdatedUnix = now.UnixNano()
				}
			}
		}

		score := meta.Score
		scoreSet := meta.ScoreSet
		primaryCnt := meta.PrimaryCount
		secondaryCnt := meta.SecondaryCount
		tertiaryCnt := meta.TertiaryCount
		if sp.ID == tenant.PluginLastLook && found && st == tenant.LastLookStatusReady && strings.TrimSpace(meta.SectionsJSON) != "" {
			var sc lastlook.StructuredLastLook
			if json.Unmarshal([]byte(meta.SectionsJSON), &sc) == nil {
				if sc.Score > 0 {
					score = sc.Score
					scoreSet = true
				}
				mustRead := 0
				for _, item := range sc.DiffTriage {
					if item.Tier == lastlook.TierMustRead {
						mustRead++
					}
				}
				risks := 0
				findings := sc.WhatLastLookCaught
				if len(findings) == 0 {
					findings = sc.WhatsTheLastLook
				}
				for _, f := range findings {
					if !strings.EqualFold(strings.TrimSpace(f.Severity), "verified") {
						risks++
					}
				}
				primaryCnt = mustRead
				secondaryCnt = risks
			}
		}

		if found && st == tenant.LastLookStatusReady {
			if meta.RunCount > in.RunCount {
				in.RunCount = meta.RunCount
			}
			if meta.StepCount > in.StepCount {
				in.StepCount = meta.StepCount
			}
			if meta.ScreenshotCount > in.ScreenshotCount {
				in.ScreenshotCount = meta.ScreenshotCount
			}
			if primaryPreview == nil || (sp.ID == tenant.PluginLastLook && primaryPreview.PluginID != tenant.PluginLastLook) {
				pv := prpreview.PluginInput{
					PluginID:        sp.ID,
					Status:          st,
					Title:           meta.Title,
					Subtitle:        meta.Subtitle,
					Verdict:         meta.Verdict,
					Score:           score,
					ScoreSet:        scoreSet,
					RunCount:        meta.RunCount,
					StepCount:       meta.StepCount,
					ScreenshotCount: meta.ScreenshotCount,
					PrimaryCount:    primaryCnt,
					SecondaryCount:  secondaryCnt,
					TertiaryCount:   tertiaryCnt,
					ExtraCount:      meta.ExtraCount,
					Summary:         meta.Summary,
					SectionsJSON:    meta.SectionsJSON,
				}
				primaryPreview = &pv
			}
		}

		in.Plugins = append(in.Plugins, prpreview.CodeStampPluginSummary{
			PluginID:       sp.ID,
			Name:           sp.Name,
			Status:         st,
			Verdict:        meta.Verdict,
			Score:          score,
			ScoreSet:       scoreSet,
			PrimaryCount:   primaryCnt,
			SecondaryCount: secondaryCnt,
			TertiaryCount:  tertiaryCnt,
		})
		fmt.Fprintf(&etagBuf, "|%s:%s:%s:%d:%t:%d:%d:%d:%d:%d",
			sp.ID, st, meta.Verdict, score, scoreSet,
			primaryCnt, secondaryCnt, tertiaryCnt, meta.SessionRevision, meta.UpdatedUnix)
	}
	if primaryPreview != nil {
		in.PrimaryPreview = primaryPreview
		etagBuf.WriteString("|prim:")
		etagBuf.WriteString(primaryPreview.PluginID)
		etagBuf.WriteString("|")
		etagBuf.WriteString(primaryPreview.SectionsJSON)
	}

	sum := sha256.Sum256([]byte(etagBuf.String()))
	etag := `"cs:` + hex.EncodeToString(sum[:12]) + `"`
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	svg := prpreview.RenderCodeStampSVG(in, prpreview.Options{HidePaths: hidePaths})
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(svg))
}

// tryLazyQueuePluginLink resolves a reserved deterministic plugin share_id when
// a signed-in org member clicks a PR Sync badge before that plugin has run,
// queues a placeholder document under the reserved share_id, and dispatches
// synthesis on demand so the reviewer lands on a live progress view instead of 404.
func (s *Server) tryLazyQueuePluginLink(ctx context.Context, p tenant.Principal, pluginID, shareID string, now time.Time) (string, string, bool) {
	if s == nil || s.accounts == nil || p.OrgID == "" || shareID == "" {
		return "", "", false
	}
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	link, err := s.accounts.LookupPluginLink(ctx, pid, shareID)
	if err != nil || link.OrgID != p.OrgID || link.SessionID == "" {
		return "", "", false
	}
	sessionID := link.SessionID
	runs, err := s.accounts.AllSessionRunsForOrg(ctx, p.OrgID, sessionID)
	if err != nil || len(runs) == 0 {
		return "", "", false
	}
	canView := false
	for _, rm := range runs {
		if s.accounts.CanViewPromptChain(ctx, p, rm) {
			canView = true
			break
		}
	}
	if !canView {
		return "", "", false
	}
	grouped := tenant.GroupRunsIntoSessions(runs)
	if len(grouped) == 0 {
		return "", "", false
	}
	sg := grouped[0]
	for _, g := range grouped {
		if g.SessionID == sessionID {
			sg = g
			break
		}
	}
	if allowed, _ := s.accounts.IsPluginEnabledForUser(ctx, p.OrgID, pid, sg.OwnerEmail, now); !allowed {
		return "", "", false
	}
	effectiveDepth := tenant.AnalysisDepthStandard
	if sub, serr := s.accounts.GetPluginSubscription(ctx, p.OrgID, pid); serr == nil {
		effectiveDepth = sub.EffectiveAnalysisDepth()
	}
	if okCredits, creditMsg := s.checkOrgAICreditsForDepth(ctx, p.OrgID, pid, effectiveDepth, now); !okCredits {
		return "", creditMsg, false
	}

	switch pid {
	case tenant.PluginDebtRadar:
		_ = s.accounts.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
			OrgID: p.OrgID, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.DebtRadarStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	case tenant.PluginPolygraph:
		_ = s.accounts.UpsertPolygraphDocument(ctx, tenant.PolygraphDocument{
			OrgID: p.OrgID, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.PolygraphStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	case tenant.PluginSchemaWatch:
		_ = s.accounts.UpsertSchemaWatchDocument(ctx, tenant.SchemaWatchDocument{
			OrgID: p.OrgID, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.SchemaWatchStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	case tenant.PluginStride:
		_ = s.accounts.UpsertStrideDocument(ctx, tenant.StrideDocument{
			OrgID: p.OrgID, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.StrideStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	case tenant.PluginTestForge:
		_ = s.accounts.UpsertTestForgeDocument(ctx, tenant.TestForgeDocument{
			OrgID: p.OrgID, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.TestForgeStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	case tenant.PluginAegis, tenant.PluginAttest:
		_ = s.accounts.UpsertAuditDocument(ctx, tenant.AuditDocument{
			OrgID: p.OrgID, PluginID: pid, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.LastLookStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	case tenant.PluginShipLog:
		_ = s.accounts.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
			OrgID: p.OrgID, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.ShipLogStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	case tenant.PluginGuideCraft:
		_ = s.accounts.UpsertGuideCraftDocument(ctx, tenant.GuideCraftDocument{
			OrgID: p.OrgID, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.GuideCraftStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	case tenant.PluginLore:
		_ = s.accounts.UpsertLoreSync(ctx, tenant.LoreSync{
			OrgID: p.OrgID, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.LastLookStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	case tenant.PluginTechRadar:
		_ = s.accounts.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
			OrgID: p.OrgID, SessionID: sessionID, ShareID: link.ShareID,
			Status: tenant.LastLookStatusQueued, Title: sg.Title, OwnerEmail: sg.OwnerEmail,
			Visibility: sg.Visibility, Discoverability: sg.Discoverability,
			GitRepo: sg.GitRepo, GitBranch: sg.GitBranch, Harness: sg.Harness, ModelName: sg.Model, RunCount: len(runs),
		})
	default:
		return "", "", false
	}

	s.notifyLive(p.OrgID, pid+"_queued", sessionID)
	if s.mpEngine != nil {
		_, _, _ = s.mpEngine.DispatchSessionNow(ctx, p.OrgID, sessionID, marketplace.TriggerOnDemand, pid, true)
	}
	return sessionID, "", true
}

func samplePluginBadgeSVG(pluginID string) template.HTML {
	switch pluginID {
	case tenant.PluginLastLook:
		return template.HTML(lastlook.RenderLastLookBadgeSVG(tenant.LastLookStatusReady, lastlook.VerdictSafeToMerge, 92, 2, 0))
	case tenant.PluginDebtRadar:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginDebtRadar, Status: tenant.DebtRadarStatusReady, Verdict: "Clean — Zero Hidden Debt", Score: 94, ScoreSet: true}))
	case tenant.PluginPolygraph:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginPolygraph, Status: tenant.PolygraphStatusReady, Verdict: "Verified Faithful — No Sabotage Signals", Score: 97, ScoreSet: true}))
	case tenant.PluginSchemaWatch:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginSchemaWatch, Status: tenant.SchemaWatchStatusReady, Verdict: "Backward Compatible", Score: 98, ScoreSet: true}))
	case tenant.PluginStride:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginStride, Status: tenant.StrideStatusReady, Verdict: "Peak Stride", Score: 91, ScoreSet: true}))
	case tenant.PluginTestForge:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginTestForge, Status: tenant.TestForgeStatusReady, Verdict: "Ready to Commit", Score: 90, ScoreSet: true, PrimaryCount: 8}))
	case tenant.PluginAegis:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginAegis, Status: tenant.LastLookStatusReady, Verdict: "Pass", Score: 96, ScoreSet: true}))
	case tenant.PluginAttest:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginAttest, Status: tenant.LastLookStatusReady, Verdict: "Compliant", Score: 95, ScoreSet: true}))
	case tenant.PluginShipLog:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginShipLog, Status: tenant.ShipLogStatusReady, PrimaryCount: 4}))
	case tenant.PluginGuideCraft:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginGuideCraft, Status: tenant.GuideCraftStatusReady, Verdict: "Publish Ready", Score: 92, ScoreSet: true, PrimaryCount: 6}))
	case tenant.PluginLore:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginLore, Status: tenant.LastLookStatusReady, PrimaryCount: 2, SecondaryCount: 3}))
	case tenant.PluginTechRadar:
		return template.HTML(lastlook.RenderPluginBadgeSVG(lastlook.PluginBadgeInput{PluginID: tenant.PluginTechRadar, Status: tenant.LastLookStatusReady, PrimaryCount: 4, TertiaryCount: 2}))
	default:
		return template.HTML(lastlook.RenderReplayBadgeSVG())
	}
}

func pluginBadgeDescription(pluginID string) string {
	switch pluginID {
	case tenant.PluginLastLook:
		return "Show live Review Score, merge verdict, and risk counts."
	case tenant.PluginDebtRadar:
		return "Show live 0–100 Integrity Score and flagged shortcut counts."
	case tenant.PluginPolygraph:
		return "Show live 0–100 Fidelity Score and anti-sabotage verdict."
	case tenant.PluginSchemaWatch:
		return "Show live compatibility score, breaking contract checks, and migrations."
	case tenant.PluginStride:
		return "Show live 0–100 Efficiency Score and retry highlights."
	case tenant.PluginTestForge:
		return "Show live test readiness score and generated test counts."
	case tenant.PluginAegis:
		return "Show live 0–100 Security Score and OWASP/SOC 2 verdict."
	case tenant.PluginAttest:
		return "Show live 0–100 Compliance Score and attestation verdict."
	case tenant.PluginShipLog:
		return "Show live changelog highlight and breaking-change counts."
	case tenant.PluginGuideCraft:
		return "Show live walkthrough readiness score and step count."
	case tenant.PluginLore:
		return "Show live wiki pages created and updated for the session."
	case tenant.PluginTechRadar:
		return "Show live technology blips and active migration counts."
	default:
		return "Show a live status badge for this plugin."
	}
}

type prSyncPluginRow struct {
	ID               string
	Name             string
	FieldName        string
	PreviewFieldName string
	IsLastLook          bool
	Active           bool
	AutoMode         bool
	Checked          bool
	PreviewChecked   bool
	Description      string
	CatalogHref      string
	SampleBadgeSVG   template.HTML
	SamplePreviewSVG template.HTML
}

type prSyncPreviewPluginTab struct {
	ID       string
	Name     string
	Active   bool
	Selected bool
}

func selectPrimaryPreviewPlugin(previewPluginIDs, activeCheckedIDs []string) string {
	for _, pid := range activeCheckedIDs {
		if pid == tenant.PluginLastLook {
			return pid
		}
	}
	if len(activeCheckedIDs) > 0 {
		return activeCheckedIDs[0]
	}
	for _, pid := range previewPluginIDs {
		if pid == tenant.PluginLastLook {
			return pid
		}
	}
	if len(previewPluginIDs) > 0 {
		return previewPluginIDs[0]
	}
	return ""
}

func formatInactivePreviewNote(names []string) string {
	if len(names) == 0 {
		return ""
	}
	if len(names) == 1 {
		return "Preview includes an example for " + names[0] + ". Enable it in Marketplace to run it live on your PRs."
	}
	return "Preview includes examples for " + strings.Join(names, ", ") + ". Enable them in Marketplace to run them live on your PRs."
}

func (s *Server) prSyncPreviewJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireMarketplacePrincipal(w, r, "/app/marketplace/codestamp")
	if !ok {
		return
	}
	if !s.codeStampAllowedForOrg(r.Context(), p.OrgID) {
		writeJSON(w, http.StatusPaymentRequired, map[string]any{
			"error":       "CodeStamp requires a paid 23step Cloud plan (Pro, Team, or Enterprise)",
			"upgrade_url": "/app/billing?plan=pro",
		})
		return
	}
	now := time.Now().UTC()
	org, _ := s.accounts.Org(r.Context(), p.OrgID)
	isEnterprise := s.effectivePlan(org).ID == "enterprise"
	canManageOrg := s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email)
	_, subMap := s.buildMarketplaceSubbar(r.Context(), p, tenant.PluginPRSync)

	wantedSet := map[string]bool{}
	rawPlugins := strings.TrimSpace(r.URL.Query().Get("plugins"))
	if rawPlugins != "" {
		for _, tok := range strings.Split(rawPlugins, ",") {
			pid := strings.ToLower(strings.TrimSpace(tok))
			if pid == "" {
				continue
			}
			if sp, valid := tenant.PRSyncPluginByID(pid); valid {
				wantedSet[sp.ID] = true
			}
		}
	}

	var (
		pluginIDs        []string
		activeCheckedIDs []string
	)
	for _, sp := range tenant.AllPRSyncPlugins() {
		if !wantedSet[sp.ID] {
			continue
		}
		sub, has := subMap[sp.ID]
		active := has && sub.Active(now) && sub.Enabled
		if sp.EnterpriseAdminOnly && !(isEnterprise && canManageOrg) {
			continue
		}
		if sp.EnterpriseOnly && !isEnterprise && !active {
			continue
		}
		pluginIDs = append(pluginIDs, sp.ID)
		if active {
			activeCheckedIDs = append(activeCheckedIDs, sp.ID)
		}
	}

	requestedPrimary := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("primary")))
	primaryID := ""
	if requestedPrimary != "" {
		for _, pid := range pluginIDs {
			if pid == requestedPrimary {
				primaryID = pid
				break
			}
		}
	}
	if primaryID == "" {
		primaryID = selectPrimaryPreviewPlugin(pluginIDs, activeCheckedIDs)
	}

	includeHighlights := true
	if rawHL := strings.TrimSpace(r.URL.Query().Get("highlights")); rawHL == "0" || strings.EqualFold(rawHL, "false") {
		includeHighlights = false
	}
	hidePaths := false
	if rawHP := strings.TrimSpace(r.URL.Query().Get("hide_paths")); rawHP == "1" || strings.EqualFold(rawHP, "true") {
		hidePaths = true
	}

	opts := prpreview.Options{HidePaths: hidePaths}
	svg := prpreview.SampleCodeStampSVGWithPrimary(pluginIDs, primaryID, !includeHighlights, opts)
	compactSVG := prpreview.SampleCodeStampSVG(nil, true, opts)

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"plugins":     pluginIDs,
		"primary":     primaryID,
		"svg":         svg,
		"compact_svg": compactSVG,
	})
}

func (s *Server) prSyncHomePage(w http.ResponseWriter, r *http.Request) {
	s.renderPRSyncPage(w, r, false)
}

func (s *Server) prSyncSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.renderPRSyncPage(w, r, true)
}

func (s *Server) renderPRSyncPage(w http.ResponseWriter, r *http.Request, settingsTab bool) {
	retPath := "/app/marketplace/codestamp"
	tabKey := tenant.PluginPRSync
	if settingsTab {
		retPath = "/app/marketplace/codestamp/settings"
		tabKey = tenant.PluginPRSync + "_settings"
	}
	p, ok := s.requireMarketplacePrincipal(w, r, retPath)
	if !ok {
		return
	}
	if !s.codeStampAllowedForOrg(r.Context(), p.OrgID) {
		if wantsJSON(r) {
			writeJSON(w, http.StatusPaymentRequired, map[string]any{
				"error":       "CodeStamp requires a paid 23step Cloud plan (Pro, Team, or Enterprise)",
				"upgrade_url": "/app/billing?plan=pro",
			})
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog?sub=codestamp_paid_only", http.StatusFound)
		return
	}
	now := time.Now().UTC()
	subbar, subMap := s.buildMarketplaceSubbar(r.Context(), p, tabKey)
	prSub, hasSub := subMap[tenant.PluginPRSync]
	if !hasSub || !prSub.Active(now) {
		if wantsJSON(r) {
			writeErr(w, http.StatusNotFound, "enable CodeStamp in Session Marketplace to configure settings")
			return
		}
		http.Redirect(w, r, "/app/marketplace/catalog#plugin-codestamp", http.StatusFound)
		return
	}

	org, _ := s.accounts.Org(r.Context(), p.OrgID)
	isEnterprise := s.effectivePlan(org).ID == "enterprise"
	cfg := tenant.ParsePRSyncConfig(prSub.ConfigJSON)
	teamsView, squadsView, canManageOrg, isTeamAdmin, _ := s.buildPluginScopeViews(r.Context(), p, tenant.PluginPRSync, prSub)
	effMe, _, blockedReason := s.accounts.EffectivePRSyncForUser(r.Context(), p.OrgID, p.Email, now)
	personalEnabled, _ := s.accounts.MemberPRSyncEnabled(r.Context(), p.OrgID, p.Email)
	lastlookSub, hasLastLook := subMap[tenant.PluginLastLook]
	lastlookActive := hasLastLook && lastlookSub.Active(now) && lastlookSub.Enabled

	baseURL := strings.TrimRight(s.base(r), "/")
	if baseURL == "" {
		baseURL = "https://app.23step.com"
	}
	sampleStepURL := baseURL + "/s/…"

	var pluginRows []prSyncPluginRow
	var previewPluginIDs []string
	var activeCheckedIDs []string
	var inactiveCheckedNames []string
	var previewPluginTabs []prSyncPreviewPluginTab
	sampleCommitLine := "23step: " + sampleStepURL
	previewOpts := prpreview.Options{HidePaths: cfg.PreviewHidePaths}
	for _, sp := range tenant.AllPRSyncPlugins() {
		sub, has := subMap[sp.ID]
		active := has && sub.Active(now) && sub.Enabled
		if sp.EnterpriseAdminOnly && !(isEnterprise && canManageOrg) {
			continue
		}
		if sp.EnterpriseOnly && !isEnterprise && !active {
			continue
		}
		autoMode := active && !strings.EqualFold(strings.TrimSpace(sub.TriggerMode), tenant.TriggerModeOnDemand)
		prefOn, explicit := cfg.PluginBadgePreference(sp.ID)
		checked := prefOn
		if !explicit {
			checked = active && autoMode
		}
		fieldName := "include_plugin_" + sp.ID
		if sp.ID == tenant.PluginLastLook {
			fieldName = "include_lastlook_badge"
		}
		sampleSVG := samplePluginBadgeSVG(sp.ID)
		pluginRows = append(pluginRows, prSyncPluginRow{
			ID:             sp.ID,
			Name:           sp.Name,
			FieldName:      fieldName,
			IsLastLook:        sp.ID == tenant.PluginLastLook,
			Active:         active,
			AutoMode:       autoMode,
			Checked:        checked,
			PreviewChecked: checked,
			Description:    pluginBadgeDescription(sp.ID),
			CatalogHref:    "/app/marketplace/catalog#plugin-" + sp.ID,
			SampleBadgeSVG: sampleSVG,
		})
		if checked {
			previewPluginIDs = append(previewPluginIDs, sp.ID)
			if active {
				activeCheckedIDs = append(activeCheckedIDs, sp.ID)
			} else {
				inactiveCheckedNames = append(inactiveCheckedNames, sp.Name)
			}
			previewPluginTabs = append(previewPluginTabs, prSyncPreviewPluginTab{
				ID:     sp.ID,
				Name:   sp.Name,
				Active: active,
			})
		}
	}

	primaryPreviewPlugin := selectPrimaryPreviewPlugin(previewPluginIDs, activeCheckedIDs)
	for i := range previewPluginTabs {
		if previewPluginTabs[i].ID == primaryPreviewPlugin {
			previewPluginTabs[i].Selected = true
		}
	}
	sampleCodeStampSVG := template.HTML(prpreview.SampleCodeStampSVGWithPrimary(previewPluginIDs, primaryPreviewPlugin, !cfg.IncludePRPreviews, previewOpts))
	sampleCompactCodeStampSVG := template.HTML(prpreview.SampleCodeStampSVG(nil, true, previewOpts))
	inactiveCheckedNote := formatInactivePreviewNote(inactiveCheckedNames)

	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"subscription":     prSub,
			"config":           cfg,
			"org_enabled":      prSub.Enabled,
			"personal_enabled": personalEnabled,
			"lastlook_active":     lastlookActive,
			"can_manage_org":   canManageOrg,
			"is_team_admin":    isTeamAdmin,
			"teams":            teamsView,
			"squads":           squadsView,
			"effective_for_me": effMe,
			"blocked_reason":   blockedReason,
		})
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	compressHTML(w)
	if err := prSyncPageTmpl.Execute(w, map[string]any{
		"Org":                       org,
		"PlanName":                  s.effectivePlan(org).Name,
		"Subbar":                    subbar,
		"Sub":                       prSub,
		"Cfg":                       cfg,
		"LastLookActive":               lastlookActive,
		"PluginRows":                pluginRows,
		"PreviewPlugins":            previewPluginTabs,
		"PreviewPluginsCSV":         strings.Join(previewPluginIDs, ","),
		"PrimaryPreviewPlugin":      primaryPreviewPlugin,
		"InactiveCheckedNote":       inactiveCheckedNote,
		"PersonalEnabled":           personalEnabled,
		"CanManageOrg":              canManageOrg,
		"IsTeamAdmin":               isTeamAdmin,
		"Teams":                     teamsView,
		"Squads":                    squadsView,
		"EffectiveForMe":            effMe,
		"BlockedReason":             blockedReason,
		"ShowCommitPreview":         cfg.IncludeCommits,
		"SampleCommitLine":          sampleCommitLine,
		"ShowPRPreview":             cfg.IncludePRs,
		"SampleCodeStampSVG":        sampleCodeStampSVG,
		"SampleCompactCodeStampSVG": sampleCompactCodeStampSVG,
		"Notice":                    marketplaceNoticeText(r.URL.Query().Get("sub")),
		"Header":                    s.pageHeader(r, "plugins"),
	}); err != nil {
		log.Printf("codestamp page: %v", err)
	}
}

var prSyncPageTmpl = template.Must(template.New("prsync_page").Funcs(marketplaceFuncs).Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>CodeStamp · Plugins</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap wide stack" data-sl="mask">
`+marketplaceSubbarPartial+`
{{if .Notice}}<section class="card mp-notice"><p>{{.Notice}}</p></section>{{end}}

<section class="card stack-sm">
  <div class="subgroup-head">
    <div>
      <p class="muted" style="margin:0 0 4px;font-size:0.78rem"><a href="/app/marketplace/catalog">← Marketplace Catalog</a> · <a href="/app/settings">Settings</a></p>
      <h1 class="mp-ws-h1"><span class="mp-icon-badge mp-icon-sm is-{{.Subbar.CurrentTone}}" aria-hidden="true">{{.Subbar.CurrentIconSVG}}</span><span>CodeStamp</span></h1>
    </div>
    <div>
      {{if .EffectiveForMe}}
        <span class="lastlook-verdict-pill is-safe">Active for your sessions</span>
      {{else}}
        <span class="lastlook-verdict-pill is-warn">{{.BlockedReason}}</span>
      {{end}}
    </div>
  </div>
  <p class="muted" style="margin:0">Stamps a single live CodeStamp card onto pull requests—linking straight to the step view where signed-in teammates and external reviewers can view reports or run any plugin with their own credits—and attaches a single 23step replay link to commits. Requires a 23step account to create and view.</p>
</section>

<section class="card stack-sm" id="prsync-personal">
  <div class="subgroup-head">
    <h2>Your Personal Setting</h2>
    <span class="badge">{{if .PersonalEnabled}}On for your sessions{{else}}Paused for your sessions{{end}}</span>
  </div>
  <div class="subgroup-card">
    <div class="subgroup-head">
      <div>
        <strong>Attach CodeStamp to my commits &amp; PRs</strong>
        <div class="muted" style="font-size:0.8rem">Personal override (also available in <a href="/app/settings">Settings</a>). Turn off to pause CodeStamp on your own sessions while keeping it enabled for the rest of your team.</div>
      </div>
      <form method="POST" action="/app/marketplace/plugins/codestamp/settings" data-prsync-personal-toggle>
        <input type="hidden" name="action" value="prsync_member_toggle">
        <input type="hidden" name="enabled" value="{{if .PersonalEnabled}}0{{else}}1{{end}}">
        <button type="submit" role="switch" aria-checked="{{if .PersonalEnabled}}true{{else}}false{{end}}" class="switch-btn {{if .PersonalEnabled}}is-on{{end}}">
          <span class="switch-track"><span class="switch-thumb"></span></span>
          <span class="switch-label">{{if .PersonalEnabled}}Enabled{{else}}Paused{{end}}</span>
        </button>
      </form>
    </div>
  </div>
</section>

<section class="card stack-sm" id="prsync-content-settings">
  <div class="subgroup-head">
    <h2>What to Include</h2>
    {{if .CanManageOrg}}<span class="badge">Organization Admin</span>{{end}}
  </div>
  {{if .CanManageOrg}}
  <form method="POST" action="/app/marketplace/plugins/codestamp/settings" class="stack-sm" data-codestamp-config-form>
    <input type="hidden" name="action" value="prsync_config">
    <input type="hidden" name="include_step_link" value="1">
    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Commit messages</span>
        <span class="overlay-setting-desc">Add a single 23step replay link to new commits.</span>
      </div>
      <label class="overlay-switch">
        <input type="checkbox" name="include_commits" value="1"{{if .Cfg.IncludeCommits}} checked{{end}} aria-label="Commit messages">
        <span class="overlay-switch-track"></span>
      </label>
    </div>
    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Pull &amp; merge requests</span>
        <span class="overlay-setting-desc">Stamp one unified live CodeStamp card into pull and merge request descriptions linking straight to the step view.</span>
      </div>
      <label class="overlay-switch">
        <input type="checkbox" name="include_prs" value="1"{{if .Cfg.IncludePRs}} checked{{end}} aria-label="Pull and merge requests">
        <span class="overlay-switch-track"></span>
      </label>
    </div>
    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Rich summary highlights</span>
        <span class="overlay-setting-desc">Expand the CodeStamp card with top findings and highlights when plugins complete (turn off for a sleek single-row banner).</span>
      </div>
      <label class="overlay-switch">
        <input type="checkbox" name="include_pr_previews" value="1"{{if .Cfg.IncludePRPreviews}} checked{{end}} aria-label="Rich summary highlights">
        <span class="overlay-switch-track"></span>
      </label>
    </div>
    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Hide file paths &amp; code snippets</span>
        <span class="overlay-setting-desc">Keep the CodeStamp card limited to scores, verdicts, and metrics without showing file paths or code excerpts.</span>
      </div>
      <label class="overlay-switch">
        <input type="checkbox" name="preview_hide_paths" value="1"{{if .Cfg.PreviewHidePaths}} checked{{end}} aria-label="Hide file paths and code snippets">
        <span class="overlay-switch-track"></span>
      </label>
    </div>
    <h3 style="margin:6px 0 0;font-size:0.9rem">Plugins Shown in CodeStamp</h3>
    <p class="muted" style="margin:0;font-size:0.8rem">Choose which active workspace plugins display their live scores and verdicts inside your single CodeStamp card. Reviewers can always select or run any plugin from the step view.</p>
    {{range .PluginRows}}
    <div class="overlay-setting-row prsync-plugin-row" data-prsync-plugin-row="{{.ID}}">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title" style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
          <span>{{.Name}}</span>
        </span>
        <span class="overlay-setting-desc">{{.Description}} {{if .Active}}<strong>Active</strong> for this workspace.{{else}}Requires <a href="{{.CatalogHref}}">{{.Name}}</a> to be enabled.{{end}}</span>
      </div>
      {{if not .IsLastLook}}<input type="hidden" name="include_plugin_{{.ID}}_present" value="1">{{end}}
      <label class="overlay-switch">
        <input type="checkbox" name="{{.FieldName}}" value="1"{{if .Checked}} checked{{end}} data-codestamp-plugin="{{.ID}}" data-codestamp-plugin-name="{{.Name}}" data-codestamp-plugin-active="{{if .Active}}1{{else}}0{{end}}" aria-label="Include {{.Name}} in CodeStamp">
        <span class="overlay-switch-track"></span>
      </label>
    </div>
    {{end}}
    <div class="row"><button type="submit" class="btn btn-sm">Save CodeStamp settings</button></div>
  </form>
  {{else}}
  <p class="muted" style="margin:0">Configured by organization admins:
    <strong>Commits</strong> ({{if .Cfg.IncludeCommits}}on{{else}}off{{end}}),
    <strong>PRs</strong> ({{if .Cfg.IncludePRs}}on{{else}}off{{end}}),
    <strong>Rich summary highlights</strong> ({{if .Cfg.IncludePRPreviews}}on{{else}}off{{end}}){{range .PluginRows}},
    <strong>{{.Name}}</strong> ({{if .Checked}}shown{{else}}hidden{{end}}){{end}}.
  </p>
  {{end}}
</section>

<section class="card stack-sm" id="prsync-preview" data-codestamp-preview data-codestamp-primary="{{.PrimaryPreviewPlugin}}" data-codestamp-plugins="{{.PreviewPluginsCSV}}" data-codestamp-highlights="{{if .Cfg.IncludePRPreviews}}1{{else}}0{{end}}" data-codestamp-hide-paths="{{if .Cfg.PreviewHidePaths}}1{{else}}0{{end}}">
  <div class="subgroup-head">
    <h2>Preview</h2>
  </div>
  <p class="muted" style="margin:0;font-size:0.82rem">One live CodeStamp card updates automatically as analyses complete. Clicking it prompts reviewers to sign in with a 23step account to open the step view, inspect completed plugins, or run any additional plugin with their own credits.</p>
  <div data-codestamp-commit-wrap{{if not .ShowCommitPreview}} hidden{{end}}>
    <strong style="font-size:0.82rem">Commit message</strong>
    <pre class="ctx-code" style="margin-top:4px"><code data-codestamp-commit-code>{{.SampleCommitLine}}</code></pre>
  </div>
  <div data-codestamp-pr-wrap{{if not .ShowPRPreview}} hidden{{end}}>
    <strong style="font-size:0.82rem">Pull request CodeStamp</strong>
    <div class="subgroup-card stack-sm" style="margin-top:6px;padding:12px 14px">
      <div class="prsync-preview-tabs" data-codestamp-preview-tabs role="tablist" aria-label="Preview plugin highlights"{{if or (not .Cfg.IncludePRPreviews) (lt (len .PreviewPlugins) 2)}} hidden{{end}}>
        <span class="prsync-preview-tabs-label">Example highlights:</span>
        {{range .PreviewPlugins}}
        <button type="button" role="tab" class="prsync-preview-tab{{if .Selected}} is-active{{end}}" aria-selected="{{if .Selected}}true{{else}}false{{end}}" data-codestamp-focus-plugin="{{.ID}}">{{.Name}}</button>
        {{end}}
      </div>
      <div class="prsync-preview-card-wrap" data-codestamp-svg-host>{{.SampleCodeStampSVG}}</div>
      <p class="muted prsync-preview-inactive-note" data-codestamp-inactive-note{{if not .InactiveCheckedNote}} hidden{{end}}>{{.InactiveCheckedNote}}</p>
    </div>
  </div>
  <p class="muted" style="margin:0;font-size:0.82rem" data-codestamp-empty-note{{if or .ShowCommitPreview .ShowPRPreview}} hidden{{end}}>Both commit messages and pull requests are turned off — enable either target above to preview CodeStamp output.</p>
  <details class="prsync-all-previews">
    <summary>Inspect compact banner state (before plugins run or when highlights are off)</summary>
    <div class="prsync-preview-card-wrap" data-codestamp-compact-svg-host style="margin-top:10px">{{.SampleCompactCodeStampSVG}}</div>
  </details>
</section>

<section class="card stack-sm" id="prsync-scope-settings">
  <div class="subgroup-head">
    <h2>Organization, Team &amp; Squad Enablement</h2>
    {{if .CanManageOrg}}<span class="badge">Organization Admin</span>{{else if .IsTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
  </div>

  <div class="subgroup-card">
    <div class="subgroup-head">
      <div>
        <strong>Organization: {{.Org.Name}}</strong>
        <div class="muted" style="font-size:0.8rem">Master switch for CodeStamp across the entire organization.</div>
      </div>
      {{if .CanManageOrg}}
      <form method="POST" action="/app/marketplace/plugins/codestamp/settings" data-prsync-org-toggle>
        <input type="hidden" name="action" value="org_toggle">
        <input type="hidden" name="enabled" value="{{if .Sub.Enabled}}0{{else}}1{{end}}">
        <button type="submit" role="switch" aria-checked="{{if .Sub.Enabled}}true{{else}}false{{end}}" class="switch-btn {{if .Sub.Enabled}}is-on{{end}}">
          <span class="switch-track"><span class="switch-thumb"></span></span>
          <span class="switch-label">{{if .Sub.Enabled}}Org Enabled{{else}}Org Disabled{{end}}</span>
        </button>
      </form>
      {{else}}
      <span class="badge">{{if .Sub.Enabled}}Enabled{{else}}Disabled by org admin{{end}}</span>
      {{end}}
    </div>
  </div>

  {{if .Teams}}
  <div class="stack-sm" style="margin-top:8px">
    <h3 style="margin:4px 0 0">Teams ({{len .Teams}})</h3>
    {{range $t := .Teams}}
    <div class="subgroup-card">
      <div class="subgroup-head">
        <div>
          <strong>{{$t.Name}}</strong> <span class="muted">({{len $t.Members}} member{{if ne (len $t.Members) 1}}s{{end}})</span>
          {{if $t.InheritedDisabled}}<span class="badge">Paused at org level</span>{{end}}
        </div>
        {{if $t.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/codestamp/settings">
          <input type="hidden" name="action" value="team_toggle">
          <input type="hidden" name="team_id" value="{{$t.ID}}">
          <input type="hidden" name="enabled" value="{{if $t.LastLookEnabled}}0{{else}}1{{end}}">
          <button type="submit" role="switch" aria-checked="{{if $t.LastLookEnabled}}true{{else}}false{{end}}" class="switch-btn {{if $t.LastLookEnabled}}is-on{{end}}">
            <span class="switch-track"><span class="switch-thumb"></span></span>
            <span class="switch-label">{{if $t.LastLookEnabled}}Team Enabled{{else}}Team Disabled{{end}}</span>
          </button>
        </form>
        {{else}}
        <span class="badge">{{if $t.EffectiveEnabled}}Team Enabled{{else}}Team Disabled{{end}}</span>
        {{end}}
      </div>
    </div>
    {{end}}
  </div>
  {{end}}

  {{if .Squads}}
  <div class="stack-sm" style="margin-top:8px">
    <h3 style="margin:4px 0 0">Squads ({{len .Squads}})</h3>
    {{range $sq := .Squads}}
    <div class="subgroup-card">
      <div class="subgroup-head">
        <div>
          <strong>{{$sq.Name}}</strong> <span class="badge">Team: {{$sq.TeamName}}</span> <span class="muted">({{len $sq.Members}} member{{if ne (len $sq.Members) 1}}s{{end}})</span>
          {{if $sq.InheritedDisabled}}<span class="badge">{{$sq.InheritedReason}}</span>{{end}}
        </div>
        {{if $sq.CanToggle}}
        <form method="POST" action="/app/marketplace/plugins/codestamp/settings">
          <input type="hidden" name="action" value="squad_toggle">
          <input type="hidden" name="squad_id" value="{{$sq.ID}}">
          <input type="hidden" name="enabled" value="{{if $sq.LastLookEnabled}}0{{else}}1{{end}}">
          <button type="submit" role="switch" aria-checked="{{if $sq.LastLookEnabled}}true{{else}}false{{end}}" class="switch-btn {{if $sq.LastLookEnabled}}is-on{{end}}">
            <span class="switch-track"><span class="switch-thumb"></span></span>
            <span class="switch-label">{{if $sq.LastLookEnabled}}Squad Enabled{{else}}Squad Disabled{{end}}</span>
          </button>
        </form>
        {{else}}
        <span class="badge">{{if $sq.EffectiveEnabled}}Squad Enabled{{else}}Squad Disabled{{end}}</span>
        {{end}}
      </div>
    </div>
    {{end}}
  </div>
  {{else if or .CanManageOrg .IsTeamAdmin}}
  <p class="muted" style="margin-top:8px">No squads have been created yet. Create teams and squads in <a href="/app/organization">Organization</a> to manage per-squad CodeStamp access.</p>
  {{end}}
</section>
</main>
`+marketplaceModalScript+`</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
