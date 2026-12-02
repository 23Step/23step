package viewer

import (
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
}
