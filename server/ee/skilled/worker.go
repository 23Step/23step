//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package skilled

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

// OverageReporter reports usage above an org's monthly included skills to Stripe (legacy hook).
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int)

// LiveNotifier broadcasts real-time SSE updates to connected browser tabs in orgID.
type LiveNotifier func(orgID, kind, sessionID string)

type WorkerConfig struct {
	OnOverage OverageReporter
	OnNotify  LiveNotifier
	Now       func() time.Time
}

// Worker executes Skilled on-demand single- or multi-session skill distillation inside
// a Temporal Activity (implementing marketplace.PluginHandler).
// Skilled is strictly on-demand only: auto-completed and backfill triggers are always skipped.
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
	return tenant.PluginSkilled
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	primarySID := strings.TrimSpace(env.SessionID)
	docID := strings.TrimSpace(env.DocID)
	if docID == "" {
		docID = primarySID
	}
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        tenant.PluginSkilled,
		OrgID:           orgID,
		SessionID:       docID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" || docID == "" {
		return out, nil
	}

	// Strictly on-demand only: never run on automatic session completion or backfill.
	if trigger != marketplace.TriggerOnDemand {
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginSkilled)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		return out, nil
	}

	fallbackDepth := tenant.AnalysisDepthStandard
	if hasActiveSub {
		fallbackDepth = sub.EffectiveAnalysisDepth()
	}
	depth := tenant.ResolveAnalysisDepth(tenant.PluginSkilled, env.AnalysisDepth, fallbackDepth)
	creditCost := tenant.PluginCreditCostForDepth(tenant.PluginSkilled, depth)
	if exhausted, _, _, _, cerr := w.db.CheckOrgAICreditsForDepth(ctx, orgID, tenant.PluginSkilled, depth, now); cerr == nil && exhausted {
		return out, nil
	}

	primarySnap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("skilled temporal activity hydrate (%s/%s): %v", orgID, docID, err)
		return out, nil
	}
	if primarySID == "" {
		primarySID = primarySnap.SessionID
	}
	if docID == "" {
		docID = primarySID
	}
	out.SessionID = docID
	out.SessionRevision = primarySnap.SessionRevision

	// Collect all source session IDs (preserving order, deduplicated, capped at MaxSourceSessions).
	sourceIDs := make([]string, 0, len(env.SourceSessionIDs)+1)
	seenSID := map[string]bool{}
	addSID := func(sid string) {
		sid = marketplace.NormalizeBaseSessionID(sid)
		if sid != "" && !seenSID[sid] && len(sourceIDs) < MaxSourceSessions {
			seenSID[sid] = true
			sourceIDs = append(sourceIDs, sid)
		}
	}
	if !external {
		for _, sid := range env.SourceSessionIDs {
			addSID(sid)
		}
	}
	if len(sourceIDs) == 0 {
		addSID(primarySID)
	}

	// Hydrate snapshots for all selected sessions.
	snaps := make([]marketplace.SessionSnapshotV1, 0, len(sourceIDs))
	if external {
		snaps = []marketplace.SessionSnapshotV1{primarySnap}
	} else {
		for _, sid := range sourceIDs {
			if sid == primarySnap.SessionID {
				snaps = append(snaps, primarySnap)
				continue
			}
			extraSnap, _, aerr := marketplace.AssembleSessionSnapshot(ctx, w.db, w.objs, orgID, sid, marketplace.TriggerOnDemand, tenant.PluginSkilled)
			if aerr != nil {
				log.Printf("skilled assemble extra session (%s/%s): %v", orgID, sid, aerr)
				continue
			}
			snaps = append(snaps, extraSnap)
		}
	}
	if len(snaps) == 0 {
		snaps = []marketplace.SessionSnapshotV1{primarySnap}
	}

	ownerEmail := strings.TrimSpace(env.RequestedByEmail)
	if ownerEmail == "" {
		ownerEmail = primarySnap.OwnerEmail
	}
	if external {
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginSkilled, ownerEmail, now); !enabled {
			return out, nil
		}
	} else if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginSkilled, ownerEmail, now); !enabled {
		return out, nil
	}

	// Multi-session skills default to private visibility so private sessions are never over-exposed.
	vis := primarySnap.Visibility
	disc := primarySnap.Discoverability
	if len(snaps) > 1 {
		vis = contract.VisPrivate
		disc = contract.DiscHidden
	}

	totalRuns := 0
	totalSteps := 0
	for _, sn := range snaps {
		totalRuns += sn.RunCount
		totalSteps += sn.StepCount
	}

	customFocus := strings.TrimSpace(env.CustomFocus)
	baseTitle := primarySnap.Title
	if len(snaps) > 1 && customFocus != "" {
		baseTitle = customFocus
	}

	_ = w.db.UpsertSkilledDocument(ctx, tenant.SkilledDocument{
		OrgID:              orgID,
		SessionID:          docID,
		SourceSessionIDs:   sourceIDs,
		SourceSessionCount: len(sourceIDs),
		SessionRevision:    primarySnap.SessionRevision,
		Status:             tenant.SkilledStatusProcessing,
		Title:              baseTitle,
		CustomFocus:        customFocus,
		OwnerEmail:         ownerEmail,
		Visibility:         vis,
		Discoverability:    disc,
		GitRepo:            primarySnap.GitRepo,
		GitBranch:          primarySnap.GitBranch,
		Harness:            primarySnap.Harness,
		ModelName:          primarySnap.Model,
		RunCount:           totalRuns,
		StepCount:          totalSteps,
	})
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "skilled_processing", docID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "skilled_generate", orgID, docID)

	genTimeout := 90 * time.Second
	if depth == tenant.AnalysisDepthDeep {
		genTimeout = 135 * time.Second
	}
	genCtx, cancel := context.WithTimeout(ctx, genTimeout)
	res, gerr := w.gen.Generate(genCtx, snaps, GenerateOptions{
		CustomFocus:   customFocus,
		AnalysisDepth: depth,
	})
	cancel()
	if gerr != nil {
		_ = w.db.UpsertSkilledDocument(ctx, tenant.SkilledDocument{
			OrgID:              orgID,
			SessionID:          docID,
			SourceSessionIDs:   sourceIDs,
			SourceSessionCount: len(sourceIDs),
			SessionRevision:    primarySnap.SessionRevision,
			Status:             tenant.SkilledStatusFailed,
			Title:              baseTitle,
			CustomFocus:        customFocus,
			OwnerEmail:         ownerEmail,
			Visibility:         vis,
			Discoverability:    disc,
			GitRepo:            primarySnap.GitRepo,
			GitBranch:          primarySnap.GitBranch,
			Harness:            primarySnap.Harness,
			ModelName:          primarySnap.Model,
			RunCount:           totalRuns,
			StepCount:          totalSteps,
			ErrorMessage:       gerr.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "skilled_failed", docID)
		}
		return out, gerr
	}

	sectionsJSON, _ := json.Marshal(res.Structured)
	docTitle := strings.TrimSpace(res.Structured.Title)
	if docTitle == "" {
		docTitle = baseTitle
	}

	if uerr := w.db.UpsertSkilledDocument(ctx, tenant.SkilledDocument{
		OrgID:              orgID,
		SessionID:          docID,
		SourceSessionIDs:   sourceIDs,
		SourceSessionCount: len(sourceIDs),
		SessionRevision:    primarySnap.SessionRevision,
		Status:             tenant.SkilledStatusReady,
		SkillName:          res.Structured.SkillName,
		Title:              docTitle,
		Description:        res.Structured.Description,
		RecommendedScope:   res.Structured.RecommendedScope,
		CustomFocus:        customFocus,
		OwnerEmail:         ownerEmail,
		Visibility:         vis,
		Discoverability:    disc,
		GitRepo:            primarySnap.GitRepo,
		GitBranch:          primarySnap.GitBranch,
		Harness:            nonEmpty(res.Structured.DetectedHarness, primarySnap.Harness),
		ModelName:          primarySnap.Model,
		RunCount:           totalRuns,
		StepCount:          totalSteps,
		QualityScore:       res.Structured.QualityScore,
		SkillStepCount:     len(res.Structured.Steps),
		GuardrailCount:     len(res.Structured.Guardrails),
		Verdict:            res.Structured.Verdict,
		Summary:            res.Structured.Summary,
		SectionsJSON:       string(sectionsJSON),
		Markdown:           res.Markdown,
		VertexModel:        res.VertexModel,
		InputTokens:        res.InputTokens,
		OutputTokens:       res.OutputTokens,
	}); uerr != nil {
		log.Printf("skilled temporal activity persist (%s/%s): %v", orgID, docID, uerr)
		return out, uerr
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, creditCost, now)
	out.Processed = true
	if hasActiveSub {
		_, _, overage, updatedSub, merr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginSkilled, now)
		if merr != nil {
			log.Printf("skilled temporal activity meter (%s): %v", orgID, merr)
		} else if overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, docID, primarySnap.SessionRevision)
			}
		}
	}

	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "skilled_ready", docID)
	}
	return out, nil
}
