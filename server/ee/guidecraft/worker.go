//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package guidecraft

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

// OverageReporter reports usage above an org's monthly included guides to Stripe.
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int)

// LiveNotifier broadcasts real-time SSE updates to connected browser tabs in orgID.
type LiveNotifier func(orgID, kind, sessionID string)

type WorkerConfig struct {
	OnOverage OverageReporter
	OnNotify  LiveNotifier
	Now       func() time.Time
}

// Worker executes GuideCraft product-guide synthesis inside a Temporal Activity
// (implementing marketplace.PluginHandler), verifying entitlements & RBAC, synthesizing
// the annotated walkthrough, baking share-safe pixel-redacted JPEGs into object storage,
// persisting plugin_guidecraft_documents, and reporting metered usage/overage.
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
	return tenant.PluginGuideCraft
}

// BakeAndStoreGuideRedactions generates and stores irreversible share-safe pixel-redacted
// JPEG copies for every visual step in sg.Steps, returning the JSON map persisted in
// plugin_guidecraft_documents.redacted_frames_json.
func BakeAndStoreGuideRedactions(ctx context.Context, objs marketplace.ObjectReader, orgID, sessionID string, rev int, kfs []marketplace.SnapshotKeyframe, sg *StructuredGuide) string {
	if sg == nil || objs == nil || len(sg.Steps) == 0 {
		return "{}"
	}
	kfByKey := make(map[string]marketplace.SnapshotKeyframe, len(kfs))
	for _, kf := range kfs {
		kfByKey[auditplugins.FrameRefKey(kf.RunID, kf.BranchID, kf.Seq)] = kf
	}

	outMap := make(map[string]string, len(sg.Steps))
	for i := range sg.Steps {
		st := &sg.Steps[i]
		if st.RunID == "" || st.Seq < 1 {
			continue
		}
		refKey := auditplugins.FrameRefKey(st.RunID, st.BranchID, st.Seq)
		var rawBytes []byte
		if kf, ok := kfByKey[refKey]; ok && kf.JPEGBase64 != "" {
			rawBytes, _ = base64.StdEncoding.DecodeString(kf.JPEGBase64)
		}
		if len(rawBytes) == 0 {
			rawBytes, _ = objs.ReadThumbJPEG(ctx, st.RunID, st.BranchID, st.Seq)
		}
		if len(rawBytes) == 0 {
			continue
		}
		boxes := st.PIIBoxes
		if len(boxes) == 0 {
			boxes = []auditplugins.NormalizedBox{{X: 0.91, Y: 0.005, W: 0.085, H: 0.068, Tag: "Account chrome"}}
		}
		baked, err := auditplugins.BakeRedactedJPEG(rawBytes, boxes)
		if err != nil || len(baked) == 0 {
			continue
		}
		objKey := auditplugins.RedactedObjectKey(PluginGuideCraft, orgID, sessionID, rev, st.RunID, st.BranchID, st.Seq)
		if err := objs.PutOverflow(ctx, objKey, baked); err == nil {
			st.RedactedKey = objKey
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
		PluginID:        tenant.PluginGuideCraft,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginGuideCraft)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		return out, nil
	}
	if exhausted, _, _, _, cerr := w.db.CheckOrgAICredits(ctx, orgID, tenant.PluginGuideCraft, now); cerr == nil && exhausted {
		return out, nil
	}

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("guidecraft temporal activity hydrate (%s/%s): %v", orgID, sessionID, err)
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
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginGuideCraft, snap.OwnerEmail, now); !enabled {
			return out, nil
		}
	} else {
		if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginGuideCraft, snap.OwnerEmail, now); !enabled {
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
	if existing, gerr := w.db.GetGuideCraftDocument(ctx, pAdmin, sessionID); gerr == nil {
		if existing.Status == tenant.GuideCraftStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			return out, nil
		}
	}

	_ = w.db.UpsertGuideCraftDocument(ctx, tenant.GuideCraftDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.GuideCraftStatusProcessing,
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
		w.cfg.OnNotify(orgID, "guidecraft_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "guidecraft_generate", orgID, sessionID)

	genCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	res, gerr := w.gen.Generate(genCtx, snap)
	cancel()
	if gerr != nil {
		_ = w.db.UpsertGuideCraftDocument(ctx, tenant.GuideCraftDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.GuideCraftStatusFailed,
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
			w.cfg.OnNotify(orgID, "guidecraft_failed", sessionID)
		}
		return out, gerr
	}

	redactedJSON := BakeAndStoreGuideRedactions(ctx, w.objs, orgID, sessionID, snap.SessionRevision, snap.Keyframes, &res.Structured)
	sectionsJSON, _ := json.Marshal(res.Structured)

	docTitle := strings.TrimSpace(res.Structured.GuideTitle)
	if docTitle == "" {
		docTitle = snap.Title
	}

	if uerr := w.db.UpsertGuideCraftDocument(ctx, tenant.GuideCraftDocument{
		OrgID:              orgID,
		SessionID:          sessionID,
		SessionRevision:    snap.SessionRevision,
		Status:             tenant.GuideCraftStatusReady,
		Title:              docTitle,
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
		ReadinessScore:     res.Structured.ReadinessScore,
		GuideStepCount:     len(res.Structured.Steps),
		Audience:           res.Structured.Audience,
		Verdict:            res.Structured.Verdict,
		Summary:            res.Structured.Summary,
		SectionsJSON:       string(sectionsJSON),
		Markdown:           res.Markdown,
		EmbedHTML:          res.EmbedHTML,
		RedactedFramesJSON: redactedJSON,
		VertexModel:        res.VertexModel,
		InputTokens:        res.InputTokens,
		OutputTokens:       res.OutputTokens,
	}); uerr != nil {
		log.Printf("guidecraft temporal activity persist (%s/%s): %v", orgID, sessionID, uerr)
		return out, uerr
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, 1, now)
	out.Processed = true
	if hasActiveSub {
		_, _, overage, updatedSub, merr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginGuideCraft, now)
		if merr != nil {
			log.Printf("guidecraft temporal activity meter (%s): %v", orgID, merr)
		} else if overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	}

	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "guidecraft_ready", sessionID)
	}
	return out, nil
}
