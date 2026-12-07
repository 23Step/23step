//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package shiplog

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

// OverageReporter is invoked when a generated ShipLog release exceeds the org's included monthly quota.
type OverageReporter func(ctx context.Context, sub tenant.PluginSubscription, sessionID string, revision int)

// LiveNotifier broadcasts real-time SSE updates to connected browser tabs in orgID.
type LiveNotifier func(orgID, kind, sessionID string)

type WorkerConfig struct {
	OnOverage OverageReporter
	OnNotify  LiveNotifier
	Now       func() time.Time
}

// Worker executes ShipLog multi-audience release note synthesis inside a Temporal Activity
// (implementing marketplace.PluginHandler), baking share-safe cleaned visual launch highlights,
// persisting plugin_shiplog_documents, and reporting metered usage/overage.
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
	return tenant.PluginShipLog
}

func (w *Worker) bakeCleanedVisualHighlights(ctx context.Context, orgID, sessionID string, rev int, snap marketplace.SessionSnapshotV1, items []VisualLaunchItem) map[string]string {
	out := map[string]string{}
	if w.objs == nil || len(items) == 0 {
		return out
	}
	rawByRef := map[string][]byte{}
	for _, kf := range snap.Keyframes {
		if kf.JPEGBase64 == "" {
			continue
		}
		if decoded, err := base64.StdEncoding.DecodeString(kf.JPEGBase64); err == nil && len(decoded) > 0 {
			rawByRef[auditplugins.FrameRefKey(kf.RunID, kf.BranchID, kf.Seq)] = decoded
		}
	}
	for _, vh := range items {
		ref := auditplugins.FrameRefKey(vh.RunID, vh.BranchID, vh.Seq)
		raw := rawByRef[ref]
		if len(raw) == 0 {
			raw, _ = w.objs.ReadThumbJPEG(ctx, vh.RunID, vh.BranchID, vh.Seq)
		}
		if len(raw) == 0 {
			continue
		}
		boxes := vh.PIIBoxes
		if len(boxes) == 0 {
			boxes = []auditplugins.NormalizedBox{{X: 0.91, Y: 0.005, W: 0.085, H: 0.068, Tag: "Account chrome"}}
		}
		baked, err := auditplugins.BakeRedactedJPEG(raw, boxes)
		if err != nil || len(baked) == 0 {
			continue
		}
		objKey := auditplugins.RedactedObjectKey(tenant.PluginShipLog, orgID, sessionID, rev, vh.RunID, vh.BranchID, vh.Seq)
		if perr := w.objs.PutOverflow(ctx, objKey, baked); perr == nil {
			out[ref] = objKey
		}
	}
	return out
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	sessionID := strings.TrimSpace(env.SessionID)
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        tenant.PluginShipLog,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginShipLog)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		return out, nil
	}
	if exhausted, _, _, _, cerr := w.db.CheckOrgAICredits(ctx, orgID, tenant.PluginShipLog, now); cerr == nil && exhausted {
		return out, nil
	}

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("shiplog temporal activity hydrate (%s/%s): %v", orgID, sessionID, err)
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
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginShipLog, snap.OwnerEmail, now); !enabled {
			return out, nil
		}
	} else {
		if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginShipLog, snap.OwnerEmail, now); !enabled {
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
	if existing, gerr := w.db.GetShipLogDocument(ctx, pAdmin, sessionID); gerr == nil {
		if existing.Status == tenant.ShipLogStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			return out, nil
		}
	}

	repoKey := tenant.NormalizeLoreRepoKey(snap.GitRepo, snap.Workspace)
	_ = w.db.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.ShipLogStatusProcessing,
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
		w.cfg.OnNotify(orgID, "shiplog_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "shiplog_generate", orgID, sessionID)

	genCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	res, err := w.gen.Generate(genCtx, snap)
	cancel()
	if err != nil {
		_ = w.db.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.ShipLogStatusFailed,
			Title:           snap.Title,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			RepoKey:         repoKey,
			ErrorMessage:    err.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "shiplog_failed", sessionID)
		}
		return out, err
	}

	redactedMap := w.bakeCleanedVisualHighlights(ctx, orgID, sessionID, snap.SessionRevision, snap, res.Structured.VisualHighlights)
	redactedJSON, _ := json.Marshal(redactedMap)
	sectionsJSON, _ := json.Marshal(res.Structured)

	if err := w.db.UpsertShipLogDocument(ctx, tenant.ShipLogDocument{
		OrgID:               orgID,
		SessionID:           sessionID,
		SessionRevision:     snap.SessionRevision,
		Status:              tenant.ShipLogStatusReady,
		Title:               snap.Title,
		ReleaseHeadline:     res.Structured.ReleaseHeadline,
		VersionTag:          res.Structured.VersionTag,
		ChangeKind:          res.Structured.ChangeKind,
		PushedOrPR:          res.Structured.ShippedViaPushOrPR,
		OwnerEmail:          snap.OwnerEmail,
		Visibility:          snap.Visibility,
		Discoverability:     snap.Discoverability,
		RepoKey:             repoKey,
		GitRepo:             snap.GitRepo,
		GitBranch:           snap.GitBranch,
		Harness:             snap.Harness,
		ModelName:           snap.Model,
		RunCount:            snap.RunCount,
		StepCount:           snap.StepCount,
		ScreenshotCount:     snap.ScreenshotCount,
		HighlightCount:      len(res.Structured.Customer.WhatsNew),
		BreakingCount:       len(res.Structured.Engineering.BreakingChanges),
		Summary:             res.Structured.Summary,
		MermaidDiagram:      res.Structured.Diagram.Mermaid,
		SectionsJSON:        string(sectionsJSON),
		CustomerMarkdown:    res.CustomerMarkdown,
		EnablementMarkdown:  res.EnablementMarkdown,
		EngineeringMarkdown: res.EngineeringMarkdown,
		Markdown:            res.Markdown,
		RedactedFramesJSON:  string(redactedJSON),
		VertexModel:         res.VertexModel,
		InputTokens:         res.InputTokens,
		OutputTokens:        res.OutputTokens,
	}); err != nil {
		return out, err
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, 1, now)
	out.Processed = true
	if hasActiveSub {
		_, _, overage, updatedSub, uerr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginShipLog, now)
		if uerr == nil && overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	}
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "shiplog_ready", sessionID)
	}
	return out, nil
}
