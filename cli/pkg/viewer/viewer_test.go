package viewer

import (
	"bytes"
	"image/png"
	"strings"
	"testing"
)

func TestSharedViewerAssetsEmbeddedAndClean(t *testing.T) {
	assets := map[string][]byte{
		"viewer.css":        CoreCSS,
		"step.js":           StepJS,
		"runs.js":           RunsJS,
		"nav.js":            NavJS,
		"inter-latin.woff2": InterWoff2,
		"favicon.png":       FaviconPNG,
		"mark.png":          MarkPNG,
	}
	for name, raw := range assets {
		if len(raw) == 0 {
			t.Fatalf("embedded asset %s is empty", name)
		}
	}
	for _, icon := range []struct {
		name string
		raw  []byte
		size int
	}{
		{"mark.png", MarkPNG, 64},
		{"favicon.png", FaviconPNG, 32},
	} {
		img, err := png.Decode(bytes.NewReader(icon.raw))
		if err != nil {
			t.Fatalf("decode %s: %v", icon.name, err)
		}
		b := img.Bounds()
		if b.Dx() != icon.size || b.Dy() != icon.size {
			t.Fatalf("%s size = %dx%d, want %dx%d", icon.name, b.Dx(), b.Dy(), icon.size, icon.size)
		}
		var sumR, sumG, sumB, n uint64
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				r, g, bl, a := img.At(x, y).RGBA()
				r8, g8, b8, a8 := r>>8, g>>8, bl>>8, a>>8
				if a8 > 200 && !(r8 > 230 && g8 > 230 && b8 > 230) {
					sumR += uint64(r8)
					sumG += uint64(g8)
					sumB += uint64(b8)
					n++
				}
			}
		}
		if n == 0 || sumG <= sumB || sumG <= sumR {
			t.Fatalf("%s expected emerald green palette (G > B && G > R), got sums R=%d G=%d B=%d (n=%d)", icon.name, sumR, sumG, sumB, n)
		}
	}
	if !strings.Contains(StepPageTemplate, `id="sessiongraph"`) || !strings.Contains(StepPageTemplate, `id="toolgraphsec"`) || !strings.Contains(StepPageTemplate, `id="stage"`) {
		t.Fatalf("StepPageTemplate missing required player/graph containers")
	}
	if !strings.Contains(DashboardInlineScript, "data-trend-chart") || !strings.Contains(DashboardInlineScript, "data-chart-mode") {
		t.Fatalf("DashboardInlineScript missing trend chart switcher")
	}
	for _, needle := range []string{".dash-toolbar", ".trend-bars", ".usage-kpi-grid", ".is-search-active"} {
		if !strings.Contains(string(CoreCSS), needle) {
			t.Errorf("viewer.css missing expected rule %q", needle)
		}
	}
	if !strings.Contains(string(NavJS), `"/app/dashboard"`) {
		t.Errorf("nav.js missing /app/dashboard soft-nav support")
	}
	if !strings.Contains(string(StepJS), "syncActiveSearchMarks") {
		t.Errorf("step.js missing syncActiveSearchMarks search highlight helper")
	}
	for _, needle := range []string{
		"isSearchFilterActive",
		"momentMatchesStageFilter",
		"firstPlayableIndex",
		"lastAllowedOpeningIndex",
		"resolveOpeningTarget",
		"computeSearchMatches",
		"reconcileActiveIndexAfterFilterChange",
		"stripReplayFilterParams",
	} {
		if !strings.Contains(string(StepJS), needle) {
			t.Errorf("step.js missing expected filtered-playback helper %q", needle)
		}
	}
	if strings.Contains(string(StepJS), "step23_step_event_filters_v2") {
		t.Errorf("step.js must not persist replay filter state to localStorage")
	}

	// Strict Cloud-only leakage guard: paid plugins, billing, Team Brain, and
	// third-party analytics must never enter the shared open-source viewer assets.
	forbidden := []string{
		"/app/marketplace",
		"/app/billing",
		"/app/brain",
		"/app/admin",
		"polygraph",
		"robocop",
		"debtradar",
		"testforge",
		"schemawatch",
		"guidecraft",
		"shiplog",
		"techradar",
		"smartlook",
		"onboarding_wizard",
		"support_chat",
		"plugin_collab",
	}
	for _, tc := range []struct {
		name string
		text string
	}{
		{"viewer.css", string(CoreCSS)},
		{"step.js", string(StepJS)},
		{"runs.js", string(RunsJS)},
		{"nav.js", string(NavJS)},
		{"StepPageTemplate", StepPageTemplate},
	} {
		low := strings.ToLower(tc.text)
		for _, bad := range forbidden {
			if strings.Contains(low, bad) {
				t.Errorf("%s leaked Cloud-only token %q", tc.name, bad)
			}
		}
	}

	// Local mode omits Cloud-only visibility/discoverability controls; step.js
	// must guard them so mountStepInstance finishes cleanly without throwing.
	if !strings.Contains(string(StepJS), "if (vis && disc)") {
		t.Errorf("step.js must guard optional #visibility/#discoverability elements for local mode")
	}

	// SoftNav in nav.js must wire GET-form submit, popstate, and pageshow handlers
	// inside its own IIFE so filter submits, back/forward, and bfcache restore work.
	for _, needle := range []string{`window.addEventListener("popstate"`, `window.addEventListener("pageshow"`, `document.addEventListener("submit"`} {
		if !strings.Contains(string(NavJS), needle) {
			t.Errorf("nav.js missing required SoftNav listener %s", needle)
		}
	}

	// Progressive preview image upgrades in runs.js depend on CARD_FULL_DWELL_MS.
	if !strings.Contains(string(RunsJS), "var CARD_FULL_DWELL_MS =") {
		t.Errorf("runs.js missing CARD_FULL_DWELL_MS definition")
	}

	// Shared Live Overlay settings CSS & nav.js /app/settings + local Plugins upsell support.
	for _, needle := range []string{
		".overlay-tuning-card", ".overlay-settings-tabs", "button.overlay-settings-tab",
		".overlay-switch", ".overlay-preset-chip", ".p-dot.is-shot",
		".p-dot.is-yellow", ".p-dot.is-blue", ".p-dot.is-blue::after", ".p-dot.is-red", ".p-dot.is-red::after", ".dot-status-icon", ".agent-dot.is-done::after", ".agent-dot.is-error::after", ".agent-dot.is-quota::after", ".agent-dot.is-waiting::after", ".agent-dot.is-flash-yellow", ".agent-dot.is-flash-blue", ".agent-dot.is-flash-blue::after", ".agent-dot.is-flash-red", ".agent-dot.is-flash-red::after", ".agent-dock-rail.is-flash-red",
		".agent-rail-section", ".agent-rail-section-label", ".agent-rail-section-dots", "@keyframes agent-blink-yellow-core", "@keyframes agent-blink-blue-core", "@keyframes agent-quota-pulse",
		`.agent-shot-pop[data-pop-tone="active"]`, `.agent-shot-pop[data-pop-transition="starting-to-active"]`, `.agent-dot[data-dot-transition="starting-to-active"]`, "@keyframes agent-dot-ignite-active", "@keyframes agent-pop-tone-sweep", "@keyframes agent-pop-tone-beam",
		".chip-duration.is-completed .chip-icon { color: #38bdf8; }", ".sg-dot.is-stopped { background: #38bdf8; }",
		".agent-panel-resize", "--dock-panel-width", ".agent-shot-actions",
		".agent-rail-grip", ".agent-dock-stack", `[data-dock-edge="left"]`, `[data-dock-edge="top"]`, `[data-dock-edge="bottom"]`, `[data-dock-locked="true"]`,
		".overlay-edge-picker", "button.overlay-edge-btn",
		".agent-harness-copy-btn", ".plugin-btn-tooltip.is-copy-tip", ".plugin-tip-cmd", ".overlay-host-control",
		".agent-session-head-actions", "button.agent-session-head-btn", "button.agent-session-bg-btn.is-to-bg", "button.agent-session-bg-btn.is-to-live",
		"button.agent-text-expand-btn", ".agent-activity-row", ".agent-item-title.is-expanded", ".agent-item-activity.is-expanded",
		".agent-dot-popover-list", ".agent-dot-popover-list .agent-item.is-popover-hovered",
		".agent-plugins-upsell", ".local-plugins-hero", ".local-plugins-grid", ".local-plugins-catalog", ".local-plugins-suites", ".local-plugins-pill", ".local-btn-selfhost",
		".sessions-list", ".session-card", ".session-runs-mini", ".session-hero-meta",
		".chip.chip-session", ".chip.chip-repo", ".chip.chip-agent", ".chip.chip-killed",
	} {
		if !strings.Contains(string(CoreCSS), needle) {
			t.Errorf("viewer.css missing expected shared CSS rule %q", needle)
		}
	}
	for _, needle := range []string{
		`"/app/settings#live-overlay-settings"`, `"/app/settings"`, `"/app/plugins"`,
		`data-plugins-upsell`, `isLocalPluginsUpsell`, `https://23step.com`, `https://open.23step.com/#self-host`,
		`isWaitingFlashActive`, `isWaitingSurfaceFlashActive`, `questionSurfaceFlashEnabled`, `isDoneFlashActive`, `acknowledgeDoneFlash`, `acknowledgeAllDoneFlashes`,
		`acknowledgeWaitingFlash`, `acknowledgeAllWaitingFlashes`, `acknowledgeTransientDotBlink`, `acknowledgeDotBlink`, `acknowledgeSessionDoneFlashes`, `data-notif-option="question_surface_flash"`, `is-flash-yellow`, `is-flash-blue`, `is-flash-red`,
		`DONE_RAIL_LINGER_MS = 30000`, `railDoneUntil`, `RAIL_SECTIONS`, `railSectionForAgent`, `data-rail-section`,
		`progressDotColor`, `setDotStyle`, `resolveDotTone`, `syncShotPopDot`, `syncOpenFlashPopDot`, `triggerPopToneTransition`, `triggerDotToneTransition`, `resolveDotIconKind`, `makeDotStatusIconSVG`, `syncDotIcon`, `isAgentStarting`, `resolveAgentDotColor`, `resolvePluginDotProgress`, `isAgentError`, `waiting_for_question`, `--dot-progress`,
		`STORAGE_LOCAL_HOST`, `data-pop-harness-cli`, `data-shot-harness-cli`, `sanitizeCopyCli`, `data-tip-mono`, `setLocalHostname`,
		`data-pop-session-list`, `resolvePopoverSession`, `tagPopoverCompatAttrs`, `data-pop-title-expand`, `data-pop-activity-expand`, `data-shot-title-expand`, `data-shot-caption-expand`, `configureExpandableText`, `syncExpandButtons`, `activityExpandText`,
		`data-session-bg-btn`, `data-action-tip`, `/app/live/sessions/background`, `moveSessionBackground`, `makeSessionDismissIconSVG`, `manualBgOverrides`, `panelPointerDown`,
		`data-panel-resize`, `panelWidthPx`, `donePopupSec`, `donePopMs`, `expandedPromptTitle`, `data-overlay-tab`,
		`notifyPrivate`, `isPrivatePopupMuted`, `canShowDonePopupForAgent`, `pref-notify-private`, `question_shot`, `Questions & Screenshots`,
		`dockEdge`, `dockOffsetPct`, `dockLocked`, `computeDockDragPlacement`, `data-dock-drag`, `pref-dock-locked`, `btn-reset-dock-pos`, `data-dock-edge-btn`,
	} {
		if !strings.Contains(string(NavJS), needle) {
			t.Errorf("nav.js missing expected live widget/settings token %s", needle)
		}
	}
	for _, forbidden := range []string{`data-session-complete-btn`, `forceCompleteSession`, `is-flash-green`, `flashGreenUntil`, `pref-notify-start`, `pref-notify-question`, `pref-notify-done`, `pref-notify-screenshots`, `question_done`, `shortLabel: "Priv"`, `data-notif-badge`, `is-filtered`} {
		if strings.Contains(string(NavJS), forbidden) {
			t.Errorf("nav.js should no longer contain removed token %s", forbidden)
		}
	}
	for _, forbidden := range []string{`.is-flash-green`, `.p-dot.is-green`, `agent-blink-green-core`, `agent-waiting-ring`, `button.agent-notif-btn.is-filtered`, `.agent-notif-badge`} {
		if strings.Contains(string(CoreCSS), forbidden) {
			t.Errorf("viewer.css should no longer contain removed token %s", forbidden)
		}
	}
}

func TestRenderLiveOverlaySettingsCard(t *testing.T) {
	ossHTML := string(RenderLiveOverlaySettingsCard(LiveOverlaySettingsOptions{
		UIPrefsJSON:        `{"blurRadiusPx":10}`,
		Endpoint:           "/app/live/preferences",
		IncludePluginsNote: false,
	}))
	for _, want := range []string{
		`id="live-overlay-settings"`,
		`data-ui-endpoint="/app/live/preferences"`,
		`data-overlay-tab="display"`,
		`data-overlay-tab="notifications"`,
		`data-overlay-tab="animations"`,
		`data-overlay-panel="display"`,
		`data-overlay-panel="notifications"`,
		`data-overlay-panel="animations"`,
		`id="notif-events-matrix"`,
		`data-overlay-jump-tab="animations"`,
		`id="pref-notify-private"`,
		`id="pref-start-popups"`,
		`id="pref-question-popups"`,
		`id="pref-done-popups"`,
		`id="mode-notify-done"`,
		`id="mode-notify-screenshots"`,
		`id="web-overlay-toggle"`,
		`id="pref-show-logo"`,
		`id="pref-show-progress"`,
		`Use accurate progress bar`,
		`id="pref-panel-width"`,
		`id="val-panel-width"`,
		`id="pref-dock-locked"`,
		`id="btn-reset-dock-pos"`,
		`data-dock-edge-btn="right"`,
		`data-dock-edge-btn="left"`,
		`data-dock-edge-btn="top"`,
		`data-dock-edge-btn="bottom"`,
		`id="pref-local-hostname"`,
		`id="pref-local-hostname-list"`,
		`id="pref-local-hostname-clear"`,
		`id="local-hostname-status"`,
		`id="pref-blur-radius"`,
		`id="pref-done-sec"`,
		`id="val-done-sec"`,
		`id="pref-question-flash"`,
		`id="pref-question-surface-flash"`,
		`id="pref-flash-count"`,
		`id="pref-flash-speed"`,
		`id="pref-screenshot-popups"`,
		`id="pref-bg-shot-popup"`,
		`id="notif-preset-summary">Default<`,
		`id="pref-start-popups" type="checkbox" aria-label`,
		`id="pref-question-popups" type="checkbox" checked`,
		`id="pref-done-popups" type="checkbox" aria-label`,
		`id="pref-screenshot-popups" type="checkbox" checked`,
		`id="mode-notify-start">Blinks only<`,
		`id="mode-notify-done">Blinks only<`,
		`data-notif-preset="all"`,
		`data-notif-preset="question_shot"`,
		`data-notif-preset="quiet"`,
		`data-test="shot"`,
		`id="btn-reset-blink"`,
		`When an agent run starts.`,
		`Yellow blink when agent starts`,
		`Blue blink when agent finishes`,
	} {
		if !strings.Contains(ossHTML, want) {
			t.Errorf("OSS live overlay settings card missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(ossHTML), "green") {
		t.Errorf("OSS live overlay settings card should describe blue done blink, not green")
	}
	if strings.Contains(ossHTML, "or plugin run") {
		t.Errorf("OSS live overlay settings card should not mention Cloud plugin runs")
	}
	if strings.Contains(ossHTML, `data-overlay-tab="popups"`) || strings.Contains(ossHTML, `data-overlay-panel="popups"`) {
		t.Errorf("OSS live overlay settings card should merge Popups into Notifications tab")
	}
	for _, forbidden := range []string{
		`id="pref-notify-start"`,
		`id="pref-notify-question"`,
		`id="pref-notify-done"`,
		`id="pref-notify-screenshots"`,
		`<span class="overlay-notif-matrix-col">All</span>`,
		`data-notif-preset="question"`,
		`data-notif-preset="done"`,
		`data-notif-preset="shot"`,
		`data-notif-preset="question_done"`,
	} {
		if strings.Contains(ossHTML, forbidden) {
			t.Errorf("OSS live overlay settings card should omit removed token %q", forbidden)
		}
	}

	cloudHTML := string(RenderLiveOverlaySettingsCard(LiveOverlaySettingsOptions{
		UIPrefsJSON:             `{"showLogo":false}`,
		CSRF:                    "tok_123",
		IncludePluginsNote:      true,
		NotificationSourcesHTML: `<form id="custom-sources"></form>`,
	}))
	if !strings.Contains(cloudHTML, `data-ui-csrf="tok_123"`) || !strings.Contains(cloudHTML, "When an agent or plugin run starts.") {
		t.Errorf("Cloud live overlay settings card missing CSRF or plugin copy")
	}
	if !strings.Contains(cloudHTML, `<form id="custom-sources"></form>`) {
		t.Errorf("Cloud live overlay settings card missing injected NotificationSourcesHTML")
	}
	cloudFallbackHTML := string(RenderLiveOverlaySettingsCard(LiveOverlaySettingsOptions{
		UIPrefsJSON:        `{"showLogo":false}`,
		CSRF:               "tok_123",
		IncludePluginsNote: true,
	}))
	if !strings.Contains(cloudFallbackHTML, `href="#live-notif-form"`) {
		t.Errorf("Cloud live overlay settings card missing fallback link to #live-notif-form when NotificationSourcesHTML is empty")
	}
}

func TestLaunchPageCollapseAndLeftAlignedTitles(t *testing.T) {
	if strings.Contains(LaunchPageTemplate, `state.expandedJobs.has(j.id) || j.status === 'failed'`) {
		t.Fatalf("LaunchPageTemplate should not force failed launches open")
	}
	if !strings.Contains(LaunchPageTemplate, `const exp = state.expandedJobs.has(j.id);`) {
		t.Fatalf("LaunchPageTemplate missing collapsible launch history state check")
	}
	if strings.Contains(LaunchPageTemplate, `state.expandedJobs.add(body.launch.id)`) {
		t.Fatalf("LaunchPageTemplate should keep newly submitted launches collapsed by default")
	}
	for _, needle := range []string{
		`.launch-job-toggle{flex:1;min-width:0;display:flex;align-items:center;justify-content:flex-start;`,
		`.launch-job-prompt-inline{flex:1;min-width:0;text-align:left;`,
		`.launch-cmd-toggle{flex:1;min-width:0;display:flex;align-items:center;justify-content:flex-start;`,
		`button.launch-ws-chip{width:100%;flex:0 0 auto;text-align:left;`,
	} {
		if !strings.Contains(LaunchPageTemplate, needle) {
			t.Errorf("LaunchPageTemplate missing left-alignment CSS %q", needle)
		}
	}
}

func TestWatchtowerSharedUIAssetsCleanAndComplete(t *testing.T) {
	if len(WatchtowerCSS) == 0 || len(WatchtowerJS) == 0 || len(WatchtowerBodyHTML) == 0 {
		t.Fatalf("Watchtower embedded assets must be non-empty")
	}
	// Security guard: watchtower.js must never use innerHTML.
	if strings.Contains(string(WatchtowerJS), "innerHTML") {
		t.Errorf("watchtower.js must render dynamic content safely via DOM APIs / textContent without innerHTML")
	}
	// Open-source hygiene: no Cloud-only tokens leaked into Watchtower assets.
	for _, tc := range []struct {
		name string
		text string
	}{
		{"WatchtowerBodyHTML", WatchtowerBodyHTML},
		{"watchtower.css", string(WatchtowerCSS)},
		{"watchtower.js", string(WatchtowerJS)},
	} {
		low := strings.ToLower(tc.text)
		for _, bad := range []string{"/app/marketplace", "/app/billing", "/app/brain", "/app/admin", "smartlook", "support_chat"} {
			if strings.Contains(low, bad) {
				t.Errorf("%s leaked Cloud-only token %q", tc.name, bad)
			}
		}
	}
	// Key redesigned UI & UX affordances present across HTML, CSS, and JS.
	for _, needle := range []string{
		`data-wt-quickstart`,
		`data-wt-modal`,
		`data-wt-rule-filter="all"`,
		`data-wt-sample-text="git push --force origin main"`,
		`data-wt-net-summary`,
		`data-wt-flag-status-pills`,
		`data-wt-kpi-kind="mcp_server"`,
	} {
		if !strings.Contains(WatchtowerBodyHTML, needle) {
			t.Errorf("WatchtowerBodyHTML missing %q", needle)
		}
	}
	for _, needle := range []string{
		`.wt-hero-shell`,
		`.wt-kpi-groups`,
		`.wt-gov-seg`,
		`.wt-code-shell`,
		`.wt-flag-compare`,
		`.wt-ctx-rail`,
		`.wt-toast`,
		`.wt-modal-backdrop`,
	} {
		if !strings.Contains(string(WatchtowerCSS), needle) {
			t.Errorf("watchtower.css missing %q", needle)
		}
	}
	for _, needle := range []string{
		`openModal(`,
		`parseNetSummary(`,
		`runPolicyDryTest(`,
		`syncQuickstartBanner(`,
		`syncFlagStatusPills(`,
	} {
		if !strings.Contains(string(WatchtowerJS), needle) {
			t.Errorf("watchtower.js missing %q", needle)
		}
	}
}
