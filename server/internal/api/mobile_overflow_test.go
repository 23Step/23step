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

func TestAppPagesMobileNoHorizontalOverflow(t *testing.T) {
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
	if err := srv.accounts.SetPlan(ctx, pOwner.OrgID, "enterprise", "active", "cus_mob_ov", "sub_mob_ov"); err != nil {
		t.Fatal(err)
	}
	teamAlpha, err := srv.accounts.CreateTeam(ctx, pOwner, "Platform Engineering")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.CreateSquad(ctx, pOwner, teamAlpha.ID, "Checkout & Billing Squad"); err != nil {
		t.Fatal(err)
	}

	const sessID = "sess-mobile-overflow-audit-20261130-a1b2c3d4e5f6"
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs", fmt.Sprintf(`{
		"screen_w": 1440,
		"screen_h": 900,
		"scale": 1,
		"session_id": %q,
		"session_title": "Audit mobile horizontal scroll across every web-app route and fix long_unbroken_identifier_overflow_issues",
		"git_repo": "KonradJanica/23step.com-monorepo-web-platform",
		"git_branch": "feat/fix_mobile_horizontal_scroll_and_viewport_lock_2026",
		"workspace": "/Users/konradjanica/23step/23Step.com/web-app",
		"hostname": "konrad-macbook-pro-16-m4-max.local",
		"harness": "claude-code",
		"model": "claude-opus-4-6-20260901",
		"prompt": "Fix mobile horizontal panning on https://app.23step.com/app/account?create=1&scope=ingest,read&label=very-long-api-key-label-for-mobile-audit across all views"
	}`, sessID)), &run1); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().Add(-3 * time.Minute).UTC()
	for seq, fr := range []contract.Frame{
		{Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Format(time.RFC3339Nano), X: 220, Y: 180, App: "Google Chrome", WindowTitle: "Mobile Audit · 23step", URL: "https://app.23step.com/app/runs?q=very_long_query_string_without_breaks_for_mobile_layout_testing"},
		{Seq: 2, Trigger: contract.TriggerKey, Ts: t0.Add(15 * time.Second).Format(time.RFC3339Nano), X: 640, Y: 420, App: "Google Chrome", WindowTitle: "Mobile Audit Step 2 · 23step", URL: "https://app.23step.com/app/settings"},
	} {
		up := postFrame(t, ts, run1.RunID, fr, false)
		putPNG(t, up.UploadURL, gridLabeled(t, fmt.Sprintf("Step %d", seq+1), fr.X, fr.Y))
	}
	_ = srv.accounts.InsertTraceEvents(ctx, pOwner, []tenant.TraceEvent{
		{
			ID: "tr_ov_1", RunID: run1.RunID, Kind: "thinking", Ts: t0.Add(3 * time.Second).Format(time.RFC3339Nano),
			Model: "claude-opus-4-6", InputTokens: 2100, OutputTokens: 540,
			Text: "Inspecting CSS overflow across mobile viewports including long tokens like https://api.23step.com/v1/traces/extremely_long_path_segment_without_spaces_to_verify_wrapping",
		},
		{
			ID: "tr_ov_2", RunID: run1.RunID, Kind: "tool_call", Ts: t0.Add(8 * time.Second).Format(time.RFC3339Nano),
			ToolName: "edit_file", Model: "claude-opus-4-6", InputTokens: 1800, OutputTokens: 420,
			Args: `{"Path":"web-app/internal/api/assets/app.css","Target":"body {","Replacement":"html, body { overflow-x: clip; }"}`,
		},
	})
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./internal/api -v -run TestAppPagesMobileNoHorizontalOverflow","exit_code":0,"duration_ms":1320,"stdout":"PASS\nok github.com/23Step/23step/server/internal/api 1.32s"}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	var share contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+run1.RunID+"/share", "{}"), &share); err != nil {
		t.Fatal(err)
	}

	// Seed a comment on the shared step and an API key so /s/{id} and /app/account render populated state.
	cReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/s/"+share.ShareID+"/comments",
		strings.NewReader(`{"text":"Checking wrapping of very_long_unbroken_comment_url_https://app.23step.com/app/sessions/sess-mobile-overflow-audit-20261130-a1b2c3d4e5f6 on narrow screens"}`))
	cReq.AddCookie(stepCookie(testOwner))
	cReq.Header.Set("Origin", ts.URL)
	cReq.Header.Set("Content-Type", "application/json")
	if cRes, err := http.DefaultClient.Do(cReq); err == nil {
		cRes.Body.Close()
	}

	kReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/keys",
		strings.NewReader("label=mobile-audit-key-with-a-very-long-descriptive-name-for-narrow-viewports&scope=ingest&scope=read"))
	kReq.AddCookie(stepCookie(testOwner))
	kReq.Header.Set("Origin", ts.URL)
	kReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if kRes, err := noRedir.Do(kReq); err == nil {
		kRes.Body.Close()
	}

	// Enable Skilled and generate a doc too.
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               pOwner.OrgID,
		PluginID:            tenant.PluginSkilled,
		Status:              "active",
		Enabled:             true,
		TriggerMode:         tenant.TriggerModeOnDemand,
		IncludedMonthlyDocs: 100,
		SubscribedByEmail:   testOwner,
	}); err != nil {
		t.Fatalf("subscribe skilled: %v", err)
	}
	sReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/app/marketplace/skilled/"+sessID+"/generate", nil)
	sReq.AddCookie(stepCookie(testOwner))
	sReq.Header.Set("Origin", ts.URL)
	sReq.Header.Set("Accept", "application/json")
	if sRes, err := noRedir.Do(sReq); err == nil {
		sRes.Body.Close()
	}

	_, wsURL, _ := launchChrome(t, "--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0")
	cdp := dialCDP(t, wsURL)
	cdp.call("Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true})

	type offender struct {
		Tag   string  `json:"tag"`
		ID    string  `json:"id"`
		Cls   string  `json:"cls"`
		Left  float64 `json:"left"`
		Right float64 `json:"right"`
		Width float64 `json:"width"`
		Pos   string  `json:"pos"`
		Text  string  `json:"text"`
	}
	type report struct {
		TargetW    int        `json:"targetW"`
		InnerW     int        `json:"innerW"`
		DocSW      int        `json:"docSW"`
		BodySW     int        `json:"bodySW"`
		MaxScrollX float64    `json:"maxScrollX"`
		OverflowPx int        `json:"overflowPx"`
		Offenders  []offender `json:"offenders"`
	}

	audit := func(label, pagePath string, signedIn bool, w, h int) {
		t.Helper()
		if signedIn {
			cdp.call("Network.setCookie", map[string]any{
				"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
			})
		} else {
			cdp.call("Network.clearBrowserCookies", map[string]any{})
		}
		cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{
			"width":             w,
			"height":            h,
			"deviceScaleFactor": 1,
			"mobile":            true,
			"screenWidth":       w,
			"screenHeight":      h,
		})
		parsed, _ := url.Parse(pagePath)
		wantPath := pagePath
		if parsed != nil && parsed.Path != "" {
			wantPath = parsed.Path
		}
		cdp.call("Page.navigate", map[string]any{"url": ts.URL + pagePath})
		time.Sleep(300 * time.Millisecond)
		cdp.waitJS(`document.readyState === "complete"`)
		_ = wantPath
		time.Sleep(200 * time.Millisecond)

		raw := cdp.eval(`(function(){
			var targetW = ` + strconv.Itoa(w) + `;
			window.scrollTo(0, 0);
			var vw = window.innerWidth;
			var docSW = document.documentElement.scrollWidth;
			var bodySW = document.body.scrollWidth;
			window.scrollTo(200, 0);
			var maxScrollX = window.scrollX;
			window.scrollTo(0, 0);

			var offenders = [];
			var all = document.querySelectorAll("body *");
			for (var i = 0; i < all.length; i++) {
				var el = all[i];
				var st = getComputedStyle(el);
				if (st.display === "none" || st.visibility === "hidden" || st.opacity === "0") continue;
				if (el.closest("dialog:not([open])") || el.closest("[hidden]")) continue;
				// Skip children clipped inside a valid in-bounds scroll container (stop before body/html).
				var anc = el.parentElement;
				var clipped = false;
				while (anc && anc !== document.body && anc !== document.documentElement) {
					var ast = getComputedStyle(anc);
					var ar = anc.getBoundingClientRect();
					if ((ast.overflowX === "hidden" || ast.overflowX === "clip" || ast.overflowX === "auto" || ast.overflowX === "scroll") && ar.right <= targetW + 1.5 && ar.left >= -1.5) {
						clipped = true;
						break;
					}
					anc = anc.parentElement;
				}
				if (clipped) continue;
				var r = el.getBoundingClientRect();
				if (r.width < 1 || r.height < 1) continue;
				if (r.right > targetW + 1.5 || r.left < -1.5) {
					offenders.push({
						tag: el.tagName.toLowerCase(),
						id: el.id || "",
						cls: (typeof el.className === "string" ? el.className : (el.className && el.className.baseVal) || "").slice(0, 60),
						left: Math.round(r.left * 10) / 10,
						right: Math.round(r.right * 10) / 10,
						width: Math.round(r.width * 10) / 10,
						pos: st.position,
						text: (el.textContent || "").trim().replace(/\s+/g, " ").slice(0, 45)
					});
					if (offenders.length >= 15) break;
				}
			}
			return JSON.stringify({
				targetW: targetW,
				innerW: vw,
				docSW: docSW,
				bodySW: bodySW,
				maxScrollX: maxScrollX,
				overflowPx: Math.max(vw, docSW, bodySW) - targetW,
				offenders: offenders
			});
		})()`)

		var rep report
		if err := json.Unmarshal([]byte(raw), &rep); err != nil {
			t.Fatalf("%s unmarshal failed: %v (%s)", label, err, raw)
		}
		if rep.OverflowPx > 0 || rep.MaxScrollX > 0 || len(rep.Offenders) > 0 {
			t.Errorf("%s (%dx%d) path=%s: overflow=%dpx innerW=%d docSW=%d bodySW=%d maxScrollX=%.1f offenders=%d",
				label, w, h, pagePath, rep.OverflowPx, rep.InnerW, rep.DocSW, rep.BodySW, rep.MaxScrollX, len(rep.Offenders))
			for _, off := range rep.Offenders {
				t.Logf("  OFFENDER: <%s id=%q class=%q> pos=%s left=%.1f right=%.1f w=%.1f text=%q",
					off.Tag, off.ID, off.Cls, off.Pos, off.Left, off.Right, off.Width, off.Text)
			}
		}
	}

	type target struct {
		name     string
		path     string
		signedIn bool
	}
	targets := []target{
		{"auth-start", "/auth/start", false},
		{"auth-token", "/auth/token", false},
		{"status-public", "/status", false},
		{"status-authed", "/status", true},
		{"demo-public", "/demo", false},
		{"demo-authed", "/demo", true},
		{"step-viewer-authed", "/s/" + share.ShareID, true},
		{"step-viewer-public", "/s/" + share.ShareID, false},
		{"runs-cards", "/app/runs", true},
		{"runs-table", "/app/runs?layout=table", true},
		{"dashboard", "/app/dashboard", true},
		{"brain", "/app/brain", true},
		{"account", "/app/account", true},
		{"organization", "/app/organization", true},
		{"keys-new", "/app/keys/new", true},
		{"billing", "/app/billing", true},
		{"settings", "/app/settings", true},
		{"admin", "/app/admin", true},
		{"skilled-feed", "/app/marketplace/skilled", true},
		{"skilled-settings", "/app/marketplace/skilled/settings", true},
	}

	// Wait briefly for skilled doc if generated, then include it if ready.
	for i := 0; i < 30; i++ {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/app/marketplace/skilled/"+sessID, nil)
		req.AddCookie(stepCookie(testOwner))
		req.Header.Set("Accept", "application/json")
		if res, err := http.DefaultClient.Do(req); err == nil {
			b := readBody(t, res)
			if res.StatusCode == 200 && strings.Contains(b, `"status":"ready"`) {
				targets = append(targets, target{"skilled-doc", "/app/marketplace/skilled/" + sessID, true})
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}

	for _, vp := range [][2]int{{320, 568}, {360, 800}, {390, 844}, {430, 932}} {
		for _, tgt := range targets {
			audit(tgt.name, tgt.path, tgt.signedIn, vp[0], vp[1])
		}
	}
}
