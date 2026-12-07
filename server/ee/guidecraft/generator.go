//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package guidecraft

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/23Step/23step/server/ee/auditplugins"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
)

// VertexConfig configures Vertex AI Gemini multimodal synthesis for GuideCraft.
type VertexConfig struct {
	ProjectID     string
	Location      string
	Model         string
	ThinkingLevel string
	Endpoint      string
	APIKey        string
	HTTPClient    *http.Client
}

// Generator synthesizes annotated step-by-step product guides, clean Markdown,
// and standalone embeddable HTML walkthroughs from completed 23step sessions.
type Generator struct {
	cfg VertexConfig
}

func NewGenerator(cfg VertexConfig) *Generator {
	if strings.TrimSpace(cfg.Location) == "" {
		cfg.Location = "global"
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = lastlook.DefaultVertexModel
	}
	if strings.TrimSpace(cfg.ThinkingLevel) == "" {
		cfg.ThinkingLevel = lastlook.DefaultThinkingLevel
	}
	return &Generator{cfg: cfg}
}

type guideSignals struct {
	prompts        []string
	keyframes      []marketplace.SnapshotKeyframe
	allFrames      []frameWithRun
	codeTouches    []CodeTouchItem
	routesTouched  []string
	passingChecks  []VerificationItem
	failedCommands []string
	errorNotes     []string
	runMatrix      []RunLedgerRow
}

type frameWithRun struct {
	runID    string
	shareID  string
	screenW  int
	screenH  int
	stepHref string
	frame    marketplace.SnapshotFrame
}

var routeRegex = regexp.MustCompile(`(?:GET|POST|PUT|PATCH|DELETE)?\s*(/[a-zA-Z0-9_./{}-]{2,64})`)

// CleanProductURL normalizes ephemeral local dev URLs (e.g. http://127.0.0.1:54321/app/settings)
// into customer-readable product paths (/app/settings) while keeping public domains intact.
func CleanProductURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		if strings.HasPrefix(raw, "/") {
			return raw
		}
		return raw
	}
	host := strings.ToLower(u.Hostname())
	cleanPath := u.Path
	if cleanPath == "" {
		cleanPath = "/"
	}
	if u.RawQuery != "" && !strings.Contains(strings.ToLower(u.RawQuery), "token") && !strings.Contains(strings.ToLower(u.RawQuery), "key") {
		cleanPath += "?" + u.RawQuery
	}
	if host == "localhost" || host == "127.0.0.1" || host == "0.0.0.0" || host == "[::1]" || strings.HasSuffix(host, ".local") {
		return cleanPath
	}
	return u.Scheme + "://" + u.Host + cleanPath
}

func cleanGuideTitle(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return "Product Walkthrough Guide"
	}
	// Turn raw engineering task titles into reader-friendly How-To titles when needed.
	lower := strings.ToLower(t)
	for _, prefix := range []string{"feat:", "fix:", "chore:", "implement ", "build ", "add ", "ship "} {
		if strings.HasPrefix(lower, prefix) {
			rest := strings.TrimSpace(t[len(prefix):])
			if rest != "" {
				return "How to use " + rest
			}
		}
	}
	return t
}

func clipText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}

func formatDuration(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	sec := ms / 1000
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm %02ds", sec/60, sec%60)
}

func classifyCodeTouchRole(filePath string) string {
	low := strings.ToLower(filePath)
	switch {
	case strings.Contains(low, "_test.") || strings.Contains(low, ".test.") || strings.Contains(low, ".spec.") || strings.Contains(low, "/test/"):
		return "Test Coverage"
	case strings.HasSuffix(low, ".astro") || strings.HasSuffix(low, ".tsx") || strings.HasSuffix(low, ".jsx") || strings.HasSuffix(low, ".vue") || strings.HasSuffix(low, ".svelte") || strings.HasSuffix(low, ".css") || strings.HasSuffix(low, ".html") || strings.Contains(low, "/assets/") || strings.Contains(low, "/components/") || strings.Contains(low, "/pages/"):
		return "UI Surface"
	case strings.Contains(low, "http") || strings.Contains(low, "server") || strings.Contains(low, "handler") || strings.Contains(low, "route") || strings.Contains(low, "api"):
		return "Route / API"
	default:
		return "Core / Config"
	}
}

func extractGuideSignals(snap marketplace.SessionSnapshotV1) guideSignals {
	sig := guideSignals{
		keyframes: snap.Keyframes,
	}
	seenFiles := map[string]int{}
	seenRoutes := map[string]bool{}

	addRoute := func(rt string) {
		rt = strings.TrimSpace(rt)
		if rt == "" || len(rt) < 2 || strings.HasPrefix(rt, "//") || strings.Contains(rt, "/Users/") || strings.Contains(rt, "/home/") || strings.Contains(rt, "/tmp/") {
			return
		}
		if seenRoutes[rt] || len(sig.routesTouched) >= 8 {
			return
		}
		seenRoutes[rt] = true
		sig.routesTouched = append(sig.routesTouched, rt)
	}

	for ri, r := range snap.Runs {
		stepHref := "/app/runs/" + r.RunID
		if r.ShareID != "" {
			stepHref = "/s/" + r.ShareID
		}
		role := "Foreground"
		if r.IsBackground {
			role = nonEmpty(r.BackgroundKind, "Background")
		} else if r.AgentRole != "" {
			role = r.AgentRole
		}
		sig.runMatrix = append(sig.runMatrix, RunLedgerRow{
			RunID:    r.RunID,
			RunLabel: nonEmpty(r.Name, fmt.Sprintf("Run #%d", ri+1)),
			Role:     role,
			Model:    nonEmpty(r.Model, snap.Model),
			Duration: formatDuration(r.DurationMS),
			Steps:    len(r.Traces) + len(r.Commands) + len(r.Frames),
			Frames:   len(r.Frames),
			Outcome:  nonEmpty(r.Outcome, "completed"),
			StepHref: stepHref,
		})

		if p := strings.TrimSpace(r.Prompt); p != "" && !r.IsBackground {
			sig.prompts = append(sig.prompts, p)
		}

		for _, fm := range r.Frames {
			if fm.URL != "" {
				addRoute(CleanProductURL(fm.URL))
			}
			sig.allFrames = append(sig.allFrames, frameWithRun{
				runID:    r.RunID,
				shareID:  r.ShareID,
				screenW:  r.ScreenW,
				screenH:  r.ScreenH,
				stepHref: stepHref,
				frame:    fm,
			})
		}

		for _, te := range r.Traces {
			if strings.EqualFold(te.Status, "error") && strings.TrimSpace(te.Result) != "" && len(sig.errorNotes) < 5 {
				sig.errorNotes = append(sig.errorNotes, clipText(te.Result, 180))
			}
			if item, hunk, ok := parseGuideCodeTouch(r, te, stepHref); ok {
				for _, m := range routeRegex.FindAllStringSubmatch(hunk, 4) {
					if len(m) > 1 && strings.HasPrefix(m[1], "/app") || (len(m) > 1 && strings.HasPrefix(m[1], "/api")) {
						addRoute(m[1])
					}
				}
				if idx, exists := seenFiles[item.File]; exists {
					sig.codeTouches[idx] = item
				} else if len(sig.codeTouches) < 14 {
					seenFiles[item.File] = len(sig.codeTouches)
					sig.codeTouches = append(sig.codeTouches, item)
				}
			}
		}

		for _, c := range r.Commands {
			cmd := strings.TrimSpace(c.Command)
			if cmd == "" {
				continue
			}
			exitZero := c.ExitCode == nil || *c.ExitCode == 0
			if !exitZero {
				if len(sig.failedCommands) < 5 {
					sig.failedCommands = append(sig.failedCommands, fmt.Sprintf("`%s` exited %d", clipText(cmd, 80), *c.ExitCode))
				}
				continue
			}
			low := strings.ToLower(cmd)
			isVerify := strings.Contains(low, "test") || strings.Contains(low, "playwright") || strings.Contains(low, "cypress") ||
				strings.Contains(low, "build") || strings.Contains(low, "curl") || strings.Contains(low, "check")
			if isVerify && len(sig.passingChecks) < 8 {
				sig.passingChecks = append(sig.passingChecks, VerificationItem{
					Check:   summarizeVerifyCommand(cmd),
					Command: clipText(cmd, 120),
					Status:  "Verified",
					Detail:  "Completed with exit code 0 during session verification.",
					RunStep: fmt.Sprintf("r%d · cmd#%d", ri+1, c.Seq),
				})
			}
		}
	}

	for _, kf := range snap.Keyframes {
		if kf.URL != "" {
			addRoute(CleanProductURL(kf.URL))
		}
	}
	return sig
}

func summarizeVerifyCommand(cmd string) string {
	low := strings.ToLower(cmd)
	switch {
	case strings.Contains(low, "playwright") || strings.Contains(low, "cypress"):
		return "Browser end-to-end suite passed"
	case strings.Contains(low, "go test"):
		return "Go verification suite passed"
	case strings.Contains(low, "npm test") || strings.Contains(low, "node --test") || strings.Contains(low, "vitest") || strings.Contains(low, "jest"):
		return "Frontend / JavaScript test suite passed"
	case strings.Contains(low, "npm run build") || strings.Contains(low, "astro build") || strings.Contains(low, "vite build"):
		return "Production UI bundle build verified"
	case strings.Contains(low, "curl"):
		return "Live HTTP endpoint probe verified"
	default:
		return "Automated verification check passed"
	}
}

func parseGuideCodeTouch(run marketplace.SnapshotRun, te marketplace.SnapshotTrace, stepHref string) (CodeTouchItem, string, bool) {
	tool := strings.ToLower(strings.TrimSpace(te.ToolName))
	if !(strings.Contains(tool, "edit") || strings.Contains(tool, "write") || strings.Contains(tool, "patch") || strings.Contains(tool, "replace") || strings.Contains(tool, "create_file")) {
		return CodeTouchItem{}, "", false
	}
	if strings.TrimSpace(te.Args) == "" {
		return CodeTouchItem{}, "", false
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(te.Args), &args); err != nil {
		return CodeTouchItem{}, "", false
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	rawPath := pick("Path", "path", "file_path", "filePath", "target_file", "filename", "file")
	if rawPath == "" {
		return CodeTouchItem{}, "", false
	}
	clean := strings.ReplaceAll(rawPath, "\\", "/")
	ws := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(run.Workspace), "\\", "/"), "/")
	if ws != "" && strings.HasPrefix(clean, ws+"/") {
		clean = strings.TrimPrefix(clean, ws+"/")
	} else if parts := strings.Split(clean, "/"); len(parts) > 4 {
		clean = strings.Join(parts[len(parts)-4:], "/")
	}
	oldStr := pick("Target", "old_string", "old_str", "search", "oldText")
	newStr := pick("Replacement", "new_string", "new_str", "Content", "content", "contents", "newText", "patch")
	action := "modified"
	if (strings.Contains(tool, "write") || strings.Contains(tool, "create")) && oldStr == "" {
		action = "added"
	}
	role := classifyCodeTouchRole(clean)
	return CodeTouchItem{
		File:     clean,
		Action:   action,
		Role:     role,
		Summary:  fmt.Sprintf("%s %s (%s)", strings.Title(action), path.Base(clean), role),
		StepHref: stepHref,
	}, newStr, true
}

func normalizeHotspot(x, y, screenW, screenH int, fallbackIdx int) (float64, float64, bool) {
	if x > 0 && y > 0 {
		w := screenW
		h := screenH
		if w <= 0 {
			w = 1280
		}
		if h <= 0 {
			h = 800
		}
		hx := float64(x) / float64(w)
		hy := float64(y) / float64(h)
		hx = math.Max(0.06, math.Min(0.94, hx))
		hy = math.Max(0.06, math.Min(0.92, hy))
		return math.Round(hx*1000) / 1000, math.Round(hy*1000) / 1000, true
	}
	// Deterministic focal callout anchor when no pointer coordinate was recorded on the frame.
	presets := [][2]float64{
		{0.28, 0.24},
		{0.52, 0.38},
		{0.64, 0.30},
		{0.42, 0.52},
		{0.70, 0.44},
		{0.35, 0.62},
	}
	p := presets[fallbackIdx%len(presets)]
	return p[0], p[1], true
}

func buildBaselineGuide(snap marketplace.SessionSnapshotV1, sig guideSignals) StructuredGuide {
	title := cleanGuideTitle(snap.Title)
	hasVisuals := len(sig.keyframes) > 0 || snap.ScreenshotCount > 0

	var steps []GuideStep
	if len(sig.keyframes) > 0 {
		for idx, kf := range sig.keyframes {
			if len(steps) >= 7 {
				break
			}
			stepNum := len(steps) + 1
			cleanURL := CleanProductURL(kf.URL)
			stepHref := "/app/runs/" + kf.RunID
			if kf.ShareID != "" {
				stepHref = "/s/" + kf.ShareID
			}
			hx, hy, hasHS := normalizeHotspot(kf.X, kf.Y, kf.ScreenW, kf.ScreenH, idx)
			boxes, piiStatus := auditplugins.DetectKeyframePII(kf, snap.Runs, nil)

			actionType := "navigate"
			trig := strings.ToLower(strings.TrimSpace(kf.Trigger))
			switch {
			case idx == len(sig.keyframes)-1 && len(sig.keyframes) > 1:
				actionType = "verify"
			case strings.Contains(trig, "click") || (kf.X > 0 && kf.Y > 0):
				actionType = "click"
			case strings.Contains(trig, "key") || strings.Contains(trig, "type"):
				actionType = "input"
			}

			rawLabel := strings.TrimSpace(kf.Caption)
			if rawLabel == "" {
				rawLabel = strings.TrimSpace(kf.Window)
			}
			if rawLabel == "" && cleanURL != "" {
				rawLabel = "Open " + cleanURL
			}
			if rawLabel == "" {
				rawLabel = fmt.Sprintf("Complete step %d in %s", stepNum, nonEmpty(kf.App, "the application"))
			}

			stepTitle := clipText(rawLabel, 68)
			uiElem := nonEmpty(cleanURL, nonEmpty(kf.Window, nonEmpty(kf.App, "Application UI")))
			custInstr := buildCustomerInstruction(stepNum, actionType, rawLabel, cleanURL, kf.App)
			expected := buildExpectedResult(stepNum, len(sig.keyframes), rawLabel, cleanURL)
			internalNote := fmt.Sprintf("Captured in %s (run %s, frame #%d).", nonEmpty(kf.App, "browser"), shortID(kf.RunID), kf.Seq)
			if kf.X > 0 && kf.Y > 0 {
				internalNote = fmt.Sprintf("Recorded %s at (%d, %d) in %s (run %s, frame #%d).", nonEmpty(kf.Trigger, "interaction"), kf.X, kf.Y, nonEmpty(kf.App, "browser"), shortID(kf.RunID), kf.Seq)
			}
			if len(sig.codeTouches) > 0 {
				internalNote += fmt.Sprintf(" Backed by %s.", sig.codeTouches[idx%len(sig.codeTouches)].File)
			}

			callout := fmt.Sprintf("Step %d · %s", stepNum, clipText(stepTitle, 36))
			steps = append(steps, GuideStep{
				StepNumber:          stepNum,
				Title:               stepTitle,
				ActionType:          actionType,
				UIElement:           clipText(uiElem, 64),
				PageURL:             cleanURL,
				RawURL:              kf.URL,
				CustomerInstruction: custInstr,
				InternalNote:        internalNote,
				ExpectedResult:      expected,
				CalloutLabel:        callout,
				HasHotspot:          hasHS,
				HotspotX:            hx,
				HotspotY:            hy,
				RunID:               kf.RunID,
				BranchID:            kf.BranchID,
				Seq:                 kf.Seq,
				ThumbPath:           kf.ThumbPath,
				FullPath:            kf.FullPath,
				PIIStatus:           piiStatus,
				PIIBoxes:            boxes,
				StepHref:            stepHref,
			})
		}
	} else {
		// Synthesize a structured walkthrough from routes, UI/API code touches, and verified commands when no screenshots were recorded.
		stepNum := 1
		if len(sig.routesTouched) > 0 {
			rt := sig.routesTouched[0]
			steps = append(steps, GuideStep{
				StepNumber:          stepNum,
				Title:               "Navigate to " + rt,
				ActionType:          "navigate",
				UIElement:           rt,
				PageURL:             rt,
				CustomerInstruction: fmt.Sprintf("Open `%s` in your workspace browser while signed in with the required account permissions.", rt),
				InternalNote:        "Route extracted from verified session code changes and request handlers.",
				ExpectedResult:      fmt.Sprintf("The `%s` view loads with active controls ready.", rt),
				CalloutLabel:        "Step 1 · Open route",
			})
			stepNum++
		}
		for _, ct := range sig.codeTouches {
			if len(steps) >= 4 {
				break
			}
			if ct.Role == "Test Coverage" {
				continue
			}
			steps = append(steps, GuideStep{
				StepNumber:          stepNum,
				Title:               fmt.Sprintf("Configure & apply %s workflow", strings.TrimSuffix(path.Base(ct.File), path.Ext(ct.File))),
				ActionType:          "configure",
				UIElement:           path.Base(ct.File),
				CustomerInstruction: fmt.Sprintf("Follow the updated %s workflow introduced in `%s` and confirm your desired settings.", strings.ToLower(ct.Role), path.Base(ct.File)),
				InternalNote:        fmt.Sprintf("%s `%s` (%s).", strings.Title(ct.Action), ct.File, ct.Role),
				ExpectedResult:      "Configuration changes are saved and reflected immediately.",
				CalloutLabel:        fmt.Sprintf("Step %d · Apply changes", stepNum),
				StepHref:            ct.StepHref,
			})
			stepNum++
		}
		if len(sig.passingChecks) > 0 {
			chk := sig.passingChecks[0]
			steps = append(steps, GuideStep{
				StepNumber:          stepNum,
				Title:               "Verify expected behavior",
				ActionType:          "verify",
				UIElement:           chk.Check,
				CommandSnippet:      chk.Command,
				CustomerInstruction: "Confirm the completed state and verify that all expected outputs render cleanly without errors.",
				InternalNote:        fmt.Sprintf("Verified in session via `%s` (%s).", chk.Command, chk.RunStep),
				ExpectedResult:      chk.Check + " (exit 0).",
				CalloutLabel:        fmt.Sprintf("Step %d · Verified", stepNum),
			})
		}
		if len(steps) == 0 {
			steps = append(steps, GuideStep{
				StepNumber:          1,
				Title:               clipText(title, 64),
				ActionType:          "walkthrough",
				UIElement:           nonEmpty(snap.GitRepo, "Workspace"),
				CustomerInstruction: fmt.Sprintf("Complete the %s workflow in your workspace and confirm the updated state.", title),
				InternalNote:        fmt.Sprintf("Synthesized from session %s (%d run(s), %d step(s)).", snap.SessionID, snap.RunCount, snap.StepCount),
				ExpectedResult:      "Workflow completes cleanly.",
				CalloutLabel:        "Step 1 · Complete workflow",
				StepHref:            "/app/sessions/" + snap.SessionID,
			})
		}
	}

	// Score calculation (0..100) grounded in visual proof, passing checks, route context, and error cleanliness.
	score := 74
	if hasVisuals {
		score += 14
		if len(sig.keyframes) >= 2 {
			score += 5
		}
	} else {
		score -= 12
	}
	if len(sig.passingChecks) > 0 {
		score += 5
	}
	if len(sig.routesTouched) > 0 {
		score += 2
	}
	if snap.ErrorCount > 0 && len(sig.passingChecks) == 0 {
		score -= 8
	}
	if score > 99 {
		score = 99
	}
	if score < 35 {
		score = 35
	}

	verdict := VerdictPublishReady
	audience := "Customer & Internal"
	verdictReason := fmt.Sprintf("Backed by %d annotated visual moment(s) and %d verified check(s) — ready for customer help-center publishing or HTML embed.", len(sig.keyframes), len(sig.passingChecks))
	if !hasVisuals {
		if len(sig.passingChecks) > 0 {
			verdict = VerdictCLIRunbook
			audience = "Internal & Developer Docs"
			verdictReason = "Synthesized from verified CLI commands, routes, and code changes (record browser frames via loopback DevTools for annotated visual cards)."
		} else {
			verdict = VerdictInternalWalkthrough
			audience = "Internal Playbook"
			verdictReason = "Structured internal walkthrough synthesized from session traces; add browser verification frames before external customer publishing."
		}
	}

	estMin := maxInt(1, (len(steps)+1)/2)
	estTime := fmt.Sprintf("%d min", estMin)

	var prereqs []PrerequisiteItem
	prereqs = append(prereqs, PrerequisiteItem{
		Label:  "Workspace Access",
		Detail: "Signed-in account with access to the target feature or workspace view.",
		Kind:   "role",
	})
	if len(sig.routesTouched) > 0 {
		prereqs = append(prereqs, PrerequisiteItem{
			Label:  "Starting Route",
			Detail: fmt.Sprintf("Begin from `%s` in your browser.", sig.routesTouched[0]),
			Kind:   "url",
		})
	}
	if snap.GitRepo != "" {
		prereqs = append(prereqs, PrerequisiteItem{
			Label:  "Release Context",
			Detail: fmt.Sprintf("Verified on `%s`%s.", snap.GitRepo, branchSuffix(snap.GitBranch)),
			Kind:   "env",
		})
	}

	var nodes []FlowNode
	for i, st := range steps {
		kind := "action"
		if i == 0 {
			kind = "start"
		} else if i == len(steps)-1 {
			kind = "done"
		}
		sub := nonEmpty(st.PageURL, nonEmpty(st.UIElement, strings.ToUpper(st.ActionType)))
		nodes = append(nodes, FlowNode{
			ID:         fmt.Sprintf("step-%d", st.StepNumber),
			StepNumber: st.StepNumber,
			Label:      st.Title,
			Sublabel:   sub,
			Kind:       kind,
		})
	}

	var trouble []TroubleshootingItem
	if len(sig.failedCommands) > 0 {
		trouble = append(trouble, TroubleshootingItem{
			Symptom:    "Verification or setup command exits with a non-zero status",
			Cause:      "Mid-session verification encountered: " + sig.failedCommands[0],
			Resolution: "Ensure local dependencies, environment variables, and active workspace permissions match the verified final run before retrying.",
		})
	}
	trouble = append(trouble,
		TroubleshootingItem{
			Symptom:    "Expected page or action button is not visible",
			Cause:      "Your account may lack organization/team enablement or be viewing a cached state.",
			Resolution: "Verify your role and plugin/feature enablement in Settings, then refresh the page.",
		},
	)
	if hasVisuals {
		trouble = append(trouble, TroubleshootingItem{
			Symptom:    "Shared guide hides account emails on visual steps",
			Cause:      "GuideCraft enforces irreversible pixel PII masking whenever a guide is shared beyond Private.",
			Resolution: "This is intentional share-safe protection so help-center and customer links never expose internal developer identities.",
		})
	}

	receipts := sig.passingChecks
	if len(receipts) == 0 {
		receipts = append(receipts, VerificationItem{
			Check:   "Completed session replay recorded",
			Status:  "Verified",
			Detail:  fmt.Sprintf("Captured %d run(s) and %d timeline event(s) in session %s.", snap.RunCount, snap.StepCount, snap.SessionID),
			RunStep: "session",
		})
	}

	summary := fmt.Sprintf("Step-by-step %d-step walkthrough for %s, grounded in %d verified run(s), %d visual capture(s), and %d passing check(s).",
		len(steps), title, maxInt(1, snap.RunCount), len(sig.keyframes), len(sig.passingChecks))

	kpis := []KPICard{
		{
			Label:    "Guide Readiness",
			Badge:    fmt.Sprintf("%d / 100", score),
			Headline: verdict,
			Detail:   fmt.Sprintf("%d step(s) · %s read", len(steps), estTime),
			Severity: scoreSeverity(score),
			JumpSec:  "sec-walkthrough",
		},
		{
			Label:    "Visual Coverage",
			Badge:    fmt.Sprintf("%d frame(s)", len(sig.keyframes)),
			Headline: visualCoverageHeadline(len(sig.keyframes)),
			Detail:   "Numbered hotspot callouts + share-safe PII masking",
			Severity: boolSev(hasVisuals),
			JumpSec:  "sec-walkthrough",
		},
		{
			Label:    "Verified Flow",
			Badge:    fmt.Sprintf("%d check(s)", len(receipts)),
			Headline: "Grounded in real session",
			Detail:   fmt.Sprintf("%d route(s) · %d file touch(es)", len(sig.routesTouched), len(sig.codeTouches)),
			Severity: "verified",
			JumpSec:  "sec-verification",
		},
		{
			Label:    "Portable Exports",
			Badge:    "MD + HTML",
			Headline: "Help-Center & Embed Ready",
			Detail:   "Copy clean Markdown or standalone HTML widget",
			Severity: "verified",
			JumpSec:  "sec-exports",
		},
	}

	return StructuredGuide{
		GuideTitle:           title,
		Subtitle:             fmt.Sprintf("Annotated %d-step product walkthrough (%s)", len(steps), estTime),
		Summary:              summary,
		Audience:             audience,
		EstimatedTime:        estTime,
		ReadinessScore:       score,
		Verdict:              verdict,
		VerdictReason:        verdictReason,
		TargetPersonas:       []string{"Customers & End Users", "Product & PM Demos", "Support & Success Teams"},
		KPIs:                 kpis,
		Prerequisites:        prereqs,
		Steps:                steps,
		Flow:                 FlowDiagram{Title: "Interactive User Journey Map", Caption: "Click any stage to jump directly to its annotated walkthrough card.", Nodes: nodes},
		VerificationReceipts: receipts,
		Troubleshooting:      trouble,
		ImplementationLinks:  sig.codeTouches,
		RunMatrix:            sig.runMatrix,
	}
}

func buildCustomerInstruction(stepNum int, actionType, rawLabel, cleanURL, app string) string {
	switch actionType {
	case "navigate":
		if cleanURL != "" {
			return fmt.Sprintf("Open `%s` in %s to view **%s**.", cleanURL, nonEmpty(app, "your browser"), rawLabel)
		}
		return fmt.Sprintf("Open **%s** in %s to begin.", rawLabel, nonEmpty(app, "the application"))
	case "click":
		if cleanURL != "" {
			return fmt.Sprintf("On `%s`, select the highlighted control (**%s**) indicated by callout **#%d**.", cleanURL, rawLabel, stepNum)
		}
		return fmt.Sprintf("Click the highlighted control (**%s**) marked by callout **#%d**.", rawLabel, stepNum)
	case "input":
		return fmt.Sprintf("Enter the required values in **%s** (callout **#%d**) and submit.", rawLabel, stepNum)
	case "verify":
		if cleanURL != "" {
			return fmt.Sprintf("Review `%s` and confirm **%s** is active and matches the verified state shown.", cleanURL, rawLabel)
		}
		return fmt.Sprintf("Confirm **%s** displays the completed state shown in callout **#%d**.", rawLabel, stepNum)
	default:
		return fmt.Sprintf("Complete **%s** as shown in step **#%d**.", rawLabel, stepNum)
	}
}

func buildExpectedResult(stepNum, totalSteps int, rawLabel, cleanURL string) string {
	if stepNum == totalSteps {
		if cleanURL != "" {
			return fmt.Sprintf("`%s` reflects the completed configuration (%s) with zero errors.", cleanURL, clipText(rawLabel, 56))
		}
		return fmt.Sprintf("The workflow finishes in the verified state (%s).", clipText(rawLabel, 56))
	}
	if cleanURL != "" {
		return fmt.Sprintf("`%s` updates to show %s and unlocks Step %d.", cleanURL, clipText(rawLabel, 52), stepNum+1)
	}
	return fmt.Sprintf("%s is visible and ready for Step %d.", clipText(rawLabel, 56), stepNum+1)
}

type vertexGuideOverlay struct {
	GuideTitle     string   `json:"guide_title"`
	Subtitle       string   `json:"subtitle"`
	Summary        string   `json:"summary"`
	ReadinessScore int      `json:"readiness_score"`
	Verdict        string   `json:"verdict"`
	VerdictReason  string   `json:"verdict_reason"`
	TargetPersonas []string `json:"target_personas"`
	Prerequisites  []struct {
		Label  string `json:"label"`
		Detail string `json:"detail"`
		Kind   string `json:"kind"`
	} `json:"prerequisites"`
	Steps []struct {
		StepNumber          int                          `json:"step_number"`
		Title               string                       `json:"title"`
		ActionType          string                       `json:"action_type"`
		UIElement           string                       `json:"ui_element"`
		CustomerInstruction string                       `json:"customer_instruction"`
		InternalNote        string                       `json:"internal_note"`
		ExpectedResult      string                       `json:"expected_result"`
		CalloutLabel        string                       `json:"callout_label"`
		HotspotX            float64                      `json:"hotspot_x"`
		HotspotY            float64                      `json:"hotspot_y"`
		PIIBoxes            []auditplugins.NormalizedBox `json:"pii_boxes"`
	} `json:"steps"`
	Troubleshooting []TroubleshootingItem `json:"troubleshooting"`
}

// Generate synthesizes a complete StructuredGuide, clean help-center Markdown,
// and a standalone embeddable HTML tutorial from a completed 23step session.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1) (GenerationResult, error) {
	sig := extractGuideSignals(snap)
	sg := buildBaselineGuide(snap, sig)

	vertexModel := "deterministic-local"
	var inTok, outTok int64
	if strings.TrimSpace(g.cfg.Endpoint) != "" || strings.TrimSpace(g.cfg.ProjectID) != "" {
		if aiOverlay, modelUsed, it, ot, err := g.callVertex(ctx, snap, sig, sg); err == nil {
			sg = mergeVertexGuide(sg, aiOverlay)
			vertexModel = modelUsed
			inTok = it
			outTok = ot
		}
	}

	// Finalize PII boxes on every visual step so shared guides always serve baked masked JPEGs.
	for i := range sg.Steps {
		st := &sg.Steps[i]
		if st.RunID == "" || st.Seq < 1 {
			continue
		}
		kf := findKeyframe(snap.Keyframes, st.RunID, st.Seq)
		boxes, status := auditplugins.DetectKeyframePII(kf, snap.Runs, st.PIIBoxes)
		st.PIIBoxes = boxes
		if st.PIIStatus == "" {
			st.PIIStatus = status
		}
	}

	// Keep FlowDiagram labels synced with any AI-refined step titles.
	if len(sg.Flow.Nodes) == len(sg.Steps) {
		for i := range sg.Steps {
			sg.Flow.Nodes[i].Label = sg.Steps[i].Title
			sg.Flow.Nodes[i].Sublabel = nonEmpty(sg.Steps[i].PageURL, nonEmpty(sg.Steps[i].UIElement, strings.ToUpper(sg.Steps[i].ActionType)))
		}
	}

	md := RenderMarkdown(sg, snap)
	embedHTML := RenderEmbedHTML(sg, snap, "")
	return GenerationResult{
		Structured:   sg,
		Markdown:     md,
		EmbedHTML:    embedHTML,
		VertexModel:  vertexModel,
		InputTokens:  inTok,
		OutputTokens: outTok,
	}, nil
}

func (g *Generator) callVertex(ctx context.Context, snap marketplace.SessionSnapshotV1, sig guideSignals, base StructuredGuide) (vertexGuideOverlay, string, int64, int64, error) {
	var zero vertexGuideOverlay
	model := nonEmpty(g.cfg.Model, lastlook.DefaultVertexModel)
	client := g.cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 75 * time.Second}
	}

	var urlStr string
	if strings.TrimSpace(g.cfg.Endpoint) != "" {
		urlStr = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
			strings.TrimRight(strings.TrimSpace(g.cfg.Endpoint), "/"),
			nonEmpty(g.cfg.ProjectID, "step23-local"),
			g.cfg.Location,
			model,
		)
	} else {
		host := fmt.Sprintf("https://%s-aiplatform.googleapis.com", g.cfg.Location)
		if g.cfg.Location == "global" {
			host = "https://aiplatform.googleapis.com"
		}
		urlStr = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
			host, g.cfg.ProjectID, g.cfg.Location, model)
	}

	bearer := strings.TrimSpace(g.cfg.APIKey)
	if bearer == "" && strings.TrimSpace(g.cfg.Endpoint) == "" {
		creds, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return zero, "", 0, 0, err
		}
		tok, err := creds.TokenSource.Token()
		if err != nil {
			return zero, "", 0, 0, err
		}
		bearer = tok.AccessToken
	}

	var promptBuf strings.Builder
	promptBuf.WriteString("You are GuideCraft, 23step's product-walkthrough & customer-tutorial author. Transform this verified coding/browser session strictly from the recorded 23step telemetry into an accurate, jargon-free customer help-center guide + internal support notes.\n")
	promptBuf.WriteString("Return JSON matching {guide_title, subtitle, summary, readiness_score, verdict, verdict_reason, target_personas, prerequisites:[{label,detail,kind}], steps:[{step_number,title,action_type,ui_element,customer_instruction,internal_note,expected_result,callout_label,hotspot_x,hotspot_y,pii_boxes:[{x,y,w,h,tag}]}], troubleshooting:[{symptom,cause,resolution}]}.\n")
	fmt.Fprintf(&promptBuf, "Session: %s (%s) | Repo: %s@%s | Baseline steps: %d | Keyframes: %d\n",
		snap.Title, snap.SessionID, snap.GitRepo, snap.GitBranch, len(base.Steps), len(sig.keyframes))
	for i, p := range sig.prompts {
		if i >= 3 {
			break
		}
		fmt.Fprintf(&promptBuf, "PROMPT #%d: %s\n", i+1, clipText(p, 500))
	}
	for _, st := range base.Steps {
		fmt.Fprintf(&promptBuf, "BASELINE STEP %d: title=%q url=%q hotspot=(%.2f,%.2f) note=%q\n",
			st.StepNumber, st.Title, st.PageURL, st.HotspotX, st.HotspotY, st.InternalNote)
	}
	for _, ct := range sig.codeTouches {
		fmt.Fprintf(&promptBuf, "TOUCHED %s (%s): %s\n", ct.File, ct.Role, ct.Summary)
	}

	parts := []map[string]any{{"text": promptBuf.String()}}
	hasImages := false
	for i, kf := range sig.keyframes {
		if i >= 4 || kf.JPEGBase64 == "" {
			continue
		}
		hasImages = true
		parts = append(parts,
			map[string]any{"text": fmt.Sprintf("Step %d keyframe (run=%s seq=%d url=%s click=%d,%d): refine hotspot_x/hotspot_y [0..1] on the target control and list pii_boxes [{x,y,w,h,tag}] over any visible emails or personal identifiers.", i+1, kf.RunID, kf.Seq, CleanProductURL(kf.URL), kf.X, kf.Y)},
			map[string]any{"inlineData": map[string]any{"mimeType": "image/jpeg", "data": kf.JPEGBase64}},
		)
	}

	genCfg := map[string]any{
		"temperature":      0.15,
		"responseMimeType": "application/json",
		"maxOutputTokens":  4096,
	}
	if hasImages {
		genCfg["mediaResolution"] = "MEDIA_RESOLUTION_MEDIUM"
	}
	if g.cfg.ThinkingLevel != "" {
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": g.cfg.ThinkingLevel}
	}
	rawReq, _ := json.Marshal(map[string]any{
		"contents":         []map[string]any{{"role": "user", "parts": parts}},
		"generationConfig": genCfg,
	})

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, urlStr, bytes.NewReader(rawReq))
	if err != nil {
		return zero, "", 0, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		httpReq.Header.Set("Authorization", "Bearer "+bearer)
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return zero, "", 0, 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 300 {
		return zero, "", 0, 0, fmt.Errorf("vertex status %d", resp.StatusCode)
	}

	var vResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int64 `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
		ModelVersion string `json:"modelVersion"`
	}
	if err := json.Unmarshal(body, &vResp); err != nil || len(vResp.Candidates) == 0 {
		return zero, "", 0, 0, fmt.Errorf("invalid vertex response")
	}
	var jsonText string
	for _, pt := range vResp.Candidates[0].Content.Parts {
		if !pt.Thought && strings.TrimSpace(pt.Text) != "" {
			jsonText = strings.TrimSpace(pt.Text)
			break
		}
	}
	jsonText = strings.TrimPrefix(jsonText, "```json")
	jsonText = strings.TrimPrefix(jsonText, "```")
	jsonText = strings.TrimSuffix(jsonText, "```")
	var parsed vertexGuideOverlay
	if err := json.Unmarshal([]byte(strings.TrimSpace(jsonText)), &parsed); err != nil {
		return zero, "", 0, 0, err
	}
	return parsed, nonEmpty(vResp.ModelVersion, model), vResp.UsageMetadata.PromptTokenCount, (vResp.UsageMetadata.CandidatesTokenCount + vResp.UsageMetadata.ThoughtsTokenCount), nil
}

func mergeVertexGuide(base StructuredGuide, ai vertexGuideOverlay) StructuredGuide {
	if strings.TrimSpace(ai.GuideTitle) != "" {
		base.GuideTitle = strings.TrimSpace(ai.GuideTitle)
	}
	if strings.TrimSpace(ai.Subtitle) != "" {
		base.Subtitle = strings.TrimSpace(ai.Subtitle)
	}
	if strings.TrimSpace(ai.Summary) != "" {
		base.Summary = strings.TrimSpace(ai.Summary)
	}
	if ai.ReadinessScore >= 20 && ai.ReadinessScore <= 100 {
		base.ReadinessScore = ai.ReadinessScore
		if len(base.KPIs) > 0 {
			base.KPIs[0].Badge = fmt.Sprintf("%d / 100", base.ReadinessScore)
		}
	}
	if validVerdict(ai.Verdict) {
		base.Verdict = ai.Verdict
		if len(base.KPIs) > 0 {
			base.KPIs[0].Headline = base.Verdict
		}
	}
	if strings.TrimSpace(ai.VerdictReason) != "" {
		base.VerdictReason = strings.TrimSpace(ai.VerdictReason)
	}
	if len(ai.TargetPersonas) > 0 {
		base.TargetPersonas = ai.TargetPersonas
	}
	if len(ai.Prerequisites) > 0 {
		prereqs := make([]PrerequisiteItem, 0, len(ai.Prerequisites))
		for _, p := range ai.Prerequisites {
			if strings.TrimSpace(p.Label) != "" && strings.TrimSpace(p.Detail) != "" {
				prereqs = append(prereqs, PrerequisiteItem{
					Label:  strings.TrimSpace(p.Label),
					Detail: strings.TrimSpace(p.Detail),
					Kind:   nonEmpty(p.Kind, "role"),
				})
			}
		}
		if len(prereqs) > 0 {
			base.Prerequisites = prereqs
		}
	}
	if len(ai.Steps) > 0 {
		for _, ast := range ai.Steps {
			idx := ast.StepNumber - 1
			if idx < 0 || idx >= len(base.Steps) {
				continue
			}
			dst := &base.Steps[idx]
			if strings.TrimSpace(ast.Title) != "" {
				dst.Title = strings.TrimSpace(ast.Title)
			}
			if strings.TrimSpace(ast.ActionType) != "" {
				dst.ActionType = strings.ToLower(strings.TrimSpace(ast.ActionType))
			}
			if strings.TrimSpace(ast.UIElement) != "" {
				dst.UIElement = strings.TrimSpace(ast.UIElement)
			}
			if strings.TrimSpace(ast.CustomerInstruction) != "" {
				dst.CustomerInstruction = strings.TrimSpace(ast.CustomerInstruction)
			}
			if strings.TrimSpace(ast.InternalNote) != "" {
				dst.InternalNote = strings.TrimSpace(ast.InternalNote)
			}
			if strings.TrimSpace(ast.ExpectedResult) != "" {
				dst.ExpectedResult = strings.TrimSpace(ast.ExpectedResult)
			}
			if strings.TrimSpace(ast.CalloutLabel) != "" {
				dst.CalloutLabel = strings.TrimSpace(ast.CalloutLabel)
			}
			if ast.HotspotX > 0.02 && ast.HotspotX < 0.98 && ast.HotspotY > 0.02 && ast.HotspotY < 0.98 {
				dst.HotspotX = ast.HotspotX
				dst.HotspotY = ast.HotspotY
				dst.HasHotspot = true
			}
			if len(ast.PIIBoxes) > 0 {
				dst.PIIBoxes = append(dst.PIIBoxes, ast.PIIBoxes...)
			}
		}
	}
	if len(ai.Troubleshooting) > 0 {
		base.Troubleshooting = ai.Troubleshooting
	}
	return base
}

func validVerdict(v string) bool {
	switch strings.TrimSpace(v) {
	case VerdictPublishReady, VerdictInternalWalkthrough, VerdictCLIRunbook:
		return true
	default:
		return false
	}
}

// RenderMarkdown produces a clean, copy-ready customer help-center Markdown tutorial.
func RenderMarkdown(sg StructuredGuide, snap marketplace.SessionSnapshotV1) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", nonEmpty(sg.GuideTitle, snap.Title))
	fmt.Fprintf(&b, "> **%s** · Estimated time: **%s** · Readiness: **%d/100**\n\n",
		nonEmpty(sg.Verdict, VerdictPublishReady), nonEmpty(sg.EstimatedTime, "2 min"), sg.ReadinessScore)
	if sg.Summary != "" {
		fmt.Fprintf(&b, "%s\n\n", sg.Summary)
	}

	if len(sg.Prerequisites) > 0 {
		b.WriteString("## Before You Begin\n\n")
		for _, pr := range sg.Prerequisites {
			fmt.Fprintf(&b, "- **%s:** %s\n", pr.Label, pr.Detail)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Step-by-Step Guide\n\n")
	for _, st := range sg.Steps {
		fmt.Fprintf(&b, "### Step %d: %s\n\n", st.StepNumber, st.Title)
		if st.PageURL != "" {
			fmt.Fprintf(&b, "- **Route / View:** `%s`\n", st.PageURL)
		}
		fmt.Fprintf(&b, "%s\n\n", st.CustomerInstruction)
		if st.CommandSnippet != "" {
			fmt.Fprintf(&b, "```bash\n%s\n```\n\n", st.CommandSnippet)
		}
		if st.RedactedThumb != "" {
			fmt.Fprintf(&b, "![Step %d: %s](%s)\n\n", st.StepNumber, st.Title, st.RedactedThumb)
		} else if st.ThumbPath != "" {
			fmt.Fprintf(&b, "![Step %d: %s](%s)\n\n", st.StepNumber, st.Title, st.ThumbPath)
		}
		if st.ExpectedResult != "" {
			fmt.Fprintf(&b, "> **Expected result:** %s\n\n", st.ExpectedResult)
		}
	}

	if len(sg.Troubleshooting) > 0 {
		b.WriteString("## Troubleshooting & FAQ\n\n")
		for _, tr := range sg.Troubleshooting {
			fmt.Fprintf(&b, "- **%s**\n  - *Cause:* %s\n  - *Resolution:* %s\n", tr.Symptom, tr.Cause, tr.Resolution)
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()) + "\n"
}

// RenderEmbedHTML produces a self-contained, embeddable HTML walkthrough widget
// with numbered visual hotspot pins, interactive step navigation, and share-safe image URLs.
func RenderEmbedHTML(sg StructuredGuide, snap marketplace.SessionSnapshotV1, baseURL string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	resolveImg := func(st GuideStep) string {
		src := nonEmpty(st.RedactedThumb, st.ThumbPath)
		if src == "" {
			return ""
		}
		if baseURL != "" && strings.HasPrefix(src, "/") {
			return baseURL + src
		}
		return src
	}

	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	fmt.Fprintf(&b, "<title>%s · Guide</title>\n", html.EscapeString(nonEmpty(sg.GuideTitle, snap.Title)))
	b.WriteString(`<style>
.gc-embed{font-family:system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;max-width:860px;margin:24px auto;background:#0b1120;color:#f1f5f9;border:1px solid #1e293b;border-radius:14px;padding:24px;box-sizing:border-box;overflow-wrap:anywhere}
.gc-embed *{box-sizing:border-box}
.gc-head{border-bottom:1px solid #1e293b;padding-bottom:16px;margin-bottom:18px}
.gc-kicker{display:inline-block;font:700 11px/1.3 ui-monospace,SFMono-Regular,Menlo,monospace;text-transform:uppercase;letter-spacing:.06em;color:#38bdf8;background:rgba(56,189,248,.12);border:1px solid rgba(56,189,248,.32);padding:3px 9px;border-radius:999px;margin-bottom:8px;max-width:100%}
.gc-head h1{margin:0 0 6px;font-size:22px;line-height:1.3;color:#f8fafc;overflow-wrap:anywhere}
.gc-head p{margin:0;color:#94a3b8;font-size:14px;line-height:1.55;overflow-wrap:anywhere}
.gc-tabs{display:flex;flex-wrap:wrap;gap:6px;margin-bottom:16px}
.gc-tab{background:#111a2e;color:#cbd5e1;border:1px solid #23324d;border-radius:999px;padding:5px 12px;font:600 12px/1.3 ui-monospace,monospace;cursor:pointer}
.gc-tab.is-active{background:rgba(52,211,153,.16);color:#6ee7b7;border-color:rgba(52,211,153,.5)}
.gc-step{border:1px solid #1e293b;border-radius:12px;padding:18px;background:#0f172a;margin-bottom:14px;min-width:0;max-width:100%}
.gc-step-top{display:flex;align-items:center;gap:8px 10px;margin-bottom:8px;flex-wrap:wrap;min-width:0}
.gc-num{display:inline-flex;align-items:center;justify-content:center;flex:none;width:26px;height:26px;border-radius:999px;background:#38bdf8;color:#061224;font:800 13px/1 ui-monospace,monospace}
.gc-route{display:inline-block;max-width:100%;font:500 12px/1.35 ui-monospace,monospace;color:#7dd3fc;background:#0b192e;padding:2px 8px;border-radius:6px;border:1px solid #1e3a5f;overflow-wrap:anywhere;word-break:break-word}
.gc-step h2{margin:0;font-size:16px;color:#f8fafc;min-width:0;overflow-wrap:anywhere}
.gc-instr{margin:8px 0 12px;font-size:14px;line-height:1.6;color:#e2e8f0;overflow-wrap:anywhere}
.gc-frame{position:relative;border-radius:10px;overflow:hidden;border:1px solid #23324d;background:#050811;margin:10px 0}
.gc-frame img{display:block;width:100%;height:auto}
.gc-pin{position:absolute;transform:translate(-14px,-50%);display:inline-flex;align-items:center;gap:6px;pointer-events:none;max-width:calc(100% - 12px)}
.gc-pin.is-flip-x{flex-direction:row-reverse;transform:translate(calc(-100% + 14px),-50%)}
.gc-pin-dot{flex:none;width:28px;height:28px;border-radius:999px;background:#10b981;color:#04130e;font:800 13px/28px ui-monospace,monospace;text-align:center;box-shadow:0 0 0 4px rgba(16,185,129,.32),0 4px 14px rgba(0,0,0,.65)}
.gc-pin-tag{background:rgba(9,14,26,.92);color:#ecfdf5;border:1px solid rgba(52,211,153,.55);border-radius:6px;padding:3px 8px;font:600 11px/1.2 ui-monospace,monospace;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:220px}
.gc-expect{margin:10px 0 0;padding:9px 12px;border-radius:8px;background:rgba(16,185,129,.1);border:1px solid rgba(52,211,153,.28);color:#d1fae5;font-size:13px;overflow-wrap:anywhere}
.gc-foot{margin-top:16px;padding-top:12px;border-top:1px solid #1e293b;display:flex;justify-content:space-between;flex-wrap:wrap;gap:6px 12px;font-size:12px;color:#64748b}
@media (max-width:640px){
.gc-embed{margin:10px max(10px,env(safe-area-inset-right,0px)) max(16px,env(safe-area-inset-bottom,0px)) max(10px,env(safe-area-inset-left,0px));padding:14px;border-radius:12px}
.gc-head{padding-bottom:12px;margin-bottom:14px}
.gc-head h1{font-size:18px}
.gc-tabs{flex-wrap:nowrap;overflow-x:auto;-webkit-overflow-scrolling:touch;padding-bottom:2px}
.gc-tab{flex:none;min-height:36px;padding:7px 12px}
.gc-step{padding:12px;margin-bottom:10px}
.gc-pin{transform:translate(-11px,-50%)}
.gc-pin.is-flip-x{transform:translate(calc(-100% + 11px),-50%)}
.gc-pin-dot{width:22px;height:22px;font-size:11px;line-height:22px;box-shadow:0 0 0 3px rgba(16,185,129,.32),0 3px 10px rgba(0,0,0,.65)}
.gc-pin-tag{font-size:10px;padding:2px 6px;max-width:min(160px,52vw)}
}
</style>
</head>
<body style="margin:0;background:#060913">
<article class="gc-embed" data-guidecraft-embed>
`)
	fmt.Fprintf(&b, `  <header class="gc-head"><span class="gc-kicker">Interactive Product Guide · %s</span><h1>%s</h1><p>%s</p></header>`+"\n",
		html.EscapeString(nonEmpty(sg.EstimatedTime, "2 min")),
		html.EscapeString(nonEmpty(sg.GuideTitle, snap.Title)),
		html.EscapeString(sg.Summary))

	if len(sg.Steps) > 1 {
		b.WriteString(`  <nav class="gc-tabs" aria-label="Guide steps">`)
		b.WriteString(`<button type="button" class="gc-tab is-active" data-gc-show="all">All Steps</button>`)
		for _, st := range sg.Steps {
			fmt.Fprintf(&b, `<button type="button" class="gc-tab" data-gc-show="%d">Step %d</button>`, st.StepNumber, st.StepNumber)
		}
		b.WriteString("</nav>\n")
	}

	for _, st := range sg.Steps {
		fmt.Fprintf(&b, `  <section class="gc-step" data-gc-step="%d">`+"\n", st.StepNumber)
		fmt.Fprintf(&b, `    <div class="gc-step-top"><span class="gc-num">%d</span><h2>%s</h2>`, st.StepNumber, html.EscapeString(st.Title))
		if st.PageURL != "" {
			fmt.Fprintf(&b, `<code class="gc-route">%s</code>`, html.EscapeString(st.PageURL))
		}
		b.WriteString("</div>\n")
		fmt.Fprintf(&b, `    <p class="gc-instr">%s</p>`+"\n", html.EscapeString(st.CustomerInstruction))
		if imgSrc := resolveImg(st); imgSrc != "" {
			b.WriteString(`    <div class="gc-frame">`)
			fmt.Fprintf(&b, `<img src="%s" alt="Step %d: %s" loading="lazy">`, html.EscapeString(imgSrc), st.StepNumber, html.EscapeString(st.Title))
			if st.HasHotspot {
				flipCls := ""
				if st.HotspotX > 0.55 {
					flipCls = " is-flip-x"
				}
				fmt.Fprintf(&b, `<span class="gc-pin%s" style="left:%.1f%%;top:%.1f%%"><span class="gc-pin-dot">%d</span><span class="gc-pin-tag">%s</span></span>`,
					flipCls, st.HotspotX*100.0, st.HotspotY*100.0, st.StepNumber, html.EscapeString(nonEmpty(st.CalloutLabel, st.Title)))
			}
			b.WriteString("</div>\n")
		}
		if st.ExpectedResult != "" {
			fmt.Fprintf(&b, `    <p class="gc-expect"><strong>Expected result:</strong> %s</p>`+"\n", html.EscapeString(st.ExpectedResult))
		}
		b.WriteString("  </section>\n")
	}

	b.WriteString(`  <footer class="gc-foot"><span>Generated with 23step GuideCraft</span><span>Verified product walkthrough</span></footer>
</article>
<script>
(function(){
  var root = document.querySelector("[data-guidecraft-embed]");
  if (!root) return;
  var tabs = root.querySelectorAll("[data-gc-show]");
  var cards = root.querySelectorAll("[data-gc-step]");
  tabs.forEach(function(btn){
    btn.addEventListener("click", function(){
      var v = btn.getAttribute("data-gc-show");
      tabs.forEach(function(t){ t.classList.toggle("is-active", t === btn); });
      cards.forEach(function(c){ c.hidden = !(v === "all" || c.getAttribute("data-gc-step") === v); });
    });
  });
})();
</script>
</body>
</html>
`)
	return b.String()
}

func findKeyframe(kfs []marketplace.SnapshotKeyframe, runID string, seq int) marketplace.SnapshotKeyframe {
	for _, kf := range kfs {
		if kf.RunID == runID && kf.Seq == seq {
			return kf
		}
	}
	return marketplace.SnapshotKeyframe{RunID: runID, Seq: seq}
}

func shortID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func branchSuffix(branch string) string {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return ""
	}
	return " (`" + branch + "`)"
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func scoreSeverity(score int) string {
	switch {
	case score >= 85:
		return "verified"
	case score >= 65:
		return "low"
	default:
		return "medium"
	}
}

func boolSev(ok bool) string {
	if ok {
		return "verified"
	}
	return "low"
}

func visualCoverageHeadline(n int) string {
	if n == 0 {
		return "CLI / Trace Only"
	}
	if n == 1 {
		return "1 Visual Moment"
	}
	return fmt.Sprintf("%d Visual Moments", n)
}
