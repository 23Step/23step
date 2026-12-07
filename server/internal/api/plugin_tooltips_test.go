package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestPluginButtonsHaveExplanatoryTooltipsSSRAndBrowser(t *testing.T) {
	t.Parallel()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	pOwner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	// Upgrade org to Enterprise so Enterprise-only plugins like Attest are visible.
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "enterprise", "active", "", ""); err != nil {
		t.Fatalf("SetPlan enterprise: %v", err)
	}

	// Enable all 11 Session Marketplace plugins in on-demand mode so every plugin button renders.
	allPlugins := []string{
		tenant.PluginLastLook,
		tenant.PluginLore,
		tenant.PluginStride,
		tenant.PluginDebtRadar,
		tenant.PluginPolygraph,
		tenant.PluginAegis,
		tenant.PluginAttest,
		tenant.PluginSchemaWatch,
		tenant.PluginGuideCraft,
		tenant.PluginShipLog,
		tenant.PluginTechRadar,
		tenant.PluginTestForge,
		tenant.PluginSkilled,
	}
	for _, pid := range allPlugins {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               pOwner.OrgID,
			PluginID:            pid,
			Status:              "active",
			Enabled:             true,
			TriggerMode:         tenant.TriggerModeOnDemand,
			IncludedMonthlyDocs: 100,
			SubscribedByEmail:   testOwner,
		}); err != nil {
			t.Fatalf("subscribe %s: %v", pid, err)
		}
	}

	cRes := mpBearerReq(t, http.MethodPost, ts.URL+"/runs",
		`{"run_name":"Add plugin tooltips","session_id":"sess_plugin_tips","prompt":"Add tooltips for all plugin buttons to explain what they are for","git_repo":"23Step.com","git_branch":"main","screen_w":1280,"screen_h":800,"scale":1}`)
	var created contract.CreateRunResponse
	_ = json.NewDecoder(cRes.Body).Decode(&created)
	cRes.Body.Close()

	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/commands",
		`{"seq":1,"command":"go test ./internal/api","exit_code":0,"started_at":"2026-11-25T13:00:00Z","duration_ms":420}`).Body.Close()
	mpBearerReq(t, http.MethodPost, ts.URL+"/runs/"+created.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	fetchHTML := func(path string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.AddCookie(stepCookie(testOwner))
		res, rerr := http.DefaultClient.Do(req)
		if rerr != nil {
			t.Fatalf("GET %s: %v", path, rerr)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", path, res.StatusCode)
		}
		raw, _ := io.ReadAll(res.Body)
		return string(raw)
	}

	for _, pagePath := range []string{"/app/sessions", "/app/sessions/sess_plugin_tips"} {
		body := fetchHTML(pagePath)
		for _, want := range []string{
			`data-plugin-tip="LastLook — Find out one last look before merge`,
			`data-plugin-tip="Lore — Document the feature, fixes, design diagram, decisions, onboarding, and open gaps`,
			`data-plugin-tip="Stride — Score session execution efficiency`,
			`data-plugin-tip="DebtRadar — Scan this session for silent workarounds`,
			`data-plugin-tip="Polygraph — Independently audit this session for silent sabotage`,
			`data-plugin-tip="Aegis — Scan this session for security vulnerabilities`,
			`data-plugin-tip="Attest — Generate a SOC 2 Type II, GDPR`,
			`data-plugin-tip="SchemaWatch — Check this session for breaking API routes`,
			`data-plugin-tip="GuideCraft — Convert verified browser and app flows`,
			`data-plugin-tip="ShipLog — Draft customer changelogs`,
			`data-plugin-tip="TechRadar — Sweep languages, frameworks, tools, and migrations`,
			`data-plugin-tip="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs`,
			`data-plugin-tip="Skilled — Distill this session into a reusable SKILL.md skill`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s missing tooltip %q", pagePath, want)
			}
		}
	}

	for _, runsPath := range []string{"/app/runs", "/app/runs?layout=list"} {
		body := fetchHTML(runsPath)
		for _, want := range []string{
			`data-plugin-tip="LastLook — Find out one last look before merge`,
			`data-plugin-tip="Stride — Score execution efficiency`,
			`data-plugin-tip="SchemaWatch — Check for breaking API routes`,
			`data-plugin-tip="TestForge — Synthesize runnable Playwright &amp; Cypress E2E specs`,
			`data-plugin-tip="DebtRadar — Scan for silent workarounds`,
			`data-plugin-tip="Polygraph — Independently audit for silent sabotage`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s missing run plugin tooltip %q", runsPath, want)
			}
		}
	}

	// Verify Plugins workspace subbar tabs and Marketplace cards carry explanatory tooltips.
	pluginsHTML := fetchHTML("/app/marketplace/lastlook")
	for _, want := range []string{
		`class="mp-tab`,
		`data-plugin-tip="LastLook — One last look before merge`,
		`data-plugin-tip="Aegis — Application security scan`,
		`data-plugin-tip="ShipLog — Turn merged sessions`,
		`data-plugin-tip="Marketplace — Enable or disable plugins and view AI credits"`,
	} {
		if !strings.Contains(pluginsHTML, want) {
			t.Fatalf("/app/marketplace/lastlook missing tooltip %q", want)
		}
	}
	catalogHTML := fetchHTML("/app/marketplace/catalog")
	for _, want := range []string{
		`data-plugin-tip="Plugins — Open your enabled plugin workspaces"`,
		`data-plugin-tip="LastLook — Open in Plugins"`,
		`data-plugin-tip="LastLook Details — View full overview, use cases, and AI credit cost"`,
	} {
		if !strings.Contains(catalogHTML, want) {
			t.Fatalf("/app/marketplace/catalog missing tooltip %q", want)
		}
	}

	// Verify Step Viewer (/s/{shareID}) dedicated plugin bar carries explanatory tooltip.
	runsList, err := srv.accounts.ListSteps(ctx, pOwner, tenant.StepFilter{Mine: true, Limit: 10})
	if err != nil || len(runsList) == 0 {
		t.Fatalf("expected seeded run, got %v (%v)", len(runsList), err)
	}
	srv.backfillShares(ctx, pOwner, runsList)
	if runsList[0].ShareID == "" {
		t.Fatalf("expected share_id on seeded run")
	}
	viewerHTML := fetchHTML("/s/" + runsList[0].ShareID)
	if !strings.Contains(viewerHTML, `id="step-plugin-bar"`) || !strings.Contains(viewerHTML, `id="step-plugins-btn"`) || !strings.Contains(viewerHTML, `data-plugin-tip="Plugins — Select completed plugin reports`) {
		t.Fatalf("step viewer missing step-plugin-bar explanatory tooltip")
	}

	t.Run("browser", func(t *testing.T) {
		requireChrome(t)

		// Headless Chrome visual & interactive tooltip check (exposes loopback CDP per AGENTS.md).
		port, _, logBuf := launchChrome(t)
		ws := waitPage(t, port, logBuf)
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
		})
		setChromeWindow(t, port, ws, 1360, 900)

		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/sessions"})
		time.Sleep(1000 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!window.__step23PluginTipReady && !!document.querySelector('.debtradar-trigger-btn[data-plugin-tip]')`)

		// Hover DebtRadar button on /app/sessions -> floating tooltip opens, suppresses native title, and renders bold heading + purpose.
		hoverRes := evalJS(t, ws, `(function(){
			var btn = document.querySelector('.debtradar-trigger-btn[data-plugin-tip]');
			btn.dispatchEvent(new MouseEvent('mouseover', {bubbles: true}));
			var tip = document.getElementById('plugin-btn-tooltip');
			return JSON.stringify({
				visible: !!(tip && !tip.hidden),
				hasTitleAttrWhileHovered: btn.hasAttribute('title'),
				savedTitle: btn.getAttribute('data-saved-title') || '',
				head: tip && tip.querySelector('.plugin-tip-head') ? tip.querySelector('.plugin-tip-head').textContent : '',
				body: tip && tip.querySelector('.plugin-tip-body') ? tip.querySelector('.plugin-tip-body').textContent : ''
			});
		})()`)
		if !strings.Contains(hoverRes, `"visible":true`) ||
			!strings.Contains(hoverRes, `"hasTitleAttrWhileHovered":false`) ||
			!strings.Contains(hoverRes, `"head":"DebtRadar"`) ||
			!strings.Contains(hoverRes, `silent workarounds`) {
			t.Fatalf("unexpected /app/sessions hover tooltip state: %s", hoverRes)
		}
		time.Sleep(1000 * time.Millisecond)
		saveShot(t, ws, "sessions-plugin-button-tooltip.png")

		// Mouseout restores native title and hides floating tooltip.
		unhoverRes := evalJS(t, ws, `(function(){
			var btn = document.querySelector('.debtradar-trigger-btn[data-plugin-tip]');
			btn.dispatchEvent(new MouseEvent('mouseout', {bubbles: true, relatedTarget: document.body}));
			var tip = document.getElementById('plugin-btn-tooltip');
			return JSON.stringify({
				hidden: !!(tip && tip.hidden),
				restoredTitle: btn.getAttribute('title') || ''
			});
		})()`)
		if !strings.Contains(unhoverRes, `"hidden":true`) || !strings.Contains(unhoverRes, `DebtRadar —`) {
			t.Fatalf("expected title restored and tooltip hidden on mouseout, got %s", unhoverRes)
		}

		// Expand Live Agents dock and hover the Plugins tab -> shows tooltip explaining the Plugins tab.
		evalJS(t, ws, `document.querySelector('[data-dock-toggle]').click()`)
		waitJS(t, ws, `!document.querySelector('[data-dock-panel]').hidden`)
		dockRes := evalJS(t, ws, `(function(){
			var tab = document.querySelector('[data-dock-tab="plugins"]');
			tab.dispatchEvent(new MouseEvent('mouseover', {bubbles: true}));
			var tip = document.getElementById('plugin-btn-tooltip');
			return JSON.stringify({
				visible: !!(tip && !tip.hidden),
				text: tip ? tip.textContent : ''
			});
		})()`)
		if !strings.Contains(dockRes, `"visible":true`) || !strings.Contains(dockRes, `Session Marketplace plugin runs`) {
			t.Fatalf("expected Live Agents Plugins tab tooltip, got %s", dockRes)
		}
		time.Sleep(1000 * time.Millisecond)
		saveShot(t, ws, "dock-plugins-tab-tooltip.png")
	})
}
