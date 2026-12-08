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

// Worker executes on-demand ADR (Architecture Decision Record) synthesis inside
// a Temporal Activity (implementing marketplace.PluginHandler). It stores one
// self-contained ADR per session in plugin_lore_syncs without auto-triggering or
// overwriting shared wiki pages.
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
	external := env.ExternalReview

	// ADR is strictly on-demand: never auto-run on background session completions
	// or backfill sweeps so credits are only spent when a developer requests a record.
	if !external && trigger != "" && trigger != marketplace.TriggerOnDemand {
		return out, nil
	}

	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginLore)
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
		log.Printf("adr temporal activity hydrate (%s/%s): %v", orgID, sessionID, err)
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

	if !external && trigger != marketplace.TriggerOnDemand {
		return out, nil
	}

	if external {
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginLore, snap.OwnerEmail, now); !enabled {
			return out, nil
		}
	} else {
		if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginLore, snap.OwnerEmail, now); !enabled {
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
	marketplace.RecordActivityHeartbeat(ctx, "adr_generate", orgID, sessionID)

	snap.AnalysisDepth = depth
	genTimeout := 90 * time.Second
	if depth == tenant.AnalysisDepthDeep {
		genTimeout = 150 * time.Second
	}
	genCtx, cancel := context.WithTimeout(ctx, genTimeout)
	res, err := w.gen.GenerateAt(genCtx, snap, nil, now)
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

	docTitle := strings.TrimSpace(snap.Title)
	if res.Structured.ADR != nil && strings.TrimSpace(res.Structured.ADR.Title) != "" {
		docTitle = strings.TrimSpace(res.Structured.ADR.Title)
	}
	syncJSON, _ := json.Marshal(res.Structured)
	if err := w.db.UpsertLoreSync(ctx, tenant.LoreSync{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.LoreStatusReady,
		Title:           docTitle,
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
		PagesCreated:    1,
		PagesUpdated:    0,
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
