package api

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

const progressCalibrationTTL = 45 * time.Second

type orgProgressCalibration struct {
	samples []tenant.ProgressSample
	at      time.Time
}

type liveRunEstimate struct {
	Pct          int
	EstSteps     int
	EstSecs      int
	ActionsAtEst int
	UpdatedAt    time.Time
}

type liveProgressEstimate struct {
	Progress        int
	ProgressCeiling int
	Source          string
	Label           string
	Detail          string
	PlanDone        int
	PlanTotal       int
	WorkSteps       int
	ExpectedSteps   int
	ExpectedMS      int64
	ETASeconds      int
}

type progressInput struct {
	Finalized        bool
	IsBackground     bool
	Stage            string
	ThinkingLevel    string
	Model            string
	Harness          string
	Prompt           string
	LatestNote       string
	DurationMS       int64
	ThoughtCount     int
	LogicalToolCount int
	CommandCount     int
	FrameCount       int
	OutputTokens     int64
	EditCount        int
	VerifyCount      int
	LastVerifyPassed bool
	LastActionFailed bool
	HasResponse      bool
	PlanTotal        int
	PlanDone         int
	PlanActive       int
	PlanStepTitle    string
	ActionsSincePlan int
	HasAIEstimate    bool
	AIEstimatePct    int
	AIEstimatedSteps int
	AIEstimatedSecs  int
	ActionsSinceEst  int
	HubEstimate        liveRunEstimate
	HasHubEstimate     bool
	DisableAIEstimates bool
	Calibration        []tenant.ProgressSample
}

type weightedScalar struct {
	val    float64
	weight float64
}

func (c *stepRunCache) getProgressCal(orgID string, now time.Time) ([]tenant.ProgressSample, bool) {
	if c == nil || orgID == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.progressCal[orgID]
	if !ok || now.Sub(entry.at) > progressCalibrationTTL {
		return nil, false
	}
	return entry.samples, true
}

func (c *stepRunCache) putProgressCal(orgID string, samples []tenant.ProgressSample, now time.Time) {
	if c == nil || orgID == "" {
		return
	}
	cp := make([]tenant.ProgressSample, len(samples))
	copy(cp, samples)
	c.mu.Lock()
	if c.progressCal == nil {
		c.progressCal = make(map[string]orgProgressCalibration)
	}
	c.progressCal[orgID] = orgProgressCalibration{samples: cp, at: now}
	c.mu.Unlock()
}

func (c *stepRunCache) invalidateProgressCal(orgID string) {
	if c == nil || orgID == "" {
		return
	}
	c.mu.Lock()
	delete(c.progressCal, orgID)
	c.mu.Unlock()
}

func (s *Server) loadProgressCalibration(ctx context.Context, orgID string, now time.Time) []tenant.ProgressSample {
	if s == nil || s.accounts == nil || orgID == "" {
		return nil
	}
	if s.runCache != nil {
		if cached, ok := s.runCache.getProgressCal(orgID, now); ok {
			return cached
		}
	}
	samples, err := s.accounts.CollectProgressSamples(ctx, orgID, 240)
	if err != nil {
		return nil
	}
	if s.runCache != nil {
		s.runCache.putProgressCal(orgID, samples, now)
	}
	return samples
}

func (h *liveHub) setRunEstimate(runID string, pct, estSteps, estSecs, actionsAtEst int) {
	if h == nil || runID == "" {
		return
	}
	if pct <= 0 && estSteps <= 0 && estSecs <= 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	cur, exists := h.runEstimates[runID]
	if !exists {
		if h.runEstimates == nil {
			h.runEstimates = make(map[string]liveRunEstimate)
		}
		h.estOrder = append(h.estOrder, runID)
		if len(h.estOrder) > 512 {
			evict := h.estOrder[0]
			h.estOrder = h.estOrder[1:]
			delete(h.runEstimates, evict)
		}
	}
	if pct >= 1 && pct <= 99 {
		cur.Pct = pct
		if actionsAtEst >= 0 {
			cur.ActionsAtEst = actionsAtEst
		}
	}
	if estSteps >= 1 && estSteps <= 500 {
		cur.EstSteps = estSteps
	}
	if estSecs >= 3 && estSecs <= 14400 {
		cur.EstSecs = estSecs
	}
	cur.UpdatedAt = time.Now().UTC()
	h.runEstimates[runID] = cur
}

func (h *liveHub) getRunEstimate(runID string) (liveRunEstimate, bool) {
	if h == nil || runID == "" {
		return liveRunEstimate{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	est, ok := h.runEstimates[runID]
	return est, ok
}

func summarizeTracesAndCommandsForProgress(traces []tenant.TraceEvent, cmds []tenant.Command) (logicalTools, edits, verifies int, lastVerifyPassed, lastActionFailed bool, plan contract.PlanProgress, actionsSincePlan int, aiSig contract.AIEstimateSignal, hasAISig bool, actionsSinceEst int) {
	var toolCalls, toolResults int
	var lastToolVerify bool
	var hasExplicitPlan bool
	var taskAccum contract.TaskPlanAccum

	for _, c := range cmds {
		isVer := contract.IsVerifyCommand(c.Command)
		if isVer {
			verifies++
		}
		if c.ExitCode != nil && *c.ExitCode != 0 {
			lastActionFailed = true
			if isVer {
				lastVerifyPassed = false
			}
		} else if c.ExitCode != nil && *c.ExitCode == 0 {
			lastActionFailed = false
			if isVer {
				lastVerifyPassed = true
			}
		}
	}

	for _, ev := range traces {
		switch ev.Kind {
		case "thought":
			if plan.Valid {
				actionsSincePlan++
			}
			if hasAISig {
				actionsSinceEst++
			}
			if sig, ok := contract.ParseAIEstimateText(ev.Text, false); ok {
				hasAISig = true
				actionsSinceEst = 0
				if sig.HasPct {
					aiSig.HasPct = true
					aiSig.Pct = sig.Pct
				}
				if sig.HasSteps {
					aiSig.HasSteps = true
					aiSig.EstimatedSteps = sig.EstimatedSteps
				}
				if sig.HasDuration {
					aiSig.HasDuration = true
					aiSig.EstimatedSeconds = sig.EstimatedSeconds
				}
				if sig.HasInlinePlan && !hasExplicitPlan {
					plan = contract.PlanProgress{
						Total:  sig.PlanTotal,
						Done:   sig.PlanDone,
						Active: 1,
						Valid:  true,
					}
					actionsSincePlan = 0
				}
			}
		case "tool_call":
			toolCalls++
			if contract.IsEditToolName(ev.ToolName) {
				edits++
			}
			isVer := contract.IsShellToolName(ev.ToolName) && contract.IsVerifyCommand(ev.Args)
			lastToolVerify = isVer
			if isVer {
				verifies++
			}
			if pp, ok := contract.ParsePlanToolCall(ev.ToolName, ev.Args); ok && pp.Valid {
				hasExplicitPlan = true
				plan = pp
				actionsSincePlan = 0
			} else if pp, ok := taskAccum.Observe(ev.ToolName, ev.Args); ok && pp.Valid && !hasExplicitPlan {
				plan = pp
				actionsSincePlan = 0
			} else {
				if plan.Valid {
					actionsSincePlan++
				}
				if hasAISig {
					actionsSinceEst++
				}
			}
			if contract.IsTraceErrorStatus(ev.Status) {
				lastActionFailed = true
				if isVer {
					lastVerifyPassed = false
				}
			}
		case "tool_result":
			toolResults++
			isVer := lastToolVerify || (contract.IsShellToolName(ev.ToolName) && contract.IsVerifyCommand(ev.Args))
			lastToolVerify = false
			if contract.IsTraceErrorStatus(ev.Status) {
				lastActionFailed = true
				if isVer {
					lastVerifyPassed = false
				}
			} else {
				lastActionFailed = false
				if isVer || (verifies > 0 && contract.IsShellToolName(ev.ToolName) && strings.Contains(strings.ToLower(ev.Result), "pass")) {
					lastVerifyPassed = true
				}
			}
		}
	}
	if toolCalls >= toolResults {
		logicalTools = toolCalls
	} else {
		logicalTools = toolResults
	}
	return
}

func computeLiveProgress(in progressInput) liveProgressEstimate {
	workSteps := in.ThoughtCount + in.LogicalToolCount + in.CommandCount + in.FrameCount
	if workSteps < 0 {
		workSteps = 0
	}

	if in.DisableAIEstimates {
		in.PlanTotal = 0
		in.PlanDone = 0
		in.PlanActive = 0
		in.PlanStepTitle = ""
		in.ActionsSincePlan = 0
		in.HasAIEstimate = false
		in.AIEstimatePct = 0
		in.AIEstimatedSteps = 0
		in.AIEstimatedSecs = 0
		in.ActionsSinceEst = 0
		in.LatestNote = ""
		in.HubEstimate = liveRunEstimate{}
		in.HasHubEstimate = false
	}

	if in.Finalized {
		src := "telemetry"
		if in.PlanTotal >= 2 {
			src = "ai_plan"
		} else if in.HasAIEstimate || in.HasHubEstimate {
			src = "ai_estimate"
		} else if len(in.Calibration) >= 2 {
			src = "dashboard"
		}
		return liveProgressEstimate{
			Progress:        100,
			ProgressCeiling: 100,
			Source:          src,
			Label:           "Completed",
			PlanDone:        in.PlanTotal,
			PlanTotal:       in.PlanTotal,
			WorkSteps:       workSteps,
			ExpectedSteps:   workSteps,
			ExpectedMS:      maxInt64(0, in.DurationMS),
		}
	}

	planTotal := in.PlanTotal
	planDone := in.PlanDone
	planActive := in.PlanActive
	planTitle := in.PlanStepTitle
	actionsSincePlan := in.ActionsSincePlan

	aiPct := 0
	aiSteps := 0
	aiSecs := 0
	actionsSinceEst := in.ActionsSinceEst
	hasExplicitAI := false

	if in.HasAIEstimate {
		if in.AIEstimatePct > 0 {
			aiPct = in.AIEstimatePct
			hasExplicitAI = true
		}
		if in.AIEstimatedSteps > 0 {
			aiSteps = in.AIEstimatedSteps
			hasExplicitAI = true
		}
		if in.AIEstimatedSecs > 0 {
			aiSecs = in.AIEstimatedSecs
			hasExplicitAI = true
		}
	}

	if note := strings.TrimSpace(in.LatestNote); note != "" {
		if sig, ok := contract.ParseAIEstimateText(note, true); ok {
			if sig.HasPct {
				aiPct = sig.Pct
				actionsSinceEst = 0
				hasExplicitAI = true
			}
			if sig.HasSteps {
				aiSteps = sig.EstimatedSteps
				hasExplicitAI = true
			}
			if sig.HasDuration {
				aiSecs = sig.EstimatedSeconds
				hasExplicitAI = true
			}
			if sig.HasInlinePlan && planTotal < 2 {
				planTotal = sig.PlanTotal
				planDone = sig.PlanDone
				planActive = 1
				actionsSincePlan = 0
			}
		}
	}

	if in.HasHubEstimate {
		if in.HubEstimate.Pct > 0 {
			aiPct = in.HubEstimate.Pct
			if in.HubEstimate.ActionsAtEst > 0 && workSteps >= in.HubEstimate.ActionsAtEst {
				actionsSinceEst = workSteps - in.HubEstimate.ActionsAtEst
			} else {
				actionsSinceEst = 0
			}
			hasExplicitAI = true
		}
		if in.HubEstimate.EstSteps > 0 {
			aiSteps = in.HubEstimate.EstSteps
			hasExplicitAI = true
		}
		if in.HubEstimate.EstSecs > 0 {
			aiSecs = in.HubEstimate.EstSecs
			hasExplicitAI = true
		}
	}

	matchedSamples, scopeDesc := selectCalibrationBucket(in.Calibration, in.Model, in.ThinkingLevel, in.Harness, in.IsBackground)
	hasDashboard := len(matchedSamples) >= 2

	promptFactor := promptComplexityFactor(in.Prompt)
	bgFactor := 1.0
	if in.IsBackground {
		bgFactor = 0.78
	}
	priorScale := promptFactor * bgFactor

	priorStepAnchors, priorDurAnchors := coldStartPriorAnchors(in.ThinkingLevel)
	stepPoints := make([]weightedScalar, 0, len(priorStepAnchors)+len(matchedSamples)+6)
	durPoints := make([]weightedScalar, 0, len(priorDurAnchors)+len(matchedSamples)+6)

	const priorTotalWeight = 5.0
	anchorW := priorTotalWeight / float64(len(priorStepAnchors))
	for i := range priorStepAnchors {
		stepPoints = append(stepPoints, weightedScalar{
			val:    math.Max(2.0, priorStepAnchors[i]*priorScale),
			weight: anchorW,
		})
		durPoints = append(durPoints, weightedScalar{
			val:    math.Max(6000.0, priorDurAnchors[i]*priorScale),
			weight: anchorW,
		})
	}

	for idx, s := range matchedSamples {
		w := 1.0
		if idx < 25 {
			w = 1.15
		}
		if s.WorkSteps > 0 {
			stepPoints = append(stepPoints, weightedScalar{val: float64(s.WorkSteps), weight: w})
		}
		if s.DurationMS >= 1000 {
			durPoints = append(durPoints, weightedScalar{val: float64(s.DurationMS), weight: w})
		}
	}

	if aiSteps > 0 {
		base := float64(aiSteps)
		for _, mult := range []float64{0.75, 0.92, 1.0, 1.22, 1.55} {
			stepPoints = append(stepPoints, weightedScalar{val: math.Max(2.0, base*mult), weight: 2.4})
		}
	}
	if aiSecs > 0 {
		baseMS := float64(aiSecs) * 1000.0
		for _, mult := range []float64{0.75, 0.92, 1.0, 1.25, 1.60} {
			durPoints = append(durPoints, weightedScalar{val: math.Max(4000.0, baseMS*mult), weight: 2.4})
		}
	}

	durMS := in.DurationMS
	if durMS < 0 {
		durMS = 0
	}
	tokenStepCredit := math.Min(3.5, float64(in.OutputTokens)/900.0)
	effSteps := float64(workSteps) + tokenStepCredit

	expStepsFloat := conditionalExpectedTotal(stepPoints, effSteps, 2.2)
	expMSFloat := conditionalExpectedTotal(durPoints, float64(durMS), 5500.0)

	expectedSteps := int(math.Round(expStepsFloat))
	if expectedSteps <= workSteps {
		expectedSteps = workSteps + 2
	}
	if aiSteps > 0 && workSteps < aiSteps && len(matchedSamples) < 4 {
		// Keep displayed expected step count close to AI's explicit estimate until surpassed.
		expectedSteps = int(math.Round(0.75*float64(aiSteps) + 0.25*expStepsFloat))
		if expectedSteps <= workSteps {
			expectedSteps = workSteps + 1
		}
	}
	expectedMS := int64(math.Round(expMSFloat))
	if expectedMS < durMS+3000 {
		expectedMS = durMS + 3000
	}

	workFrac := clampProgFloat(effSteps/math.Max(1.5, expStepsFloat), 0, 0.94)
	timeFrac := clampProgFloat(float64(durMS)/math.Max(1000.0, expMSFloat), 0, 0.92)
	if workSteps == 0 && in.OutputTokens == 0 {
		// Prevent idle/stalled runs with zero telemetry from drifting to high % via wall clock alone.
		timeFrac = math.Min(timeFrac, 0.14)
	}

	combined := 0.70*workFrac + 0.30*timeFrac
	if in.EditCount > 0 && in.VerifyCount == 0 {
		combined = math.Max(combined, 0.36)
	} else if in.EditCount > 0 && in.VerifyCount > 0 {
		if in.LastVerifyPassed && !in.LastActionFailed {
			combined = math.Max(combined, 0.76)
		} else if in.LastActionFailed {
			combined = math.Min(combined, 0.78)
		} else {
			combined = math.Max(combined, 0.60)
		}
	}
	combined = clampProgFloat(combined, 0, 0.94)
	basePct := int(math.Round(6 + combined*89))

	var pct int
	var source string

	switch {
	case planTotal >= 2:
		source = "ai_plan"
		done := clampProgInt(planDone, 0, planTotal)
		rem := planTotal - done
		var planFrac float64
		if rem > 0 {
			activeSlots := 1.0
			if planActive > 1 {
				activeSlots = math.Min(float64(rem), 1.0+0.35*float64(planActive-1))
			}
			stepsPerItem := math.Max(2.2, expStepsFloat/float64(planTotal))
			intra := 0.20 + 0.68*(1.0-math.Exp(-float64(maxInt(0, actionsSincePlan))/stepsPerItem))
			if planActive == 0 && done == 0 && actionsSincePlan == 0 {
				intra = 0.12
			}
			planFrac = (float64(done) + math.Min(float64(rem)*0.92, activeSlots*intra)) / float64(planTotal)
		} else {
			planFrac = 0.92 + 0.04*(1.0-math.Exp(-float64(maxInt(0, actionsSincePlan))/3.0))
		}
		planFrac = clampProgFloat(planFrac, 0.04, 0.96)
		pct = int(math.Round(8 + (0.85*planFrac+0.15*combined)*87))
	case aiPct > 0:
		source = "ai_estimate"
		remSteps := math.Max(3.0, expStepsFloat-float64(maxInt(0, workSteps-actionsSinceEst)))
		postFrac := 1.0 - math.Exp(-0.85*float64(maxInt(0, actionsSinceEst))/remSteps)
		pct = aiPct + int(math.Round(float64(maxInt(0, 94-aiPct))*postFrac*0.75))
	case hasExplicitAI:
		source = "ai_estimate"
		pct = basePct
	case hasDashboard:
		source = "dashboard"
		pct = basePct
	default:
		source = "telemetry"
		pct = basePct
	}

	stageFloor := 6
	switch in.Stage {
	case "planning":
		stageFloor = 11
	case "thinking":
		if in.OutputTokens >= 700 || in.FrameCount > 0 {
			stageFloor = 24
		} else {
			stageFloor = 18
		}
	case "capturing":
		stageFloor = 24
	case "waiting_for_user":
		if workSteps >= 2 || in.FrameCount > 0 || in.OutputTokens >= 400 {
			stageFloor = 22
		} else {
			stageFloor = 16
		}
	case "subagent":
		stageFloor = 25
	case "tool", "command", "analyzing":
		if workSteps >= 3 || in.FrameCount > 0 || in.OutputTokens >= 700 {
			stageFloor = 24
		} else {
			stageFloor = 19
		}
	case "responding":
		stageFloor = 88
	}
	if in.HasResponse && stageFloor < 86 {
		stageFloor = 86
	}
	// Respect explicit early AI plan/pct estimates unless the model is already synthesizing its final reply.
	if (source == "ai_plan" || (source == "ai_estimate" && aiPct > 0)) && in.Stage != "responding" && !in.HasResponse {
		if stageFloor > 14 {
			stageFloor = 14
		}
	}
	if pct < stageFloor {
		pct = stageFloor
	}
	pct = clampProgInt(pct, 6, 96)

	if in.Stage == "waiting_for_user" {
		lbl := "Waiting for your answer"
		if source == "ai_plan" && planTotal >= 2 {
			curStep := clampProgInt(planDone+1, 1, planTotal)
			lbl = fmt.Sprintf("Step %d/%d · waiting for user", curStep, planTotal)
		}
		return liveProgressEstimate{
			Progress:        pct,
			ProgressCeiling: pct,
			Source:          source,
			Label:           lbl,
			Detail:          "Paused on AskUserQuestion — waiting for user response",
			PlanDone:        clampProgInt(planDone, 0, planTotal),
			PlanTotal:       planTotal,
			WorkSteps:       workSteps,
			ExpectedSteps:   expectedSteps,
			ExpectedMS:      expectedMS,
			ETASeconds:      0,
		}
	}

	ceiling := clampProgInt(pct+7, pct, 95)
	if source == "ai_plan" && planTotal >= 2 {
		done := clampProgInt(planDone, 0, planTotal)
		if done < planTotal {
			stepTop := int(math.Round(8 + (float64(done+1)/float64(planTotal))*85))
			ceiling = clampProgInt(maxInt(pct+2, stepTop), pct, 95)
		} else {
			ceiling = clampProgInt(maxInt(pct+2, 95), pct, 96)
		}
	}

	remMS := expectedMS - durMS
	etaSecs := 0
	etaText := ""
	if in.Stage == "responding" || in.HasResponse || pct >= 90 {
		etaText = "wrapping up"
	} else if remMS >= 4000 {
		etaSecs = int(math.Round(float64(remMS) / 1000.0))
		etaText = formatETACompact(etaSecs)
	}

	label, detail := buildProgressCopy(source, planDone, planTotal, planTitle, workSteps, expectedSteps, len(matchedSamples), scopeDesc, in.ThinkingLevel, etaText, in.EditCount, in.VerifyCount, in.LastVerifyPassed, in.LastActionFailed)

	return liveProgressEstimate{
		Progress:        pct,
		ProgressCeiling: ceiling,
		Source:          source,
		Label:           label,
		Detail:          detail,
		PlanDone:        clampProgInt(planDone, 0, planTotal),
		PlanTotal:       planTotal,
		WorkSteps:       workSteps,
		ExpectedSteps:   expectedSteps,
		ExpectedMS:      expectedMS,
		ETASeconds:      etaSecs,
	}
}

func estimateProgress(finalized bool, stage, thinkingLevel string, durationMS int64, thoughtCount, actionCount, frameCount int, hasResponse bool) int {
	return computeLiveProgress(progressInput{
		Finalized:        finalized,
		Stage:            stage,
		ThinkingLevel:    thinkingLevel,
		DurationMS:       durationMS,
		ThoughtCount:     thoughtCount,
		LogicalToolCount: (actionCount + 1) / 2,
		FrameCount:       frameCount,
		HasResponse:      hasResponse,
	}).Progress
}

func conditionalExpectedTotal(points []weightedScalar, obs, minScale float64) float64 {
	if obs < 0 {
		obs = 0
	}
	scale := math.Max(minScale, 0.18*obs)
	maxSample := 0.0
	for _, pt := range points {
		if pt.val > maxSample {
			maxSample = pt.val
		}
	}
	// Add a gentle heavy-tail sentinel so long-running outliers beyond historical max
	// scale smoothly rather than hitting an asymptotic wall at 96%.
	tailVal := math.Max(maxSample*1.25, obs*1.32+minScale*2.0)

	var sumW, sumWLogX float64
	for _, pt := range points {
		if pt.weight <= 0 || pt.val <= 0 {
			continue
		}
		z := (obs - pt.val) / scale
		var surv float64
		if z > 30 {
			surv = 0
		} else if z < -30 {
			surv = 1
		} else {
			surv = 1.0 / (1.0 + math.Exp(z))
		}
		w := pt.weight * surv
		target := math.Max(pt.val, obs+0.55*scale)
		sumW += w
		sumWLogX += w * math.Log(math.Max(1.0, target))
	}

	tailZ := (obs - tailVal) / scale
	tailSurv := 1.0 / (1.0 + math.Exp(clampProgFloat(tailZ, -30, 30)))
	tailW := 0.16 * tailSurv
	sumW += tailW
	sumWLogX += tailW * math.Log(math.Max(1.0, math.Max(tailVal, obs+scale)))

	if sumW <= 1e-9 {
		return obs*1.30 + minScale*2.0
	}
	return math.Exp(sumWLogX / sumW)
}

func selectCalibrationBucket(all []tenant.ProgressSample, model, thinkingLevel, harness string, isBg bool) ([]tenant.ProgressSample, string) {
	if len(all) == 0 {
		return nil, ""
	}
	scoped := make([]tenant.ProgressSample, 0, len(all))
	for _, s := range all {
		if s.IsBackground == isBg {
			scoped = append(scoped, s)
		}
	}
	if len(scoped) < 2 {
		scoped = all
	}

	targetFam := normalizeModelBucket(model)
	if targetFam != "" {
		var byModel []tenant.ProgressSample
		for _, s := range scoped {
			if normalizeModelBucket(s.Model) == targetFam {
				byModel = append(byModel, s)
			}
		}
		if len(byModel) >= 2 {
			return byModel, targetFam
		}
	}

	if thinkingLevel != "" {
		var byThink []tenant.ProgressSample
		for _, s := range scoped {
			lvl, _ := resolveThinkingLevel("", s.Model, 0, 0, s.OutputTokens)
			if lvl == thinkingLevel {
				byThink = append(byThink, s)
			}
		}
		if len(byThink) >= 3 {
			return byThink, strings.ToLower(formatThinkingLabel(thinkingLevel)) + "-thinking"
		}
	}

	cleanH := strings.TrimSpace(harness)
	if cleanH != "" {
		var byHarness []tenant.ProgressSample
		for _, s := range scoped {
			if strings.EqualFold(strings.TrimSpace(s.Harness), cleanH) {
				byHarness = append(byHarness, s)
			}
		}
		if len(byHarness) >= 3 {
			return byHarness, cleanH
		}
	}

	return scoped, "workspace"
}

func normalizeModelBucket(raw string) string {
	m := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case m == "":
		return ""
	case strings.Contains(m, "opus"):
		return "Claude Opus"
	case strings.Contains(m, "sonnet"):
		return "Claude Sonnet"
	case strings.Contains(m, "haiku"):
		return "Claude Haiku"
	case strings.Contains(m, "gemini") && strings.Contains(m, "pro"):
		return "Gemini Pro"
	case strings.Contains(m, "gemini") && strings.Contains(m, "flash"):
		return "Gemini Flash"
	case strings.Contains(m, "carbon"):
		return "Gemini Carbon"
	case strings.Contains(m, "codex"):
		return "Codex"
	case strings.Contains(m, "o3"):
		return "o3"
	case strings.Contains(m, "o4-mini") || strings.Contains(m, "o1"):
		return "OpenAI Reasoning"
	case strings.Contains(m, "gpt-5"):
		return "GPT-5"
	case strings.Contains(m, "gpt-4"):
		return "GPT-4"
	case strings.Contains(m, "grok"):
		return "Grok"
	default:
		if len(raw) > 28 {
			return strings.TrimSpace(raw[:28])
		}
		return strings.TrimSpace(raw)
	}
}

func coldStartPriorAnchors(thinkingLevel string) (steps []float64, dursMS []float64) {
	switch thinkingLevel {
	case "low":
		return []float64{4, 7, 11, 16, 23, 34, 52},
			[]float64{10000, 18000, 28000, 42000, 65000, 105000, 170000}
	case "high":
		return []float64{12, 21, 32, 48, 70, 105, 160},
			[]float64{35000, 70000, 120000, 190000, 295000, 460000, 720000}
	default:
		return []float64{7, 13, 20, 30, 44, 65, 98},
			[]float64{20000, 38000, 65000, 100000, 155000, 240000, 390000}
	}
}

func promptComplexityFactor(prompt string) float64 {
	s := strings.TrimSpace(prompt)
	if s == "" {
		return 1.0
	}
	low := strings.ToLower(s)
	runes := utf8.RuneCountInString(s)

	heavyHits := 0
	for _, kw := range []string{
		"refactor", "implement", "architect", "end-to-end", "e2e", "migration",
		"comprehensive", "across", "dashboard", "playwright", "chrome", "test",
		"benchmark", "creative", "redesign", "integrate", "multi-",
	} {
		if strings.Contains(low, kw) {
			heavyHits++
		}
	}
	lines := strings.Count(s, "\n") + 1
	bullets := strings.Count(s, "\n- ") + strings.Count(s, "\n* ") + strings.Count(s, "\n1.")

	if runes <= 55 && heavyHits == 0 && lines == 1 {
		return 0.72
	}
	factor := 1.0
	if runes > 240 {
		factor += 0.16
	}
	if runes > 650 {
		factor += 0.14
	}
	if heavyHits >= 2 {
		factor += 0.14
	} else if heavyHits == 1 && runes > 90 {
		factor += 0.07
	}
	if bullets >= 2 || lines >= 5 {
		factor += 0.12
	}
	return clampProgFloat(factor, 0.70, 1.50)
}

func formatETACompact(secs int) string {
	if secs <= 0 {
		return ""
	}
	if secs < 10 {
		return "~10s left"
	}
	if secs < 60 {
		rounded := ((secs + 2) / 5) * 5
		return fmt.Sprintf("~%ds left", rounded)
	}
	mins := secs / 60
	rem := ((secs % 60) / 15) * 15
	if mins >= 5 || rem == 0 {
		return fmt.Sprintf("~%dm left", mins)
	}
	return fmt.Sprintf("~%dm %ds left", mins, rem)
}

func buildProgressCopy(source string, planDone, planTotal int, planTitle string, workSteps, expectedSteps, sampleCount int, scopeDesc, thinkingLevel, etaText string, edits, verifies int, verifyPassed, actionFailed bool) (label, detail string) {
	phaseNote := ""
	if edits > 0 && verifies > 0 {
		if verifyPassed && !actionFailed {
			phaseNote = "tests passing"
		} else if actionFailed {
			phaseNote = "fixing check failure"
		} else {
			phaseNote = "verifying changes"
		}
	} else if edits > 0 {
		phaseNote = "editing files"
	}

	switch source {
	case "ai_plan":
		curStep := planDone + 1
		if curStep > planTotal {
			curStep = planTotal
		}
		if planDone >= planTotal {
			label = fmt.Sprintf("%d/%d steps done", planTotal, planTotal)
		} else {
			label = fmt.Sprintf("Step %d/%d", curStep, planTotal)
		}
		if etaText != "" {
			label += " · " + etaText
		}
		detail = fmt.Sprintf("AI checklist: %d of %d steps completed", planDone, planTotal)
		if planTitle != "" && planDone < planTotal {
			detail += " · current: " + planTitle
		}
		if etaText != "" {
			detail += " (" + etaText + ")"
		}
	case "ai_estimate":
		if workSteps > 0 {
			label = fmt.Sprintf("AI est · %d / ~%d steps", workSteps, expectedSteps)
		} else {
			label = fmt.Sprintf("AI est · ~%d steps", expectedSteps)
		}
		if etaText != "" {
			label += " · " + etaText
		}
		detail = fmt.Sprintf("AI self-estimated scope: %d of ~%d steps completed", workSteps, expectedSteps)
		if phaseNote != "" {
			detail += " · " + phaseNote
		}
		if etaText != "" {
			detail += " (" + etaText + ")"
		}
	case "dashboard":
		label = fmt.Sprintf("%d / ~%d steps", workSteps, expectedSteps)
		if etaText != "" {
			label += " · " + etaText
		}
		scope := scopeDesc
		if scope == "" || scope == "workspace" {
			scope = "dashboard"
		} else {
			scope = scope + " dashboard"
		}
		detail = fmt.Sprintf("Rough estimate calibrated from %d %s runs · %d of ~%d steps", sampleCount, scope, workSteps, expectedSteps)
		if phaseNote != "" {
			detail += " · " + phaseNote
		}
		if etaText != "" {
			detail += " (" + etaText + ")"
		}
	default:
		if workSteps > 0 {
			label = fmt.Sprintf("%d / ~%d steps", workSteps, expectedSteps)
		} else {
			label = fmt.Sprintf("~%d steps est", expectedSteps)
		}
		if etaText != "" {
			label += " · " + etaText
		}
		detail = fmt.Sprintf("Rough estimate from %s thinking profile · %d of ~%d steps", strings.ToLower(formatThinkingLabel(thinkingLevel)), workSteps, expectedSteps)
		if phaseNote != "" {
			detail += " · " + phaseNote
		}
		if etaText != "" {
			detail += " (" + etaText + ")"
		}
	}
	return label, detail
}

func clampProgFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampProgInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
