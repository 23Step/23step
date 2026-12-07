//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package debtradar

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

// OverageReporter is invoked when a generated DebtRadar scan exceeds the org's included monthly quota.
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int)

// LiveNotifier broadcasts real-time SSE updates to connected browser tabs in orgID.
type LiveNotifier func(orgID, kind, sessionID string)

type WorkerConfig struct {
	OnOverage OverageReporter
	OnNotify  LiveNotifier
	Now       func() time.Time
}

// Worker executes DebtRadar pre-merge shortcut & hidden-debt scans inside a Temporal Activity
// (implementing marketplace.PluginHandler), verifying active DebtRadar subscription & hierarchical
// enablement, persisting plugin_debtradar_documents, and reporting metered usage/overage.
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
	return tenant.PluginDebtRadar
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	sessionID := strings.TrimSpace(env.SessionID)
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        tenant.PluginDebtRadar,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginDebtRadar)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		return out, nil
	}
	if exhausted, _, _, _, cerr := w.db.CheckOrgAICredits(ctx, orgID, tenant.PluginDebtRadar, now); cerr == nil && exhausted {
		return out, nil
	}

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("debtradar temporal activity hydrate (%s/%s): %v", orgID, sessionID, err)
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
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginDebtRadar, snap.OwnerEmail, now); !enabled {
			return out, nil
		}
	} else {
		// Enforce hierarchical org / team / squad enablement before synthesizing.
		if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginDebtRadar, snap.OwnerEmail, now); !enabled {
			return out, nil
		}

		// Enforce subscription TriggerMode (automatically switching to on-demand only
		// once the monthly included scan limit has been reached).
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
			// Scan every dispatched session.
		default: // smart_auto
			if trigger != marketplace.TriggerOnDemand && trigger != marketplace.TriggerBackfill {
				if snap.StepCount < 2 && snap.TotalTokens == 0 && snap.ScreenshotCount == 0 {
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
	if existing, gerr := w.db.GetDebtRadarDocument(ctx, pAdmin, sessionID); gerr == nil {
		if existing.Status == tenant.DebtRadarStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			return out, nil
		}
	}

	_ = w.db.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.DebtRadarStatusProcessing,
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
		w.cfg.OnNotify(orgID, "debtradar_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "debtradar_generate", orgID, sessionID)

	genCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	res, err := w.gen.Generate(genCtx, snap)
	cancel()
	if err != nil {
		_ = w.db.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.DebtRadarStatusFailed,
			Title:           snap.Title,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			ErrorMessage:    err.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "debtradar_failed", sessionID)
		}
		return out, err
	}

	sectionsJSON, _ := json.Marshal(res.Structured)
	hotspotsJSON, _ := json.Marshal(res.Structured.Hotspots)

	if err := w.db.UpsertDebtRadarDocument(ctx, tenant.DebtRadarDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.DebtRadarStatusReady,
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
		ShortcutCount:   res.Structured.Metrics.ShortcutCount,
		UnloggedCount:   res.Structured.Metrics.UnloggedConfessionCount,
		PaydownMinutes:  res.Structured.Metrics.EstimatedPaydownMins,
		Verdict:         res.Structured.Verdict,
		HotspotsJSON:    string(hotspotsJSON),
		TLDR:            res.Structured.TLDR,
		MermaidDiagram:  res.Structured.Diagram.Mermaid,
		SectionsJSON:    string(sectionsJSON),
		Markdown:        res.Markdown,
		ChecklistMD:     res.ChecklistMD,
		VertexModel:     res.VertexModel,
		InputTokens:     res.InputTokens,
		OutputTokens:    res.OutputTokens,
	}); err != nil {
		return out, err
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, 1, now)
	out.Processed = true
	if hasActiveSub {
		_, _, overage, updatedSub, uerr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginDebtRadar, now)
		if uerr == nil && overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	}
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "debtradar_ready", sessionID)
	}
	return out, nil
}
