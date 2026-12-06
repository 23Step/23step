package contract

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// ProgressSample represents the observed step work and duration of one completed
// run from dashboard history, used to calibrate live progress estimates.
type ProgressSample struct {
	IsBackground bool
	Model        string
	Harness      string
	WorkSteps    int
	DurationMS   int64
	OutputTokens int64
}

// LiveRunEstimate holds explicit progress / scope / ETA hints reported on an
// active run via OTLP attributes, MCP annotate_run, or frame notes.
type LiveRunEstimate struct {
	Pct          int
	EstSteps     int
	EstSecs      int
	ActionsAtEst int
	UpdatedAt    time.Time
}

// LiveProgressEstimate is the rich multi-signal live progress output emitted
// on LiveAgent payloads for both 23step Cloud/Self-Host and local 23step serve.
type LiveProgressEstimate struct {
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

// ProgressCommand is a lightweight shell command record for progress analysis.
type ProgressCommand struct {
	Command  string
	ExitCode *int
}

// ProgressTraceSummary aggregates trace and command signals for ComputeLiveProgress.
type ProgressTraceSummary struct {
	LogicalTools     int
	CommandCount     int
	ThoughtCount     int
	ThoughtRunes     int
	EditCount        int
	VerifyCount      int
	LastVerifyPassed bool
	LastActionFailed bool
	HasResponse      bool
	Plan             PlanProgress
	ActionsSincePlan int
	AIEstimate       AIEstimateSignal
	HasAIEstimate    bool
	ActionsSinceEst  int
}

// ProgressInput provides all live telemetry, plan, AI estimate, and historical
// calibration signals for ComputeLiveProgress.
type ProgressInput struct {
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
	HubEstimate        LiveRunEstimate
	HasHubEstimate     bool
	DisableAIEstimates bool
	Calibration        []ProgressSample
}

type weightedScalar struct {
	val    float64
	weight float64
}

func splitThinkingTokens(raw string) []string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return nil
	}
	return strings.FieldsFunc(s, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
}

func hasThinkingToken(tokens []string, want ...string) bool {
	for _, tok := range tokens {
		for _, w := range want {
			if tok == w {
				return true
			}
		}
	}
	return false
}

// NormalizeThinkingBudget maps an explicit thinking token budget to low, medium, or high.
func NormalizeThinkingBudget(tokens int) string {
	switch {
	case tokens <= 0:
		return "low"
	case tokens < 4096:
		return "low"
	case tokens <= 12288:
		return "medium"
	default:
		return "high"
	}
}

// NormalizeThinkingLevel maps model/harness reasoning effort strings to low, medium, or high.
func NormalizeThinkingLevel(raw string) string {
	tokens := splitThinkingTokens(raw)
	if len(tokens) == 0 {
		return ""
	}
	for i := len(tokens) - 1; i >= 0; i-- {
		tok := tokens[i]
		if i > 0 && (tok == "thinking" || tok == "reasoning") && (tokens[i-1] == "no" || tokens[i-1] == "non") {
			return "low"
		}
		switch tok {
		case "xhigh", "xxhigh", "extrahigh", "ultrahigh", "veryhigh",
			"high", "highest", "max", "maximum",
			"ultra", "ultrathink", "megathink", "deep", "deepthink", "extended", "heavy":
			return "high"
		case "medium", "med", "moderate", "mid", "middle":
			return "medium"
		case "none", "off", "disabled", "disable", "nothinking", "nonthinking",
			"minimal", "min", "lowest",
			"xlow", "xxlow", "extralow", "verylow", "low", "light":
			return "low"
		case "0", "1":
			if len(tokens) == 1 || (i > 0 && (tokens[i-1] == "level" || tokens[i-1] == "effort" || tokens[i-1] == "tier")) {
				return "low"
			}
		case "2":
			if len(tokens) == 1 || (i > 0 && (tokens[i-1] == "level" || tokens[i-1] == "effort" || tokens[i-1] == "tier")) {
				return "medium"
			}
		case "3", "4", "5":
			if len(tokens) == 1 || (i > 0 && (tokens[i-1] == "level" || tokens[i-1] == "effort" || tokens[i-1] == "tier")) {
				return "high"
			}
		}
	}
	for i := len(tokens) - 1; i >= 0; i-- {
		switch tokens[i] {
		case "standard", "std", "normal", "balanced", "default", "auto", "dynamic", "adaptive", "think":
			return "medium"
		}
	}
	return ""
}

// ExtractThinkingLevelFromModel returns an explicit thinking level encoded inside a model name
// (for example "gemini-4-neon-xhigh", "Gemini 4 Neon Extra High", "grok-4.7-xhigh-fast",
// "gpt-5.2-codex-xhigh", "claude-opus-5-5-medium", "o3-mini-low"), or "" if none is encoded.
func ExtractThinkingLevelFromModel(model string) string {
	tokens := splitThinkingTokens(model)
	if len(tokens) < 2 {
		return ""
	}
	// Scan right-to-left skipping index 0 so trailing explicit qualifiers win over base tier names
	// (e.g. "gpt-5.1-codex-max-low" -> "low", "grok-4.7-xhigh-fast" -> "high") and prefixes like
	// "med-palm" are never mistaken for an effort suffix.
	for i := len(tokens) - 1; i >= 1; i-- {
		tok := tokens[i]
		if (tok == "thinking" || tok == "reasoning") && (tokens[i-1] == "no" || tokens[i-1] == "non") {
			return "low"
		}
		switch tok {
		case "xhigh", "xxhigh", "extrahigh", "ultrahigh", "veryhigh",
			"high", "highest", "max", "maximum",
			"ultrathink", "megathink", "deepthink":
			return "high"
		case "medium", "med", "moderate":
			return "medium"
		case "xlow", "xxlow", "extralow", "verylow",
			"low", "lowest", "minimal", "none", "off", "disabled",
			"nothinking", "nonthinking":
			return "low"
		}
	}
	return ""
}

// FormatThinkingLabel returns the human-readable badge text for a normalized thinking level.
func FormatThinkingLabel(level string) string {
	switch level {
	case "low":
		return "Low"
	case "high":
		return "High"
	default:
		return "Medium"
	}
}

// ResolveThinkingLevel resolves the normalized thinking level (low/medium/high)
// and badge label from explicit OTLP reasoning effort, model name, and thought volume.
func ResolveThinkingLevel(explicit, model string, thoughtCount, thoughtRunes int, outTokens int64) (level, label string) {
	if norm := NormalizeThinkingLevel(explicit); norm != "" {
		return norm, FormatThinkingLabel(norm)
	}
	if fromModel := ExtractThinkingLevelFromModel(model); fromModel != "" {
		return fromModel, FormatThinkingLabel(fromModel)
	}
	tokens := splitThinkingTokens(model)
	switch {
	case hasThinkingToken(tokens, "opus", "o1", "o3", "o4", "r1", "qwq", "reasoner", "deep"):
		return "high", "High"
	case hasThinkingToken(tokens, "lite", "haiku", "mini", "nano"):
		if thoughtCount >= 4 || thoughtRunes > 1800 {
			return "medium", "Medium"
		}
		return "low", "Low"
	case hasThinkingToken(tokens, "pro", "neon") && (thoughtCount >= 2 || outTokens > 1500):
		return "high", "High"
	}
	if thoughtCount >= 5 || thoughtRunes > 2400 || outTokens > 4000 {
		return "high", "High"
	}
	if thoughtCount == 0 && outTokens > 0 && outTokens < 350 && (hasThinkingToken(tokens, "flash") || len(tokens) == 0) {
		return "low", "Low"
	}
	return "medium", "Medium"
}

// SummarizeProgressTraces extracts work steps, edit/verify phase signals,
// structured AI plans, and inline AI estimates from trace events and commands.
func SummarizeProgressTraces(traces []TraceEvent, cmds []ProgressCommand) ProgressTraceSummary {
	var out ProgressTraceSummary
	var toolCalls, toolResults int
	var lastToolVerify bool
	var hasExplicitPlan bool
	var taskAccum TaskPlanAccum

	out.CommandCount = len(cmds)
	for _, c := range cmds {
		isVer := IsVerifyCommand(c.Command)
		if isVer {
			out.VerifyCount++
		}
		if c.ExitCode != nil && *c.ExitCode != 0 {
			out.LastActionFailed = true
			if isVer {
				out.LastVerifyPassed = false
			}
		} else if c.ExitCode != nil && *c.ExitCode == 0 {
			out.LastActionFailed = false
			if isVer {
				out.LastVerifyPassed = true
			}
		}
	}

	for _, ev := range traces {
		switch ev.Kind {
		case "thought":
			out.ThoughtCount++
			out.ThoughtRunes += utf8.RuneCountInString(ev.Text)
			if out.Plan.Valid {
				out.ActionsSincePlan++
			}
			if out.HasAIEstimate {
				out.ActionsSinceEst++
			}
			if sig, ok := ParseAIEstimateText(ev.Text, false); ok {
				out.HasAIEstimate = true
				out.ActionsSinceEst = 0
				if sig.HasPct {
					out.AIEstimate.HasPct = true
					out.AIEstimate.Pct = sig.Pct
				}
				if sig.HasSteps {
					out.AIEstimate.HasSteps = true
					out.AIEstimate.EstimatedSteps = sig.EstimatedSteps
				}
				if sig.HasDuration {
					out.AIEstimate.HasDuration = true
					out.AIEstimate.EstimatedSeconds = sig.EstimatedSeconds
				}
				if sig.HasInlinePlan && !hasExplicitPlan {
					out.Plan = PlanProgress{
						Total:  sig.PlanTotal,
						Done:   sig.PlanDone,
						Active: 1,
						Valid:  true,
					}
					out.ActionsSincePlan = 0
				}
			}
		case "tool_call":
			toolCalls++
			if IsEditToolName(ev.ToolName) {
				out.EditCount++
			}
			isVer := IsShellToolName(ev.ToolName) && IsVerifyCommand(ev.Args)
			lastToolVerify = isVer
			if isVer {
				out.VerifyCount++
			}
			if pp, ok := ParsePlanToolCall(ev.ToolName, ev.Args); ok && pp.Valid {
				hasExplicitPlan = true
				out.Plan = pp
				out.ActionsSincePlan = 0
			} else if pp, ok := taskAccum.Observe(ev.ToolName, ev.Args); ok && pp.Valid && !hasExplicitPlan {
				out.Plan = pp
				out.ActionsSincePlan = 0
			} else {
				if out.Plan.Valid {
					out.ActionsSincePlan++
				}
				if out.HasAIEstimate {
					out.ActionsSinceEst++
				}
			}
			if IsTraceErrorStatus(ev.Status) {
				out.LastActionFailed = true
				if isVer {
					out.LastVerifyPassed = false
				}
			}
		case "tool_result":
			toolResults++
			isVer := lastToolVerify || (IsShellToolName(ev.ToolName) && IsVerifyCommand(ev.Args))
			lastToolVerify = false
			if IsTraceErrorStatus(ev.Status) {
				out.LastActionFailed = true
				if isVer {
					out.LastVerifyPassed = false
				}
			} else {
				out.LastActionFailed = false
				if isVer || (out.VerifyCount > 0 && IsShellToolName(ev.ToolName) && strings.Contains(strings.ToLower(ev.Result), "pass")) {
					out.LastVerifyPassed = true
				}
			}
		case "command":
			out.CommandCount++
			if out.Plan.Valid {
				out.ActionsSincePlan++
			}
			if out.HasAIEstimate {
				out.ActionsSinceEst++
			}
			isVer := IsVerifyCommand(ev.Text)
			if isVer {
				out.VerifyCount++
			}
			stLow := strings.ToLower(strings.TrimSpace(ev.Status))
			failed := IsTraceErrorStatus(ev.Status) || (strings.HasPrefix(stLow, "exit=") && stLow != "exit=0")
			if failed {
				out.LastActionFailed = true
				if isVer {
					out.LastVerifyPassed = false
				}
			} else if stLow != "" {
				out.LastActionFailed = false
				if isVer {
					out.LastVerifyPassed = true
				}
			}
		case "assistant_response":
			if strings.TrimSpace(ev.Text) != "" {
				out.HasResponse = true
			}
		}
	}

	if toolCalls >= toolResults {
		out.LogicalTools = toolCalls
	} else {
		out.LogicalTools = toolResults
	}
	return out
}

// ComputeLiveProgress calculates adaptive multi-signal progress, ceiling, source badge,
// label, detail tooltip, expected steps/duration, and ETA for a live agent run.
func ComputeLiveProgress(in ProgressInput) LiveProgressEstimate {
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
		in.HubEstimate = LiveRunEstimate{}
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
		return LiveProgressEstimate{
			Progress:        100,
			ProgressCeiling: 100,
			Source:          src,
			Label:           "Completed",
			PlanDone:        in.PlanTotal,
			PlanTotal:       in.PlanTotal,
			WorkSteps:       workSteps,
			ExpectedSteps:   workSteps,
			ExpectedMS:      maxProgInt64(0, in.DurationMS),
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
		if sig, ok := ParseAIEstimateText(note, true); ok {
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
			intra := 0.20 + 0.68*(1.0-math.Exp(-float64(maxProgInt(0, actionsSincePlan))/stepsPerItem))
			if planActive == 0 && done == 0 && actionsSincePlan == 0 {
				intra = 0.12
			}
			planFrac = (float64(done) + math.Min(float64(rem)*0.92, activeSlots*intra)) / float64(planTotal)
		} else {
			planFrac = 0.92 + 0.04*(1.0-math.Exp(-float64(maxProgInt(0, actionsSincePlan))/3.0))
		}
		planFrac = clampProgFloat(planFrac, 0.04, 0.96)
		pct = int(math.Round(8 + (0.85*planFrac+0.15*combined)*87))
	case aiPct > 0:
		source = "ai_estimate"
		remSteps := math.Max(3.0, expStepsFloat-float64(maxProgInt(0, workSteps-actionsSinceEst)))
		postFrac := 1.0 - math.Exp(-0.85*float64(maxProgInt(0, actionsSinceEst))/remSteps)
		pct = aiPct + int(math.Round(float64(maxProgInt(0, 94-aiPct))*postFrac*0.75))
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
	case "planning", "reading_prompt":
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
	case "tool", "running_tool", "command", "analyzing", "synthesizing":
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
		return LiveProgressEstimate{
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
			ceiling = clampProgInt(maxProgInt(pct+2, stepTop), pct, 95)
		} else {
			ceiling = clampProgInt(maxProgInt(pct+2, 95), pct, 96)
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

	return LiveProgressEstimate{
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

func selectCalibrationBucket(all []ProgressSample, model, thinkingLevel, harness string, isBg bool) ([]ProgressSample, string) {
	if len(all) == 0 {
		return nil, ""
	}
	scoped := make([]ProgressSample, 0, len(all))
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
		var byModel []ProgressSample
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
		var byThink []ProgressSample
		for _, s := range scoped {
			lvl, _ := ResolveThinkingLevel("", s.Model, 0, 0, s.OutputTokens)
			if lvl == thinkingLevel {
				byThink = append(byThink, s)
			}
		}
		if len(byThink) >= 3 {
			return byThink, strings.ToLower(FormatThinkingLabel(thinkingLevel)) + "-thinking"
		}
	}

	cleanH := strings.TrimSpace(harness)
	if cleanH != "" {
		var byHarness []ProgressSample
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
		detail = fmt.Sprintf("Rough estimate from %s thinking profile · %d of ~%d steps", strings.ToLower(FormatThinkingLabel(thinkingLevel)), workSteps, expectedSteps)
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

func maxProgInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func maxProgInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
