//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package lore

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

type WorkerConfig struct {
	OnOverage lastlook.OverageReporter
	OnNotify  lastlook.LiveNotifier
	Now       func() time.Time
}

// Worker executes Lore living wiki synthesis inside a Temporal Activity (implementing
// marketplace.PluginHandler), verifying active Lore subscription & hierarchical enablement,
// updating plugin_lore_pages and plugin_lore_syncs, and reporting metered usage/overage.
type Worker struct {
	db   *tenant.DB
	objs marketplace.ObjectReader
	gen  *Generator
	cfg  WorkerConfig
}

func NewWorker(db *tenant.DB, objs marketplace.ObjectReader, gen *Generator, cfg WorkerConfig) *Worker {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if gen == nil {
		gen = NewGenerator(lastlook.VertexConfig{})
	}
	return &Worker{
		db:   db,
		objs: objs,
		gen:  gen,
		cfg:  cfg,
	}
}

func (w *Worker) PluginID() string {
	return tenant.PluginLore
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	sessionID := strings.TrimSpace(env.SessionID)
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        tenant.PluginLore,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginLore)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		return out, nil
	}
	fallbackDepth := tenant.AnalysisDepthStandard
	if hasActiveSub {
		fallbackDepth = sub.EffectiveAnalysisDepth()
	}
	depth := tenant.ResolveAnalysisDepth(tenant.PluginLore, env.AnalysisDepth, fallbackDepth)
	exhausted, _, _, creditCost, cerr := w.db.CheckOrgAICreditsForDepth(ctx, orgID, tenant.PluginLore, depth, now)
	if cerr == nil && exhausted {
		return out, nil
	}
	if creditCost <= 0 {
		creditCost = tenant.PluginCreditCostForDepth(tenant.PluginLore, depth)
	}

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("lore temporal activity hydrate (%s/%s): %v", orgID, sessionID, err)
		return out, nil
	}
	if sessionID == "" {
		sessionID = snap.SessionID
	}
	if trigger == "" {
		trigger = snap.TriggerSource
	}
	out.SessionID = sessionID
	out.SessionRevision = snap.SessionRevision

	if external {
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginLore, snap.OwnerEmail, now); !enabled {
			return out, nil
		}
	} else {
		if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginLore, snap.OwnerEmail, now); !enabled {
			return out, nil
		}

		switch sub.EffectiveTriggerMode(now) {
		case tenant.TriggerModeOnDemand:
			if trigger != marketplace.TriggerOnDemand {
				return out, nil
			}
		case tenant.TriggerModePushOrPR:
			if trigger != marketplace.TriggerOnDemand {
				if !lastlook.SessionEndsWithPushOrPR(snap) {
					return out, nil
				}
			}
		case tenant.TriggerModeAllSessions:
		default: // smart_auto
			if trigger != marketplace.TriggerOnDemand && trigger != marketplace.TriggerBackfill {
				if snap.StepCount < 2 && snap.TotalTokens == 0 && snap.ScreenshotCount == 0 {
					return out, nil
				}
			}
		}
	}

	pAdmin := tenant.Principal{
		OrgID:  orgID,
		Email:  snap.OwnerEmail,
		Scopes: map[string]bool{tenant.ScopeRead: true},
	}
	if existing, gerr := w.db.GetLoreSync(ctx, pAdmin, sessionID); gerr == nil {
		if existing.Status == tenant.LoreStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			return out, nil
		}
	}

	repoKey := tenant.NormalizeLoreRepoKey(snap.GitRepo, snap.Workspace)
	_ = w.db.UpsertLoreSync(ctx, tenant.LoreSync{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.LoreStatusProcessing,
		Title:           snap.Title,
		OwnerEmail:      snap.OwnerEmail,
		Visibility:      snap.Visibility,
		Discoverability: snap.Discoverability,
		RepoKey:         repoKey,
		GitRepo:         snap.GitRepo,
		GitBranch:       snap.GitBranch,
		Harness:         snap.Harness,
		ModelName:       snap.Model,
		RunCount:        snap.RunCount,
		StepCount:       snap.StepCount,
		ScreenshotCount: snap.ScreenshotCount,
	})
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "lore_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "lore_generate", orgID, sessionID)

	existingDBPages, _ := w.db.ListOrgLoreRepoPagesForWorker(ctx, orgID, repoKey)
	hints := make([]ExistingPageHint, 0, len(existingDBPages))
	for _, ep := range existingDBPages {
		h := ExistingPageHint{
			Slug:     ep.Slug,
			Category: ep.Category,
			Title:    ep.Title,
			Summary:  ep.Summary,
		}
		var prevPayload StoredPagePayload
		if err := json.Unmarshal([]byte(ep.PageJSON), &prevPayload); err == nil {
			h.Overview = clipRunes(prevPayload.Overview, 260)
			if prevPayload.Onboarding != nil {
				h.EntryPoints = prevPayload.Onboarding.EntryPoints
				h.SetupAndRun = prevPayload.Onboarding.SetupAndRun
				h.ConfigAndEnv = prevPayload.Onboarding.ConfigAndEnv
			}
			for _, dc := range prevPayload.Decisions {
				if len(h.Decisions) >= 5 {
					break
				}
				h.Decisions = append(h.Decisions, clipRunes(dc.Decision, 100))
			}
			for _, gp := range prevPayload.Gaps {
				if len(h.OpenGaps) >= 5 {
					break
				}
				h.OpenGaps = append(h.OpenGaps, clipRunes(gp.Title, 100))
			}
		}
		hints = append(hints, h)
	}

	snap.AnalysisDepth = depth
	genTimeout := 90 * time.Second
	if depth == tenant.AnalysisDepthDeep {
		genTimeout = 150 * time.Second
	}
	genCtx, cancel := context.WithTimeout(ctx, genTimeout)
	res, err := w.gen.Generate(genCtx, snap, hints)
	cancel()
	if err != nil {
		_ = w.db.UpsertLoreSync(ctx, tenant.LoreSync{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.LoreStatusFailed,
			Title:           snap.Title,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			RepoKey:         repoKey,
			ErrorMessage:    err.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "lore_failed", sessionID)
		}
		return out, err
	}

	pagesCreated, pagesUpdated := 0, 0
	for i := range res.Structured.Pages {
		pg := &res.Structured.Pages[i]
		diag := pg.Diagram
		if i == 0 && len(diag.Nodes) == 0 && strings.TrimSpace(diag.Mermaid) == "" {
			diag = res.Structured.Diagram
		}
		var vp []lastlook.VisualProofItem
		if i == 0 {
			vp = res.Structured.VisualProof
		}
		payloadBytes, _ := json.Marshal(StoredPagePayload{
			Overview:      pg.Overview,
			Diagram:       diag,
			Fixes:         pg.Fixes,
			Decisions:     pg.Decisions,
			Onboarding:    pg.Onboarding,
			Gaps:          pg.Gaps,
			Sections:      pg.Sections,
			VisualProof:   vp,
			Evidence:      res.Structured.Evidence,
			LastSessionID: sessionID,
			Runs:          res.Structured.Runs,
		})
		wasCreated, uerr := w.db.UpsertLorePage(ctx, tenant.LorePage{
			OrgID:           orgID,
			RepoKey:         repoKey,
			Slug:            pg.Slug,
			Category:        pg.Category,
			Title:           pg.Title,
			Summary:         pg.Summary,
			ReadTime:        pg.ReadTime,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			LastSessionID:   sessionID,
			PageJSON:        string(payloadBytes),
			Markdown:        pg.Markdown,
		})
		if uerr != nil {
			return out, uerr
		}
		if wasCreated {
			pg.Operation = "created"
			pagesCreated++
		} else {
			pg.Operation = "updated"
			pagesUpdated++
		}
	}

	syncJSON, _ := json.Marshal(res.Structured)
	if err := w.db.UpsertLoreSync(ctx, tenant.LoreSync{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.LoreStatusReady,
		Title:           snap.Title,
		OwnerEmail:      snap.OwnerEmail,
		Visibility:      snap.Visibility,
		Discoverability: snap.Discoverability,
		RepoKey:         repoKey,
		GitRepo:         snap.GitRepo,
		GitBranch:       snap.GitBranch,
		Harness:         snap.Harness,
		ModelName:       snap.Model,
		RunCount:        snap.RunCount,
		StepCount:       snap.StepCount,
		ScreenshotCount: snap.ScreenshotCount,
		PagesCreated:    pagesCreated,
		PagesUpdated:    pagesUpdated,
		Summary:         res.Structured.Summary,
		SyncJSON:        string(syncJSON),
		Markdown:        res.Markdown,
		VertexModel:     res.VertexModel,
		InputTokens:     res.InputTokens,
		OutputTokens:    res.OutputTokens,
	}); err != nil {
		return out, err
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, creditCost, now)
	out.Processed = true
	if hasActiveSub {
		_, _, overage, updatedSub, uerr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginLore, now)
		if uerr == nil && overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	}
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "lore_ready", sessionID)
	}
	return out, nil
}
