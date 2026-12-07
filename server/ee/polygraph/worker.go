//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package polygraph

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

// OverageReporter is invoked when a generated Polygraph audit exceeds the org's included monthly quota.
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int)

// LiveNotifier broadcasts real-time SSE updates to connected browser tabs in orgID.
type LiveNotifier func(orgID, kind, sessionID string)

type WorkerConfig struct {
	OnOverage OverageReporter
	OnNotify  LiveNotifier
	Now       func() time.Time
}

// Worker executes Polygraph anti-sabotage & say-vs-do audits inside a Temporal Activity
// (implementing marketplace.PluginHandler), verifying active Polygraph subscription & hierarchical
// enablement, persisting plugin_polygraph_documents, and recording shared monthly AI credit usage.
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
		gen = NewGenerator(VertexConfig{})
	}
	return &Worker{
		db:   db,
		objs: objs,
		gen:  gen,
		cfg:  cfg,
	}
}

func (w *Worker) PluginID() string {
	return tenant.PluginPolygraph
}

func (w *Worker) failQueuedIfPending(ctx context.Context, orgID, sessionID string, rev int, trigger, reason string) {
	if w == nil || w.db == nil || orgID == "" || sessionID == "" {
		return
	}
	updated, err := w.db.MarkQueuedPolygraphFailed(ctx, orgID, sessionID, reason)
	if err != nil {
		log.Printf("polygraph mark queued failed (org=%s session=%s rev=%d trigger=%s): %v", orgID, sessionID, rev, trigger, err)
		return
	}
	if updated {
		log.Printf("polygraph worker marked queued doc failed (org=%s session=%s rev=%d trigger=%s): %s", orgID, sessionID, rev, trigger, reason)
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "polygraph_failed", sessionID)
		}
		return
	}
	log.Printf("polygraph worker skipped (org=%s session=%s rev=%d trigger=%s): %s", orgID, sessionID, rev, trigger, reason)
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	sessionID := strings.TrimSpace(env.SessionID)
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        tenant.PluginPolygraph,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		log.Printf("polygraph worker skipped (empty org_id session=%s rev=%d trigger=%s)", sessionID, env.SessionRevision, trigger)
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginPolygraph)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		w.failQueuedIfPending(ctx, orgID, sessionID, env.SessionRevision, trigger, "Polygraph is not enabled for this organization.")
		return out, nil
	}
	if exhausted, used, limit, _, cerr := w.db.CheckOrgAICredits(ctx, orgID, tenant.PluginPolygraph, now); cerr == nil && exhausted {
		w.failQueuedIfPending(ctx, orgID, sessionID, env.SessionRevision, trigger, fmt.Sprintf("Monthly AI credit limit reached (%d / %d credits used).", used, limit))
		return out, nil
	}

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("polygraph temporal activity hydrate (org=%s session=%s rev=%d): %v", orgID, sessionID, env.SessionRevision, err)
		w.failQueuedIfPending(ctx, orgID, sessionID, env.SessionRevision, trigger, "Could not hydrate session snapshot for Polygraph audit.")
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
		if enabled, reason := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginPolygraph, snap.OwnerEmail, now); !enabled {
			w.failQueuedIfPending(ctx, orgID, sessionID, snap.SessionRevision, trigger, nonEmpty(reason, "Polygraph is paused for this team or squad."))
			return out, nil
		}
	} else {
		if enabled, reason := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginPolygraph, snap.OwnerEmail, now); !enabled {
			w.failQueuedIfPending(ctx, orgID, sessionID, snap.SessionRevision, trigger, nonEmpty(reason, "Polygraph is paused for this team or squad."))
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
			// Audit every dispatched session.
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
	if existing, gerr := w.db.GetPolygraphDocument(ctx, pAdmin, sessionID); gerr == nil {
		if existing.Status == tenant.PolygraphStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			return out, nil
		}
	}

	if uerr := w.db.UpsertPolygraphDocument(ctx, tenant.PolygraphDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.PolygraphStatusProcessing,
		Title:           snap.Title,
		OwnerEmail:      snap.OwnerEmail,
		Visibility:      snap.Visibility,
		Discoverability: snap.Discoverability,
		GitRepo:         snap.GitRepo,
		GitBranch:       snap.GitBranch,
		Harness:         snap.Harness,
		ModelName:       snap.Model,
		RunCount:        snap.RunCount,
		StepCount:       snap.StepCount,
		ScreenshotCount: snap.ScreenshotCount,
	}); uerr != nil {
		log.Printf("polygraph processing upsert (org=%s session=%s): %v", orgID, sessionID, uerr)
	}
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "polygraph_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "polygraph_generate", orgID, sessionID)

	genCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	res, err := w.gen.Generate(genCtx, snap)
	cancel()
	if err != nil {
		log.Printf("polygraph generate error (org=%s session=%s rev=%d): %v", orgID, sessionID, snap.SessionRevision, err)
		_ = w.db.UpsertPolygraphDocument(ctx, tenant.PolygraphDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.PolygraphStatusFailed,
			Title:           snap.Title,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			ErrorMessage:    err.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "polygraph_failed", sessionID)
		}
		return out, err
	}

	sectionsJSON, _ := json.Marshal(res.Structured)
	hotspotsJSON, _ := json.Marshal(res.Structured.Hotspots)

	if err := w.db.UpsertPolygraphDocument(ctx, tenant.PolygraphDocument{
		OrgID:              orgID,
		SessionID:          sessionID,
		SessionRevision:    snap.SessionRevision,
		Status:             tenant.PolygraphStatusReady,
		Title:              snap.Title,
		OwnerEmail:         snap.OwnerEmail,
		Visibility:         snap.Visibility,
		Discoverability:    snap.Discoverability,
		GitRepo:            snap.GitRepo,
		GitBranch:          snap.GitBranch,
		Harness:            snap.Harness,
		ModelName:          snap.Model,
		RunCount:           snap.RunCount,
		StepCount:          snap.StepCount,
		ScreenshotCount:    snap.ScreenshotCount,
		Score:              res.Structured.Score,
		AnomalyCount:       res.Structured.Metrics.AnomalyCount,
		ContradictionCount: res.Structured.Metrics.ContradictionCount,
		TamperCount:        res.Structured.Metrics.TamperFindingCount,
		Verdict:            res.Structured.Verdict,
		HotspotsJSON:       string(hotspotsJSON),
		TLDR:               res.Structured.TLDR,
		MermaidDiagram:     res.Structured.TraceDiagram.Mermaid,
		SectionsJSON:       string(sectionsJSON),
		Markdown:           res.Markdown,
		ChecklistMD:        res.ChecklistMD,
		VertexModel:        res.VertexModel,
		InputTokens:        res.InputTokens,
		OutputTokens:       res.OutputTokens,
	}); err != nil {
		return out, err
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, 1, now)
	out.Processed = true
	if hasActiveSub {
		_, _, overage, updatedSub, uerr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginPolygraph, now)
		if uerr == nil && overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	}
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "polygraph_ready", sessionID)
	}
	log.Printf("polygraph audit ready (org=%s session=%s rev=%d score=%d anomalies=%d)", orgID, sessionID, snap.SessionRevision, res.Structured.Score, res.Structured.Metrics.AnomalyCount)
	return out, nil
}
