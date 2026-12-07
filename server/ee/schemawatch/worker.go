//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package schemawatch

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

// OverageReporter is invoked when a generated SchemaWatch check exceeds the org's included monthly quota.
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int)

// LiveNotifier broadcasts real-time SSE updates to connected browser tabs in orgID.
type LiveNotifier func(orgID, kind, sessionID string)

type WorkerConfig struct {
	OnOverage OverageReporter
	OnNotify  LiveNotifier
	Now       func() time.Time
}

// Worker executes SchemaWatch API, migration, and contract compatibility analysis inside a Temporal
// Activity (implementing marketplace.PluginHandler), verifying active SchemaWatch subscription &
// hierarchical enablement, persisting plugin_schemawatch_documents, and reporting metered overage.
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
	return tenant.PluginSchemaWatch
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	sessionID := strings.TrimSpace(env.SessionID)
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        tenant.PluginSchemaWatch,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginSchemaWatch)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		return out, nil
	}
	if exhausted, _, _, _, cerr := w.db.CheckOrgAICredits(ctx, orgID, tenant.PluginSchemaWatch, now); cerr == nil && exhausted {
		return out, nil
	}

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("schemawatch temporal activity hydrate (%s/%s): %v", orgID, sessionID, err)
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
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginSchemaWatch, snap.OwnerEmail, now); !enabled {
			return out, nil
		}
	} else {
		// Enforce hierarchical org / team / squad enablement before synthesizing.
		if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginSchemaWatch, snap.OwnerEmail, now); !enabled {
			return out, nil
		}

		// Enforce subscription TriggerMode (automatically switching to on-demand only
		// once the monthly included check allowance has been reached).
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
			// Check every dispatched session.
		default: // smart_auto: trigger automatically when contract, API, migration, or config paths/patterns are touched.
			if trigger != marketplace.TriggerOnDemand && trigger != marketplace.TriggerBackfill {
				if !SessionTouchesContractPaths(snap) {
					return out, nil
				}
			}
		}
	}

	// Deduplicate already-synthesized revisions unless explicitly triggered on demand.
	pAdmin := tenant.Principal{
		OrgID:  orgID,
		Email:  snap.OwnerEmail,
		Scopes: map[string]bool{tenant.ScopeRead: true},
	}
	if existing, gerr := w.db.GetSchemaWatchDocument(ctx, pAdmin, sessionID); gerr == nil {
		if existing.Status == tenant.SchemaWatchStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			return out, nil
		}
	}

	_ = w.db.UpsertSchemaWatchDocument(ctx, tenant.SchemaWatchDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.SchemaWatchStatusProcessing,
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
	})
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "schemawatch_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "schemawatch_generate", orgID, sessionID)

	genCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	res, err := w.gen.Generate(genCtx, snap)
	cancel()
	if err != nil {
		_ = w.db.UpsertSchemaWatchDocument(ctx, tenant.SchemaWatchDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.SchemaWatchStatusFailed,
			Title:           snap.Title,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			ErrorMessage:    err.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "schemawatch_failed", sessionID)
		}
		return out, err
	}

	sectionsJSON, _ := json.Marshal(res.Structured)
	surfacesJSON, _ := json.Marshal(res.Structured.Surfaces)

	if err := w.db.UpsertSchemaWatchDocument(ctx, tenant.SchemaWatchDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.SchemaWatchStatusReady,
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
		Score:           res.Structured.Score,
		BreakingCount:   res.Structured.Metrics.BreakingChanges,
		MigrationCount:  res.Structured.Metrics.MigrationCount,
		DriftCount:      res.Structured.Metrics.ConfigDriftCount,
		Verdict:         res.Structured.Verdict,
		SurfacesJSON:    string(surfacesJSON),
		TLDR:            res.Structured.TLDR,
		MermaidDiagram:  res.Structured.Diagram.Mermaid,
		SectionsJSON:    string(sectionsJSON),
		Markdown:        res.Markdown,
		UpgradeNotes:    res.UpgradeNotes,
		VertexModel:     res.VertexModel,
		InputTokens:     res.InputTokens,
		OutputTokens:    res.OutputTokens,
	}); err != nil {
		return out, err
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, 1, now)
	out.Processed = true
	if hasActiveSub {
		_, _, overage, updatedSub, uerr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginSchemaWatch, now)
		if uerr == nil && overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	}
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "schemawatch_ready", sessionID)
	}
	return out, nil
}
