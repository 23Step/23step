package lastlook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

// FreeAutoLastLookLimit is the number of pushed/PR sessions that automatically
// receive a free LastLook brief for organizations that have not yet configured LastLook.
const FreeAutoLastLookLimit = 5

// OverageReporter is invoked when a generated LastLook brief exceeds the org's included monthly quota.
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int)

// LiveNotifier broadcasts real-time SSE updates to connected browser tabs in orgID.
type LiveNotifier func(orgID, kind, sessionID string)

type WorkerConfig struct {
	OnOverage    OverageReporter
	OnNotify     LiveNotifier
	Now          func() time.Time
	SelfHostBYOK bool // When true (OSS self-hosted LastLook BYOK), skip Cloud monthly credit limits.
}

// Worker executes LastLook AI brief synthesis inside a Temporal Activity (implementing
// marketplace.PluginHandler), verifying active LastLook subscription & trigger mode,
// persisting plugin_lastlook_documents, and reporting metered usage/overage.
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
	return tenant.PluginLastLook
}

func (w *Worker) failQueuedIfPending(ctx context.Context, orgID, sessionID string, rev int, trigger, reason string) {
	if w == nil || w.db == nil || orgID == "" || sessionID == "" {
		return
	}
	updated, err := w.db.MarkQueuedLastLookFailed(ctx, orgID, sessionID, reason)
	if err != nil {
		log.Printf("lastlook mark queued failed (org=%s session=%s rev=%d trigger=%s): %v", orgID, sessionID, rev, trigger, err)
		return
	}
	if updated {
		log.Printf("lastlook worker marked queued doc failed (org=%s session=%s rev=%d trigger=%s): %s", orgID, sessionID, rev, trigger, reason)
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "lastlook_failed", sessionID)
		}
		return
	}
	log.Printf("lastlook worker skipped (org=%s session=%s rev=%d trigger=%s): %s", orgID, sessionID, rev, trigger, reason)
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	sessionID := strings.TrimSpace(env.SessionID)
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        tenant.PluginLastLook,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		log.Printf("lastlook worker skipped (empty org_id session=%s rev=%d trigger=%s)", sessionID, env.SessionRevision, trigger)
		return out, nil
	}

	now := w.cfg.Now().UTC()
	org, orgErr := w.db.Org(ctx, orgID)
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginLastLook)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	autoTrial := false
	depth := tenant.AnalysisDepthStandard
	if external {
		if hasActiveSub {
			depth = tenant.ResolveAnalysisDepth(tenant.PluginLastLook, env.AnalysisDepth, sub.EffectiveAnalysisDepth())
		} else {
			depth = tenant.ResolveAnalysisDepth(tenant.PluginLastLook, env.AnalysisDepth, tenant.AnalysisDepthStandard)
		}
		creditCost := tenant.PluginCreditCostForDepth(tenant.PluginLastLook, depth)
		if !w.cfg.SelfHostBYOK && orgErr == nil && org.AICreditsExhausted(now, creditCost) {
			w.failQueuedIfPending(ctx, orgID, sessionID, env.SessionRevision, trigger, fmt.Sprintf("Monthly AI credit limit reached (%d / %d credits used) — buy extra credits, upgrade your plan in Billing, or wait for the 1st of next month.", org.EffectiveAICreditsUsed(now), org.PlanAICreditLimit()))
			return out, nil
		}
	} else if err != nil {
		if !errors.Is(err, tenant.ErrNotFound) || orgErr != nil || (!w.cfg.SelfHostBYOK && org.AutoLastLookCount >= FreeAutoLastLookLimit) {
			w.failQueuedIfPending(ctx, orgID, sessionID, env.SessionRevision, trigger, "LastLook is not enabled for this organization.")
			return out, nil
		}
		creditCost := tenant.PluginCreditCostForDepth(tenant.PluginLastLook, depth)
		if !w.cfg.SelfHostBYOK && org.AICreditsExhausted(now, creditCost) {
			w.failQueuedIfPending(ctx, orgID, sessionID, env.SessionRevision, trigger, fmt.Sprintf("Monthly AI credit limit reached (%d / %d credits used) — buy extra credits, upgrade your plan in Billing, or wait for the 1st of next month.", org.EffectiveAICreditsUsed(now), org.PlanAICreditLimit()))
			return out, nil
		}
		autoTrial = true
	} else {
		if !sub.Active(now) {
			w.failQueuedIfPending(ctx, orgID, sessionID, env.SessionRevision, trigger, "LastLook subscription is not active.")
			return out, nil
		}
		depth = tenant.ResolveAnalysisDepth(tenant.PluginLastLook, env.AnalysisDepth, sub.EffectiveAnalysisDepth())
		creditCost := tenant.PluginCreditCostForDepth(tenant.PluginLastLook, depth)
		if !w.cfg.SelfHostBYOK && orgErr == nil && org.AICreditsExhausted(now, creditCost) {
			w.failQueuedIfPending(ctx, orgID, sessionID, env.SessionRevision, trigger, fmt.Sprintf("Monthly AI credit limit reached (%d / %d credits used) — buy extra credits, upgrade your plan in Billing, or wait for the 1st of next month.", org.EffectiveAICreditsUsed(now), org.PlanAICreditLimit()))
			return out, nil
		}
	}
	creditCost := tenant.PluginCreditCostForDepth(tenant.PluginLastLook, depth)

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("lastlook temporal activity hydrate (%s/%s): %v", orgID, sessionID, err)
		w.failQueuedIfPending(ctx, orgID, sessionID, env.SessionRevision, trigger, "Failed to load session snapshot for LastLook synthesis.")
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
		if enabled, reason := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginLastLook, snap.OwnerEmail, now); !enabled {
			if strings.TrimSpace(reason) == "" {
				reason = "LastLook is disabled for this user or team."
			}
			w.failQueuedIfPending(ctx, orgID, sessionID, snap.SessionRevision, trigger, reason)
			return out, nil
		}
	} else if autoTrial {
		// Lever 1: auto-run LastLook for free on the org's first 5 pushed/PR sessions
		// (or allow on-demand runs directly in self-hosted BYOK mode).
		if !w.cfg.SelfHostBYOK && (trigger == marketplace.TriggerBackfill || !SessionEndsWithPushOrPR(snap)) {
			w.failQueuedIfPending(ctx, orgID, sessionID, snap.SessionRevision, trigger, "Enable LastLook in Marketplace to run on sessions without a push or PR.")
			return out, nil
		}
		if w.cfg.SelfHostBYOK && trigger == marketplace.TriggerBackfill {
			return out, nil
		}
	} else {
		// Enforce hierarchical org / team / squad enablement before synthesizing.
		if enabled, reason := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginLastLook, snap.OwnerEmail, now); !enabled {
			if strings.TrimSpace(reason) == "" {
				reason = "LastLook is disabled for this user or team."
			}
			w.failQueuedIfPending(ctx, orgID, sessionID, snap.SessionRevision, trigger, reason)
			return out, nil
		}

		// Enforce subscription TriggerMode for non-on-demand dispatches.
		switch sub.EffectiveTriggerMode(now) {
		case tenant.TriggerModeOnDemand:
			if trigger != marketplace.TriggerOnDemand {
				log.Printf("lastlook worker skipped (org=%s session=%s rev=%d trigger=%s mode=on_demand): automatic triggers disabled while trigger_mode=on_demand", orgID, sessionID, snap.SessionRevision, trigger)
				return out, nil
			}
		case tenant.TriggerModePushOrPR:
			if trigger != marketplace.TriggerOnDemand {
				if !SessionEndsWithPushOrPR(snap) {
					log.Printf("lastlook worker skipped (org=%s session=%s rev=%d trigger=%s mode=push_or_pr): session did not end with git push or PR", orgID, sessionID, snap.SessionRevision, trigger)
					return out, nil
				}
			}
		case tenant.TriggerModeAllSessions:
			// Synthesize every dispatched session.
		default: // smart_auto
			if trigger != marketplace.TriggerOnDemand && trigger != marketplace.TriggerBackfill {
				if snap.StepCount < 2 && snap.TotalTokens == 0 && snap.ScreenshotCount == 0 {
					log.Printf("lastlook worker skipped (org=%s session=%s rev=%d trigger=%s mode=smart_auto): low-signal session (steps=%d tokens=%d screenshots=%d)", orgID, sessionID, snap.SessionRevision, trigger, snap.StepCount, snap.TotalTokens, snap.ScreenshotCount)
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
	if existing, gerr := w.db.GetLastLookDocument(ctx, pAdmin, sessionID); gerr == nil {
		if existing.Status == tenant.LastLookStatusReady && existing.SessionRevision > snap.SessionRevision {
			log.Printf("lastlook worker skipped (org=%s session=%s rev=%d trigger=%s): newer rev=%d already ready", orgID, sessionID, snap.SessionRevision, trigger, existing.SessionRevision)
			return out, nil
		}
		if existing.Status == tenant.LastLookStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			log.Printf("lastlook worker skipped (org=%s session=%s rev=%d trigger=%s): already ready at rev=%d", orgID, sessionID, snap.SessionRevision, trigger, existing.SessionRevision)
			return out, nil
		}
	}

	if uerr := w.db.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.LastLookStatusProcessing,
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
		log.Printf("lastlook upsert processing failed (org=%s session=%s rev=%d trigger=%s): %v", orgID, sessionID, snap.SessionRevision, trigger, uerr)
	}
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "lastlook_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "lastlook_generate", orgID, sessionID)

	snap.AnalysisDepth = depth
	genTimeout := 90 * time.Second
	if depth == tenant.AnalysisDepthDeep {
		genTimeout = 150 * time.Second
	}
	genCtx, cancel := context.WithTimeout(ctx, genTimeout)
	res, err := w.gen.Generate(genCtx, snap)
	cancel()
	if err != nil {
		log.Printf("lastlook worker generate failed (org=%s session=%s rev=%d trigger=%s): %v", orgID, sessionID, snap.SessionRevision, trigger, err)
		_ = w.db.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.LastLookStatusFailed,
			Title:           snap.Title,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			ErrorMessage:    err.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "lastlook_failed", sessionID)
		}
		return out, err
	}

	sectionsJSON, _ := json.Marshal(res.Structured)
	triageJSON, _ := json.Marshal(res.Structured.DiffTriage)

	if err := w.db.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.LastLookStatusReady,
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
		Verdict:         res.Structured.Verdict,
		DiffTriage:      string(triageJSON),
		TLDR:            res.Structured.TLDR,
		MermaidDiagram:  res.Structured.Diagram.Mermaid,
		SectionsJSON:    string(sectionsJSON),
		Markdown:        res.Markdown,
		VertexModel:     res.VertexModel,
		InputTokens:     res.InputTokens,
		OutputTokens:    res.OutputTokens,
	}); err != nil {
		log.Printf("lastlook upsert ready failed (%s/%s): %v", orgID, sessionID, err)
		w.failQueuedIfPending(ctx, orgID, sessionID, snap.SessionRevision, trigger, "Failed to save LastLook document: "+err.Error())
		return out, err
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, creditCost, now)
	if autoTrial {
		_, _ = w.db.IncrementOrgAutoLastLookCount(ctx, orgID)
		out.Processed = true
	} else if hasActiveSub {
		_, _, overage, updatedSub, uerr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginLastLook, now)
		out.Processed = true
		if uerr == nil && overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	} else {
		out.Processed = true
	}
	log.Printf("lastlook worker ready (org=%s session=%s rev=%d trigger=%s verdict=%q model=%s)", orgID, sessionID, snap.SessionRevision, trigger, res.Structured.Verdict, res.VertexModel)
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "lastlook_ready", sessionID)
	}
	return out, nil
}
