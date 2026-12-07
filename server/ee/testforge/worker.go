//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package testforge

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

// OverageReporter is invoked when a generated TestForge suite exceeds the org's included monthly quota.
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int)

// LiveNotifier broadcasts real-time SSE updates to connected browser tabs in orgID.
type LiveNotifier func(orgID, kind, sessionID string)

type WorkerConfig struct {
	OnOverage OverageReporter
	OnNotify  LiveNotifier
	Now       func() time.Time
}

// Worker executes TestForge test-suite synthesis inside a Temporal Activity (implementing
// marketplace.PluginHandler), verifying active TestForge subscription & hierarchical enablement,
// persisting plugin_testforge_documents, and reporting metered usage/overage.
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
	return tenant.PluginTestForge
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	sessionID := strings.TrimSpace(env.SessionID)
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        tenant.PluginTestForge,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginTestForge)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		return out, nil
	}
	fallbackDepth := tenant.AnalysisDepthStandard
	if hasActiveSub {
		fallbackDepth = sub.EffectiveAnalysisDepth()
	}
	depth := tenant.ResolveAnalysisDepth(tenant.PluginTestForge, env.AnalysisDepth, fallbackDepth)
	exhausted, _, _, creditCost, cerr := w.db.CheckOrgAICreditsForDepth(ctx, orgID, tenant.PluginTestForge, depth, now)
	if cerr == nil && exhausted {
		return out, nil
	}
	if creditCost <= 0 {
		creditCost = tenant.PluginCreditCostForDepth(tenant.PluginTestForge, depth)
	}

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("testforge temporal activity hydrate (%s/%s): %v", orgID, sessionID, err)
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
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginTestForge, snap.OwnerEmail, now); !enabled {
			return out, nil
		}
	} else {
		// Enforce hierarchical org / team / squad enablement before synthesizing.
		if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginTestForge, snap.OwnerEmail, now); !enabled {
			return out, nil
		}

		// Enforce subscription TriggerMode (automatically switching to on-demand only
		// once the monthly included suite limit has been reached).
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
			// Synthesize test suite for every dispatched session.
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
	if existing, gerr := w.db.GetTestForgeDocument(ctx, pAdmin, sessionID); gerr == nil {
		if existing.Status == tenant.TestForgeStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			return out, nil
		}
	}

	_ = w.db.UpsertTestForgeDocument(ctx, tenant.TestForgeDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.TestForgeStatusProcessing,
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
		w.cfg.OnNotify(orgID, "testforge_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "testforge_generate", orgID, sessionID)

	snap.AnalysisDepth = depth
	genTimeout := 90 * time.Second
	if depth == tenant.AnalysisDepthDeep {
		genTimeout = 150 * time.Second
	}
	genCtx, cancel := context.WithTimeout(ctx, genTimeout)
	res, err := w.gen.Generate(genCtx, snap)
	cancel()
	if err != nil {
		_ = w.db.UpsertTestForgeDocument(ctx, tenant.TestForgeDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.TestForgeStatusFailed,
			Title:           snap.Title,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			ErrorMessage:    err.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "testforge_failed", sessionID)
		}
		return out, err
	}

	sectionsJSON, _ := json.Marshal(res.Structured)

	if err := w.db.UpsertTestForgeDocument(ctx, tenant.TestForgeDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.TestForgeStatusReady,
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
		Verdict:         res.Structured.Verdict,
		E2ECount:        len(res.Structured.E2ESpecs),
		UnitCount:       len(res.Structured.UnitTests),
		RegressionCount: len(res.Structured.Regressions),
		PrimaryStack:    res.Structured.PrimaryStack,
		TLDR:            res.Structured.TLDR,
		MermaidDiagram:  res.Structured.Diagram.Mermaid,
		SectionsJSON:    string(sectionsJSON),
		PlaywrightSpec:  res.PlaywrightSpec,
		CypressSpec:     res.CypressSpec,
		UnitTestCode:    res.UnitTestCode,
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
		_, _, overage, updatedSub, uerr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginTestForge, now)
		if uerr == nil && overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	}
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "testforge_ready", sessionID)
	}
	return out, nil
}
