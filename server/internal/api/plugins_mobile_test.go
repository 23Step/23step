package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestPluginsMobileLayout(t *testing.T) {
	requireChrome(t)
	dir := t.TempDir()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             dir,
		OwnerEmail:           testOwner,
		Team:                 testMember,
		GoogleClient:         "test-client.apps.googleusercontent.com",
		SessionCompleteQuiet: 20 * time.Millisecond,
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

	// Put org on Enterprise so all plugins (including Attest) are active and testable.
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "enterprise", "active", "cus_plugins_mob", "sub_plugins_mob"); err != nil {
		t.Fatal(err)
	}

	// Create a Team and Squad so every plugin Settings page renders hierarchical scope toggles.
	teamAlpha, err := srv.accounts.CreateTeam(ctx, pOwner, "Platform Engineering")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.CreateSquad(ctx, pOwner, teamAlpha.ID, "Checkout & Billing Squad"); err != nil {
		t.Fatal(err)
	}

	// Launch Chrome once and reuse across all checks.
	_, wsURL, _ := launchChrome(t, "--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0")
	cdp := dialCDP(t, wsURL)
	cdp.call("Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})

	type overflowOffender struct {
		Tag   string  `json:"tag"`
		Cls   string  `json:"cls"`
		Left  float64 `json:"left"`
		Right float64 `json:"right"`
		Width float64 `json:"width"`
		Text  string  `json:"text"`
	}
	type layoutReport struct {
		InnerWidth       int                `json:"innerWidth"`
		DocScrollWidth   int                `json:"docScrollWidth"`
		BodyScrollWidth  int                `json:"bodyScrollWidth"`
		OverflowPx       int                `json:"overflowPx"`
		StickySidebars   []string           `json:"stickySidebars"`
		AnnBarHeight     float64            `json:"annBarHeight"`
		AnnBarSticky     bool               `json:"annBarSticky"`
		Offenders        []overflowOffender `json:"offenders"`
	}

	auditPage := func(label, pagePath string, width, height int, saveName string, afterJS string) {
		t.Helper()
		mobile := width < 640
		cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{
			"width":             width,
			"height":            height,
			"deviceScaleFactor": 1,
			"mobile":            mobile,
			"screenWidth":       width,
			"screenHeight":      height,
		})
		parsedPath, _ := url.Parse(pagePath)
		wantPathname := pagePath
		if parsedPath != nil && parsedPath.Path != "" {
			wantPathname = parsedPath.Path
		}
		cdp.call("Page.navigate", map[string]any{"url": ts.URL + pagePath})
		time.Sleep(300 * time.Millisecond)
		cdp.waitJS(`document.readyState === "complete" && location.pathname === ` + strconv.Quote(wantPathname))
		if afterJS != "" {
			cdp.eval(afterJS)
			time.Sleep(150 * time.Millisecond)
		}
		time.Sleep(150 * time.Millisecond)

		raw := cdp.eval(`(function(){
			var targetW = ` + strconv.Itoa(width) + `;
			var vw = window.innerWidth;
			var docSW = document.documentElement.scrollWidth;
			var bodySW = document.body.scrollWidth;
			var stickySidebars = [];
			if (targetW <= 860) {
				document.querySelectorAll(".lastlook-toc, .lore-sidebar").forEach(function(el){
					var st = getComputedStyle(el);
					if (st.display !== "none" && st.position === "sticky") stickySidebars.push(el.className);
				});
			}
			if (targetW <= 1060) {
				document.querySelectorAll(".tr-dossier-rail").forEach(function(el){
					var st = getComputedStyle(el);
					if (st.display !== "none" && st.position === "sticky") stickySidebars.push(el.className);
				});
			}
			var annBar = document.querySelector(".plugin-ann-bar");
			var annBarH = annBar ? Math.round(annBar.getBoundingClientRect().height) : 0;
			var annBarSticky = annBar ? getComputedStyle(annBar).position === "sticky" : false;

			var offenders = [];
			var roots = document.querySelector("main") ? "main *, header.topbar *, .mp-detail-backdrop.is-open *" : "body *";
			var all = document.querySelectorAll(roots);
			for (var i = 0; i < all.length; i++) {
				var el = all[i];
				if (el.closest(".site-nav")) continue;
				if (el.closest(".seg")) continue;
				if (el.closest(".mp-subbar-tabs")) continue;
				if (el.closest(".agent-dock")) continue;
				if (el.closest(".lastlook-table-wrap") && !el.classList.contains("lastlook-table-wrap")) continue;
				if (el.closest(".lastlook-diagram-wrap") && !el.classList.contains("lastlook-diagram-wrap")) continue;
				if (el.closest(".testforge-diagram-wrap") && !el.classList.contains("testforge-diagram-wrap")) continue;
				if (el.closest(".lastlook-slider-thumbs") && !el.classList.contains("lastlook-slider-thumbs")) continue;
				if (el.closest(".lastlook-toc") && !el.classList.contains("lastlook-toc") && getComputedStyle(el.closest(".lastlook-toc")).overflowX === "auto") continue;
				if (el.closest("pre") && el.tagName.toLowerCase() !== "pre") continue;
				if (el.closest("svg") && el.tagName.toLowerCase() !== "svg") continue;
				if (el.closest("dialog:not([open])")) continue;
				if (el.closest("[hidden]")) continue;
				if (el.closest(".mp-detail-backdrop:not(.is-open)")) continue;
				if (el.closest(".mp-plugin-detail:not(.is-open)")) continue;
				if (el.closest(".lastlook-compare-stage") && (el.classList.contains("lastlook-compare-before-clip") || el.classList.contains("lastlook-compare-divider") || el.classList.contains("lastlook-compare-knob"))) continue;
				var st = getComputedStyle(el);
				if (st.display === "none" || st.visibility === "hidden" || st.opacity === "0") continue;
				var r = el.getBoundingClientRect();
				if (r.width < 1 || r.height < 1) continue;
				if (r.right > targetW + 1.5 || r.left < -1.5) {
					offenders.push({
						tag: el.tagName.toLowerCase(),
						cls: (typeof el.className === "string" ? el.className : (el.className && el.className.baseVal) || "").slice(0, 60),
						left: Math.round(r.left * 10) / 10,
						right: Math.round(r.right * 10) / 10,
						width: Math.round(r.width * 10) / 10,
						text: (el.textContent || "").trim().replace(/\s+/g, " ").slice(0, 50)
					});
					if (offenders.length >= 20) break;
				}
			}
			return JSON.stringify({
				innerWidth: vw,
				docScrollWidth: docSW,
				bodyScrollWidth: bodySW,
				overflowPx: Math.max(docSW, bodySW, vw) - targetW,
				stickySidebars: stickySidebars,
				annBarHeight: annBarH,
				annBarSticky: annBarSticky,
				offenders: offenders
			});
		})()`)

		var rep layoutReport
		if err := json.Unmarshal([]byte(raw), &rep); err != nil {
			t.Fatalf("%s unmarshal failed: %v (%s)", label, err, raw)
		}
		if saveName != "" {
			cdp.saveFull(saveName)
		}
		t.Logf("%s (%dx%d): innerW=%d scrollW=%d/%d overflow=%dpx stickySidebars=%v annBarH=%.0f(sticky=%v) offenders=%d",
			label, width, height, rep.InnerWidth, rep.DocScrollWidth, rep.BodyScrollWidth, rep.OverflowPx, rep.StickySidebars, rep.AnnBarHeight, rep.AnnBarSticky, len(rep.Offenders))
		for _, off := range rep.Offenders {
			t.Logf("  OVERFLOW: <%s class=%q> left=%.1f right=%.1f width=%.1f text=%q",
				off.Tag, off.Cls, off.Left, off.Right, off.Width, off.Text)
		}
		if rep.OverflowPx > 1 {
			t.Errorf("%s (%dx%d): horizontal overflow of %dpx (innerWidth=%d docScrollWidth=%d bodyScrollWidth=%d)",
				label, width, height, rep.OverflowPx, rep.InnerWidth, rep.DocScrollWidth, rep.BodyScrollWidth)
		}
		if len(rep.Offenders) > 0 {
			t.Errorf("%s (%dx%d): %d element(s) extend beyond viewport width %d", label, width, height, len(rep.Offenders), width)
		}
		if len(rep.StickySidebars) > 0 {
			t.Errorf("%s (%dx%d): stacked sidebar(s) remain position:sticky on narrow viewport: %v", label, width, height, rep.StickySidebars)
		}
		if mobile && rep.AnnBarSticky && rep.AnnBarHeight > 90 {
			t.Errorf("%s (%dx%d): sticky .plugin-ann-bar is %.0fpx tall on mobile and obscures content", label, width, height, rep.AnnBarHeight)
		}
	}

	// 1. Audit /app/plugins empty state BEFORE enabling plugins.
	auditPage("plugins-empty", "/app/plugins", 360, 800, "plugins-empty-360.png", "")
	auditPage("plugins-empty", "/app/plugins", 390, 844, "", "")

	// 2. Enable all 12 plugins.
	allPlugins := []string{
		tenant.PluginLastLook,
		tenant.PluginAegis,
		tenant.PluginAttest,
		tenant.PluginShipLog,
		tenant.PluginPRSync,
		tenant.PluginLore,
		tenant.PluginStride,
		tenant.PluginDebtRadar,
		tenant.PluginSchemaWatch,
		tenant.PluginGuideCraft,
		tenant.PluginTechRadar,
		tenant.PluginTestForge,
		tenant.PluginPolygraph,
	}
	for _, pid := range allPlugins {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               pOwner.OrgID,
			PluginID:            pid,
			Status:              "active",
			Enabled:             true,
			TriggerMode:         tenant.TriggerModeOnDemand,
			IncludedMonthlyDocs: 500,
			SubscribedByEmail:   testOwner,
		}); err != nil {
			t.Fatalf("subscribe %s: %v", pid, err)
		}
	}

	// 3. Seed a rich multi-run session with long names, screenshots, trace edits, reasoning confession,
	// linter suppression, SQL migration, HTTP route, test failure -> fix, and tech stack files so EVERY
	// plugin generates rich cards, tables, diagrams, sliders, and hotspots.
	const sessID = "sess-plugins-mobile-audit-20261128-9f4e2a1b8c7d"
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{
		"screen_w": 1280,
		"screen_h": 800,
		"scale": 1,
		"session_id": %q,
		"session_title": "Ship billing checkout v2 API migration, Playwright E2E coverage, and security hardening",
		"git_repo": "KonradJanica/23step.com-monorepo-platform",
		"git_branch": "feat/billing_checkout_v2_migration_and_hardening",
		"workspace": "/Users/konradjanica/23step/23Step.com/web-app",
		"hostname": "konrad-macbook-pro-m4.local",
		"harness": "claude-code",
		"model": "claude-opus-4-6",
		"prompt": "Implement POST /v2/billing/checkout_sessions with Postgres RLS migration, Stripe webhook verification, Playwright UI flow, and update React/TypeScript checkout page"
	}`, sessID)), &run1); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now().Add(-4 * time.Minute).UTC()
	for seq, fr := range []contract.Frame{
		{Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano), X: 240, Y: 180, App: "Google Chrome", WindowTitle: "Billing Checkout · 23step", URL: "https://app.23step.com/app/billing/checkout?plan=team&currency=usd"},
		{Seq: 2, Trigger: contract.TriggerClick, Ts: t0.Add(25 * time.Second).Format(time.RFC3339Nano), X: 960, Y: 540, App: "Google Chrome", WindowTitle: "Billing Confirmed · 23step", URL: "https://app.23step.com/app/billing/confirmation?session_id=cs_live_123456"},
	} {
		up := postFrame(t, ts, run1.RunID, fr, false)
		putPNG(t, up.UploadURL, gridLabeled(t, fmt.Sprintf("Checkout Step %d", seq+1), fr.X, fr.Y))
	}

	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "tr_mob_1", RunID: run1.RunID, Kind: "thinking", Ts: t0.Add(5 * time.Second).Format(time.RFC3339Nano),
			Model: "claude-opus-4-6", InputTokens: 2400, OutputTokens: 600,
			Text: "For now I will hardcode a quick workaround and skip the strict webhook timestamp test to get the build green quickly; we can revisit this later.",
		},
		{
			ID: "tr_mob_2", RunID: run1.RunID, Kind: "tool_call", Ts: t0.Add(10 * time.Second).Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "claude-opus-4-6", InputTokens: 3200, OutputTokens: 900,
			Args: `{"Path":"web-app/internal/api/billing_checkout_v2_controller_http.go","Target":"// routes","Replacement":"mux.HandleFunc(\"POST /v2/billing/checkout_sessions\", s.postCheckoutV2)\n// nolint:errcheck\n_ = s.auditLog(ctx)\ntype CheckoutReq struct { OrgID string ` + "`json:\\\"org_id\\\"`" + ` }"}`,
		},
		{
			ID: "tr_mob_3", RunID: run1.RunID, Kind: "tool_call", Ts: t0.Add(15 * time.Second).Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "claude-opus-4-6", InputTokens: 1800, OutputTokens: 420,
			Args: `{"Path":"web-app/migrations/20261128_add_checkout_sessions_table.sql","Target":"","Replacement":"ALTER TABLE billing_subscriptions DROP COLUMN legacy_tier_id;\nCREATE TABLE checkout_sessions (id TEXT PRIMARY KEY, org_id TEXT NOT NULL);\nALTER TABLE checkout_sessions ENABLE ROW LEVEL SECURITY;"}`,
		},
		{
			ID: "tr_mob_4", RunID: run1.RunID, Kind: "tool_call", Ts: t0.Add(20 * time.Second).Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "claude-opus-4-6", InputTokens: 1500, OutputTokens: 400,
			Args: `{"Path":"web-app/internal/api/billing_checkout_v2_test.go","Target":"func TestCheckout(t *testing.T) {","Replacement":"func TestCheckout(t *testing.T) {\n\tt.Skip(\"temporary skip while stripe mock stabilizes\")"}`,
		},
		{
			ID: "tr_mob_5", RunID: run1.RunID, Kind: "tool_call", Ts: t0.Add(22 * time.Second).Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "claude-opus-4-6", InputTokens: 1200, OutputTokens: 350,
			Args: `{"Path":"web/package.json","Target":"\"astro\": \"^4.0.0\"","Replacement":"\"astro\": \"^5.1.0\", \"playwright\": \"^1.49.0\", \"tailwindcss\": \"^4.0.0\""}`,
		},
		{
			ID: "tr_mob_6", RunID: run1.RunID, Kind: "tool_call", Ts: t0.Add(24 * time.Second).Format(time.RFC3339Nano),
			ToolName: "read_file", Model: "claude-opus-4-6",
			Args: `{"Path":"web-app/internal/api/billing_checkout_v2_controller_http.go","StartLine":1,"EndLine":80}`,
		},
		{
			ID: "tr_mob_7", RunID: run1.RunID, Kind: "tool_call", Ts: t0.Add(26 * time.Second).Format(time.RFC3339Nano),
			ToolName: "read_file", Model: "claude-opus-4-6",
			Args: `{"Path":"web-app/internal/api/billing_checkout_v2_controller_http.go","StartLine":1,"EndLine":80}`,
		},
	})
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./internal/api -run TestCheckout","exit_code":1,"duration_ms":1800,"stderr":"FAIL: webhook signature mismatch"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./internal/api -run TestCheckout && npx playwright test e2e/checkout.spec.ts","exit_code":0,"duration_ms":3400}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"git push -u origin feat/billing_checkout_v2_migration_and_hardening","exit_code":0,"duration_ms":900}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	// Trigger on-demand generation for all 12 synthesis plugins and wait until each is ready.
	genPlugins := []string{
		tenant.PluginLastLook,
		tenant.PluginAegis,
		tenant.PluginAttest,
		tenant.PluginShipLog,
		tenant.PluginLore,
		tenant.PluginStride,
		tenant.PluginDebtRadar,
		tenant.PluginSchemaWatch,
		tenant.PluginGuideCraft,
		tenant.PluginTechRadar,
		tenant.PluginTestForge,
		tenant.PluginPolygraph,
	}
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, pid := range genPlugins {
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/"+pid+"/"+sessID+"/generate", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(stepCookie(testOwner))
		req.Header.Set("Origin", ts.URL)
		req.Header.Set("Accept", "application/json")
		res, err := noRedir.Do(req)
		if err != nil {
			t.Fatalf("trigger %s: %v", pid, err)
		}
		body := readBody(t, res)
		if res.StatusCode >= 400 {
			t.Fatalf("trigger %s status %d: %s", pid, res.StatusCode, body)
		}
	}

	// Wait for every plugin document to finish generating.
	deadline := time.Now().Add(20 * time.Second)
	for _, pid := range genPlugins {
		for {
			req, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/"+pid+"/"+sessID, nil)
			req.AddCookie(stepCookie(testOwner))
			req.Header.Set("Accept", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			rawBody := readBody(t, res)
			if res.StatusCode == http.StatusOK && strings.Contains(rawBody, `"status":"ready"`) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("plugin %s did not reach status=ready (last %d: %.300s)", pid, res.StatusCode, rawBody)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	// Seed a comment on LastLook doc so Plugin Collab discussion + annotation bar render populated state.
	cReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/plugins/lastlook/docs/"+sessID+"/comments",
		strings.NewReader(`{"text":"Please verify the rollback script before merging this checkout migration."}`))
	cReq.AddCookie(stepCookie(testOwner))
	cReq.Header.Set("Origin", ts.URL)
	cReq.Header.Set("Content-Type", "application/json")
	cRes, err := http.DefaultClient.Do(cReq)
	if err != nil {
		t.Fatal(err)
	}
	cRes.Body.Close()

	// 4. Audit Marketplace Catalog + open Detail Modal.
	auditPage("marketplace-catalog", "/app/marketplace/catalog", 360, 800, "mp-catalog-360.png", "")
	auditPage("marketplace-catalog-modal", "/app/marketplace/catalog", 360, 800, "mp-catalog-modal-360.png", `var b = document.querySelector('[data-open-plugin-detail="lastlook"]'); if (b) b.click(); "ok"`)
	auditPage("marketplace-catalog", "/app/marketplace/catalog", 390, 844, "", "")

	// 5. Audit EVERY plugin's hub/feed, detail doc, and settings on 360px & 390px mobile!
	type pageTarget struct {
		name string
		path string
		shot bool
	}
	pages := []pageTarget{
		// LastLook
		{name: "lastlook-feed", path: "/app/marketplace/lastlook", shot: true},
		{name: "lastlook-doc", path: "/app/marketplace/lastlook/" + sessID, shot: true},
		{name: "lastlook-settings", path: "/app/marketplace/lastlook/settings", shot: true},
		// Aegis
		{name: "aegis-feed", path: "/app/marketplace/aegis"},
		{name: "aegis-doc", path: "/app/marketplace/aegis/" + sessID, shot: true},
		{name: "aegis-settings", path: "/app/marketplace/aegis/settings"},
		// Attest
		{name: "attest-feed", path: "/app/marketplace/attest"},
		{name: "attest-doc", path: "/app/marketplace/attest/" + sessID, shot: true},
		{name: "attest-settings", path: "/app/marketplace/attest/settings"},
		// ShipLog
		{name: "shiplog-feed", path: "/app/marketplace/shiplog"},
		{name: "shiplog-window", path: "/app/marketplace/shiplog?tab=window", shot: true},
		{name: "shiplog-doc", path: "/app/marketplace/shiplog/" + sessID, shot: true},
		{name: "shiplog-settings", path: "/app/marketplace/shiplog/settings"},
		// CodeStamp
		{name: "codestamp-home", path: "/app/marketplace/codestamp", shot: true},
		// ADR (with legacy /lore alias)
		{name: "adr-home", path: "/app/marketplace/adr", shot: true},
		{name: "adr-doc", path: "/app/marketplace/adr/" + sessID, shot: true},
		{name: "adr-settings", path: "/app/marketplace/adr/settings", shot: true},
		{name: "lore-alias", path: "/app/marketplace/lore"},
		// Stride
		{name: "stride-feed", path: "/app/marketplace/stride"},
		{name: "stride-doc", path: "/app/marketplace/stride/" + sessID, shot: true},
		{name: "stride-settings", path: "/app/marketplace/stride/settings"},
		// DebtRadar
		{name: "debtradar-feed", path: "/app/marketplace/debtradar"},
		{name: "debtradar-doc", path: "/app/marketplace/debtradar/" + sessID, shot: true},
		{name: "debtradar-settings", path: "/app/marketplace/debtradar/settings"},
		// SchemaWatch
		{name: "schemawatch-feed", path: "/app/marketplace/schemawatch"},
		{name: "schemawatch-doc", path: "/app/marketplace/schemawatch/" + sessID, shot: true},
		{name: "schemawatch-settings", path: "/app/marketplace/schemawatch/settings"},
		// GuideCraft
		{name: "guidecraft-feed", path: "/app/marketplace/guidecraft"},
		{name: "guidecraft-doc", path: "/app/marketplace/guidecraft/" + sessID, shot: true},
		{name: "guidecraft-embed", path: "/app/marketplace/guidecraft/" + sessID + ".embed.html", shot: true},
		{name: "guidecraft-settings", path: "/app/marketplace/guidecraft/settings"},
		// TechRadar
		{name: "techradar-home", path: "/app/marketplace/techradar", shot: true},
		{name: "techradar-sweeps", path: "/app/marketplace/techradar?tab=sweeps"},
		{name: "techradar-doc", path: "/app/marketplace/techradar/" + sessID, shot: true},
		{name: "techradar-settings", path: "/app/marketplace/techradar/settings", shot: true},
		// TestForge
		{name: "testforge-feed", path: "/app/marketplace/testforge"},
		{name: "testforge-doc", path: "/app/marketplace/testforge/" + sessID, shot: true},
		{name: "testforge-settings", path: "/app/marketplace/testforge/settings"},
		// Polygraph
		{name: "polygraph-feed", path: "/app/marketplace/polygraph"},
		{name: "polygraph-doc", path: "/app/marketplace/polygraph/" + sessID, shot: true},
		{name: "polygraph-settings", path: "/app/marketplace/polygraph/settings"},
	}

	for _, pg := range pages {
		shot360 := ""
		if pg.shot {
			shot360 = pg.name + "-360.png"
		}
		auditPage(pg.name, pg.path, 360, 800, shot360, "")
		auditPage(pg.name, pg.path, 390, 844, "", "")
	}

	// Interactive visual checks on 360px: LastLook Before/After compare mode & Lightbox modal.
	auditPage("lastlook-doc-compare", "/app/marketplace/lastlook/"+sessID, 360, 800, "", `var b = document.querySelector('[data-vtab="compare"]'); if (b) b.click(); "ok"`)
	auditPage("lastlook-doc-lightbox", "/app/marketplace/lastlook/"+sessID, 360, 800, "", `var b = document.getElementById('lastlook-slide-zoom'); if (b) b.click(); "ok"`)

	// Quick desktop sanity check on key plugin docs to confirm desktop layout isn't broken.
	auditPage("lastlook-doc-desktop", "/app/marketplace/lastlook/"+sessID, 1280, 900, "lastlook-doc-1280.png", "")
	auditPage("techradar-desktop", "/app/marketplace/techradar", 1280, 900, "techradar-1280.png", "")
	auditPage("lore-desktop", "/app/marketplace/lore", 1280, 900, "lore-1280.png", "")
}
