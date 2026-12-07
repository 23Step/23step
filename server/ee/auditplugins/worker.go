//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package auditplugins

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

// OverageReporter reports usage above an org's monthly included scans/attestations to Stripe.
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int)

// LiveNotifier broadcasts real-time SSE updates to connected browser tabs in orgID.
type LiveNotifier func(orgID, kind, sessionID string)

type WorkerConfig struct {
	OnOverage OverageReporter
	OnNotify  LiveNotifier
	Now       func() time.Time
}

// Worker executes Aegis security or Attest compliance synthesis inside a Temporal Activity
// (implementing marketplace.PluginHandler), verifying entitlements & RBAC, synthesizing the
// structured audit, baking share-safe pixel-redacted JPEGs into object storage, persisting
// plugin_audit_documents, and reporting metered usage/overage.
type Worker struct {
	pluginID string
	db       *tenant.DB
	objs     marketplace.ObjectReader
	gen      *Generator
	cfg      WorkerConfig
}

func NewWorker(pluginID string, db *tenant.DB, objs marketplace.ObjectReader, gen *Generator, cfg WorkerConfig) *Worker {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if pid != PluginAttest {
		pid = PluginAegis
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if gen == nil {
		gen = NewGenerator(pid, VertexConfig{})
	}
	return &Worker{
		pluginID: pid,
		db:       db,
		objs:     objs,
		gen:      gen,
		cfg:      cfg,
	}
}

func (w *Worker) PluginID() string {
	return w.pluginID
}

// BakeAndStoreSessionRedactions generates and stores irreversible share-safe pixel-redacted
// JPEG copies for every visual keyframe in sa.VisualEvidence, returning the JSON map
// persisted in plugin_audit_documents.redacted_frames_json.
func BakeAndStoreSessionRedactions(ctx context.Context, objs marketplace.ObjectReader, pluginID, orgID, sessionID string, rev int, kfs []marketplace.SnapshotKeyframe, sa *StructuredAudit) string {
	if sa == nil || objs == nil || len(sa.VisualEvidence) == 0 {
		return "{}"
	}
	kfByKey := make(map[string]marketplace.SnapshotKeyframe, len(kfs))
	for _, kf := range kfs {
		kfByKey[FrameRefKey(kf.RunID, kf.BranchID, kf.Seq)] = kf
	}

	outMap := make(map[string]string, len(sa.VisualEvidence))
	for i := range sa.VisualEvidence {
		vf := &sa.VisualEvidence[i]
		refKey := FrameRefKey(vf.RunID, vf.BranchID, vf.Seq)
		var rawBytes []byte
		if kf, ok := kfByKey[refKey]; ok && kf.JPEGBase64 != "" {
			rawBytes, _ = base64.StdEncoding.DecodeString(kf.JPEGBase64)
		}
		if len(rawBytes) == 0 {
			rawBytes, _ = objs.ReadThumbJPEG(ctx, vf.RunID, vf.BranchID, vf.Seq)
		}
		if len(rawBytes) == 0 {
			continue
		}
		baked, err := BakeRedactedJPEG(rawBytes, vf.PIIBoxes)
		if err != nil || len(baked) == 0 {
			continue
		}
		objKey := RedactedObjectKey(pluginID, orgID, sessionID, rev, vf.RunID, vf.BranchID, vf.Seq)
		if err := objs.PutOverflow(ctx, objKey, baked); err == nil {
			vf.RedactedKey = objKey
			outMap[refKey] = objKey
		}
	}
	rawMap, err := json.Marshal(outMap)
	if err != nil {
		return "{}"
	}
	return string(rawMap)
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	sessionID := strings.TrimSpace(env.SessionID)
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        w.pluginID,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, w.pluginID)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		return out, nil
	}
	fallbackDepth := tenant.AnalysisDepthStandard
	if hasActiveSub {
		fallbackDepth = sub.EffectiveAnalysisDepth()
	}
	depth := tenant.ResolveAnalysisDepth(w.pluginID, env.AnalysisDepth, fallbackDepth)
	exhausted, _, _, creditCost, cerr := w.db.CheckOrgAICreditsForDepth(ctx, orgID, w.pluginID, depth, now)
	if cerr == nil && exhausted {
		return out, nil
	}
	if creditCost <= 0 {
		creditCost = tenant.PluginCreditCostForDepth(w.pluginID, depth)
	}

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("%s temporal activity hydrate (%s/%s): %v", w.pluginID, orgID, sessionID, err)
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
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, w.pluginID, snap.OwnerEmail, now); !enabled {
			return out, nil
		}
	} else {
		if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, w.pluginID, snap.OwnerEmail, now); !enabled {
			return out, nil
		}

		switch sub.EffectiveTriggerMode(now) {
		case tenant.TriggerModeOnDemand:
			if trigger != marketplace.TriggerOnDemand {
				return out, nil
			}
		case tenant.TriggerModePushOrPR:
			if trigger != marketplace.TriggerOnDemand && !lastlook.SessionEndsWithPushOrPR(snap) {
				return out, nil
			}
		case tenant.TriggerModeAllSessions:
			// Synthesize every dispatched session.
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
	if existing, gerr := w.db.GetAuditDocument(ctx, pAdmin, w.pluginID, sessionID); gerr == nil {
		if existing.Status == tenant.LastLookStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			return out, nil
		}
	}

	_ = w.db.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID:           orgID,
		PluginID:        w.pluginID,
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
	})
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, w.pluginID+"_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, w.pluginID+"_generate", orgID, sessionID)

	snap.AnalysisDepth = depth
	genTimeout := 90 * time.Second
	if depth == tenant.AnalysisDepthDeep {
		genTimeout = 150 * time.Second
	}
	genCtx, cancel := context.WithTimeout(ctx, genTimeout)
	res, gerr := w.gen.Generate(genCtx, snap)
	cancel()
	if gerr != nil {
		_ = w.db.UpsertAuditDocument(ctx, tenant.AuditDocument{
			OrgID:           orgID,
			PluginID:        w.pluginID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.LastLookStatusFailed,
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
			ErrorMessage:    gerr.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, w.pluginID+"_failed", sessionID)
		}
		return out, gerr
	}

	redactedJSON := BakeAndStoreSessionRedactions(ctx, w.objs, w.pluginID, orgID, sessionID, snap.SessionRevision, snap.Keyframes, &res.Structured)

	sectionsJSON, _ := json.Marshal(res.Structured)
	frameworksJSON, _ := json.Marshal(res.Structured.Frameworks)

	if uerr := w.db.UpsertAuditDocument(ctx, tenant.AuditDocument{
		OrgID:              orgID,
		PluginID:           w.pluginID,
		SessionID:          sessionID,
		SessionRevision:    snap.SessionRevision,
		Status:             tenant.LastLookStatusReady,
		Title:              snap.Title,
		Verdict:            res.Structured.Verdict,
		Score:              res.Structured.Score,
		Summary:            res.Structured.Summary,
		FrameworksJSON:     string(frameworksJSON),
		SectionsJSON:       string(sectionsJSON),
		Markdown:           res.Markdown,
		AttestationJSON:    res.AttestationJSON,
		RedactedFramesJSON: redactedJSON,
		OwnerEmail:         snap.OwnerEmail,
		Visibility:         snap.Visibility,
		Discoverability:    snap.Discoverability,
		GitRepo:            snap.GitRepo,
		GitBranch:          snap.GitBranch,
		Harness:            snap.Harness,
		ModelName:          snap.Model,
		VertexModel:        res.VertexModel,
		RunCount:           snap.RunCount,
		StepCount:          snap.StepCount,
		ScreenshotCount:    snap.ScreenshotCount,
		InputTokens:        res.InputTokens,
		OutputTokens:       res.OutputTokens,
	}); uerr != nil {
		log.Printf("%s temporal activity persist (%s/%s): %v", w.pluginID, orgID, sessionID, uerr)
		return out, uerr
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, creditCost, now)
	out.Processed = true
	if hasActiveSub {
		_, _, overage, updatedSub, merr := w.db.RecordPluginDocUsage(ctx, orgID, w.pluginID, now)
		if merr != nil {
			log.Printf("%s temporal activity meter (%s): %v", w.pluginID, orgID, merr)
		} else if overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	}

	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, w.pluginID+"_ready", sessionID)
	}
	return out, nil
}
