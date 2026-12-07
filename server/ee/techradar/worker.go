//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package techradar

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

// Worker executes TechRadar cumulative technology sonar sweeps inside a Temporal Activity
// (implementing marketplace.PluginHandler), verifying active TechRadar subscription &
// hierarchical enablement, merging blips into plugin_techradar_blips, persisting the
// per-session sweep in plugin_techradar_sweeps, and reporting metered usage/overage.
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
	return tenant.PluginTechRadar
}

func (w *Worker) HandleSession(ctx context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	orgID := strings.TrimSpace(env.OrgID)
	sessionID := strings.TrimSpace(env.SessionID)
	trigger := strings.TrimSpace(env.TriggerSource)
	out := marketplace.PluginTaskResult{
		PluginID:        tenant.PluginTechRadar,
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: env.SessionRevision,
	}
	if orgID == "" {
		return out, nil
	}

	now := w.cfg.Now().UTC()
	sub, err := w.db.GetPluginSubscription(ctx, orgID, tenant.PluginTechRadar)
	external := env.ExternalReview
	hasActiveSub := err == nil && sub.Active(now)
	if !external && !hasActiveSub {
		return out, nil
	}
	if exhausted, _, _, _, cerr := w.db.CheckOrgAICredits(ctx, orgID, tenant.PluginTechRadar, now); cerr == nil && exhausted {
		return out, nil
	}

	snap, err := marketplace.HydrateEnvelope(ctx, env, w.objs)
	if err != nil {
		log.Printf("techradar temporal activity hydrate (%s/%s): %v", orgID, sessionID, err)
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
		if enabled, _ := w.db.IsExternalPluginReviewAllowed(ctx, orgID, tenant.PluginTechRadar, snap.OwnerEmail, now); !enabled {
			return out, nil
		}
	} else {
		if enabled, _ := w.db.IsPluginEnabledForUser(ctx, orgID, tenant.PluginTechRadar, snap.OwnerEmail, now); !enabled {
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
	if existing, gerr := w.db.GetTechRadarSweep(ctx, pAdmin, sessionID); gerr == nil {
		if existing.SessionRevision > snap.SessionRevision {
			return out, nil
		}
		if existing.Status == tenant.TechRadarStatusReady && existing.SessionRevision >= snap.SessionRevision && trigger != marketplace.TriggerOnDemand {
			return out, nil
		}
	}

	repoKey := tenant.NormalizeLoreRepoKey(snap.GitRepo, snap.Workspace)
	_ = w.db.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.TechRadarStatusProcessing,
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
		w.cfg.OnNotify(orgID, "techradar_processing", sessionID)
	}
	marketplace.RecordActivityHeartbeat(ctx, "techradar_generate", orgID, sessionID)

	existingDBBlips, _ := w.db.ListOrgTechRadarBlipsForWorker(ctx, orgID)
	existingByKey := make(map[string]tenant.TechRadarBlip, len(existingDBBlips))
	hints := make([]ExistingBlipHint, 0, len(existingDBBlips))
	for _, eb := range existingDBBlips {
		existingByKey[eb.TechKey] = eb
		var repos []string
		_ = json.Unmarshal([]byte(eb.ReposJSON), &repos)
		hints = append(hints, ExistingBlipHint{
			TechKey:       eb.TechKey,
			Name:          eb.Name,
			Quadrant:      eb.Quadrant,
			Ring:          eb.Ring,
			Confidence:    eb.Confidence,
			SessionCount:  eb.SessionCount,
			RepoCount:     eb.RepoCount,
			Repos:         repos,
			MigratingTo:   eb.MigratingTo,
			LastSessionID: eb.LastSessionID,
		})
	}

	genCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	res, err := w.gen.Generate(genCtx, snap, hints)
	cancel()
	if err != nil {
		_ = w.db.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
			OrgID:           orgID,
			SessionID:       sessionID,
			SessionRevision: snap.SessionRevision,
			Status:          tenant.TechRadarStatusFailed,
			Title:           snap.Title,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			RepoKey:         repoKey,
			ErrorMessage:    err.Error(),
		})
		if w.cfg.OnNotify != nil {
			w.cfg.OnNotify(orgID, "techradar_failed", sessionID)
		}
		return out, err
	}

	evByID := make(map[string]RadarEvidenceItem, len(res.Structured.Evidence))
	for _, ev := range res.Structured.Evidence {
		evByID[ev.ID] = ev
	}
	migratingInto := map[string][]string{}
	for _, mp := range res.Structured.Migrations {
		toK := NormalizeTechKey(mp.ToKey)
		migratingInto[toK] = appendUnique(migratingInto[toK], mp.FromName, 6)
	}

	blipsCreated, blipsMoved, blipsUpdated := 0, 0, 0
	nowRFC := now.Format(time.RFC3339)

	for i := range res.Structured.Blips {
		bl := &res.Structured.Blips[i]
		prevBlip, hasPrev := existingByKey[bl.TechKey]

		var prevPayload StoredBlipPayload
		if hasPrev {
			_ = json.Unmarshal([]byte(prevBlip.BlipJSON), &prevPayload)
		}

		// Collect cited evidence for this blip from the current session.
		var curEv []RadarEvidenceItem
		for _, cid := range bl.CiteIDs {
			if ev, ok := evByID[cid]; ok {
				curEv = append(curEv, ev)
			}
		}

		// Merge signals, history, and evidence while respecting visibility boundaries:
		// if upgrading a previously narrower blip to a wider visibility tier, drop older narrower snippets.
		keepPrevDetails := hasPrev && prevBlip.Visibility == snap.Visibility
		var signals []string
		for _, s := range bl.Signals {
			signals = appendUnique(signals, s, 8)
		}
		if keepPrevDetails {
			for _, s := range prevPayload.Signals {
				signals = appendUnique(signals, s, 8)
			}
		}

		seenEv := map[string]bool{}
		var mergedEv []RadarEvidenceItem
		for _, cev := range curEv {
			if cev.ID != "" && !seenEv[cev.ID] {
				seenEv[cev.ID] = true
				mergedEv = append(mergedEv, cev)
			}
		}
		if keepPrevDetails {
			for _, pev := range prevPayload.Evidence {
				if len(mergedEv) >= 8 {
					break
				}
				if pev.ID != "" && !seenEv[pev.ID] {
					seenEv[pev.ID] = true
					mergedEv = append(mergedEv, pev)
				}
			}
		}

		var history []RadarBlipHistoryEntry
		if hasPrev {
			for _, h := range prevPayload.History {
				if !keepPrevDetails {
					h.Note = ""
				}
				history = append(history, h)
			}
		}
		if !hasPrev || prevBlip.LastSessionID != sessionID || prevBlip.Ring != bl.Ring {
			note := clipRunes(bl.Summary, 140)
			history = append([]RadarBlipHistoryEntry{{
				SessionID:  sessionID,
				RepoKey:    repoKey,
				Ring:       bl.Ring,
				Movement:   bl.Movement,
				Confidence: bl.Confidence,
				At:         nowRFC,
				Note:       note,
			}}, history...)
			if len(history) > 12 {
				history = history[:12]
			}
		}

		var migFrom []string
		for _, mf := range migratingInto[bl.TechKey] {
			migFrom = appendUnique(migFrom, mf, 6)
		}
		for _, mf := range prevPayload.MigratingFrom {
			migFrom = appendUnique(migFrom, mf, 6)
		}

		vp := res.Structured.VisualProof
		if len(vp) == 0 && keepPrevDetails {
			vp = prevPayload.VisualProof
		}

		payloadBytes, _ := json.Marshal(StoredBlipPayload{
			Signals:       signals,
			History:       history,
			Evidence:      mergedEv,
			VisualProof:   vp,
			MigratingFrom: migFrom,
		})

		outcome, uerr := w.db.UpsertTechRadarBlip(ctx, tenant.TechRadarBlip{
			OrgID:           orgID,
			TechKey:         bl.TechKey,
			Name:            bl.Name,
			Quadrant:        bl.Quadrant,
			Ring:            bl.Ring,
			PreviousRing:    bl.PreviousRing,
			Movement:        bl.Movement,
			Confidence:      bl.Confidence,
			MigratingTo:     bl.MigratingTo,
			VersionHint:     bl.VersionHint,
			Summary:         bl.Summary,
			OwnerEmail:      snap.OwnerEmail,
			Visibility:      snap.Visibility,
			Discoverability: snap.Discoverability,
			LastSessionID:   sessionID,
			LastRepoKey:     repoKey,
			BlipJSON:        string(payloadBytes),
		})
		if uerr != nil {
			return out, uerr
		}
		bl.Movement = outcome.Movement
		if outcome.PreviousRing != "" {
			bl.PreviousRing = outcome.PreviousRing
		}
		if outcome.Created {
			blipsCreated++
		} else if outcome.RingMoved {
			blipsMoved++
		} else {
			blipsUpdated++
		}
	}

	res.Markdown = CompileSweepMarkdown(snap, res.Structured)
	sweepJSON, _ := json.Marshal(res.Structured)
	if err := w.db.UpsertTechRadarSweep(ctx, tenant.TechRadarSweep{
		OrgID:           orgID,
		SessionID:       sessionID,
		SessionRevision: snap.SessionRevision,
		Status:          tenant.TechRadarStatusReady,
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
		BlipsCreated:    blipsCreated,
		BlipsMoved:      blipsMoved,
		BlipsUpdated:    blipsUpdated,
		MigrationsCount: len(res.Structured.Migrations),
		Summary:         res.Structured.Summary,
		SweepJSON:       string(sweepJSON),
		Markdown:        res.Markdown,
		VertexModel:     res.VertexModel,
		InputTokens:     res.InputTokens,
		OutputTokens:    res.OutputTokens,
	}); err != nil {
		return out, err
	}

	_, _, _, _ = w.db.RecordOrgAICreditUsage(ctx, orgID, 1, now)
	out.Processed = true
	if hasActiveSub {
		_, _, overage, updatedSub, uerr := w.db.RecordPluginDocUsage(ctx, orgID, tenant.PluginTechRadar, now)
		if uerr == nil && overage {
			out.Overage = true
			out.Subscription = updatedSub
			if w.cfg.OnOverage != nil {
				w.cfg.OnOverage(ctx, updatedSub, sessionID, snap.SessionRevision)
			}
		}
	}
	if w.cfg.OnNotify != nil {
		w.cfg.OnNotify(orgID, "techradar_ready", sessionID)
	}
	return out, nil
}
