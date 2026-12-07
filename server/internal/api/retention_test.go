package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestRetentionFreePaidAndConfirm(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	page := sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", testOwner)
	html := readBody(t, page)
	if page.StatusCode != http.StatusOK || !strings.Contains(html, "Free plans keep screenshots for 14 days and step text/metadata for 30 days") || !strings.Contains(html, "Upgrade to change retention") || strings.Contains(html, `name="days"`) {
		t.Fatalf("free settings %d", page.StatusCode)
	}
	freeSave := postSettings(t, ts, srv, testOwner, map[string]any{"days": 30, "confirm": true})
	if freeSave.StatusCode != http.StatusForbidden || !strings.Contains(readBody(t, freeSave), "free plans cannot change retention") {
		t.Fatalf("free save %d", freeSave.StatusCode)
	}
	memberSave := postSettings(t, ts, srv, testMember, map[string]any{"days": 30, "confirm": true})
	if memberSave.StatusCode != http.StatusForbidden || !strings.Contains(readBody(t, memberSave), "forbidden") {
		t.Fatalf("member save %d", memberSave.StatusCode)
	}

	if err := srv.accounts.SetPlan(ctx, owner.OrgID, "pro", "active", "cus", "sub"); err != nil {
		t.Fatal(err)
	}
	// Pro enforces a 180-day upper retention limit (rejects 181d and forever).
	proOver := postSettings(t, ts, srv, testOwner, map[string]any{"days": 181, "confirm": true})
	if proOver.StatusCode != http.StatusBadRequest || !strings.Contains(readBody(t, proOver), "180 days") {
		t.Fatalf("expected 400 for >180d on Pro, got %d", proOver.StatusCode)
	}
	proForever := postSettings(t, ts, srv, testOwner, map[string]any{"forever": true})
	if proForever.StatusCode != http.StatusBadRequest || !strings.Contains(readBody(t, proForever), "Enterprise") {
		t.Fatalf("expected 400 for forever on Pro, got %d", proForever.StatusCode)
	}
	noCSRF := sessionJSON(t, ts.URL+"/app/settings", `{"days":30,"confirm":true}`, testOwner)
	if noCSRF.StatusCode != http.StatusForbidden || !strings.Contains(readBody(t, noCSRF), "invalid csrf") {
		t.Fatalf("csrf %d", noCSRF.StatusCode)
	}
	oldID := "55555555-5555-4555-8555-555555555555"
	keepID := "66666666-6666-4666-8666-666666666666"
	oldAt := time.Now().UTC().Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	keepAt := time.Now().UTC().Add(-10 * 24 * time.Hour).Format(time.RFC3339Nano)
	if err := srv.accounts.InsertRun(ctx, owner, tenant.RunMeta{ID: oldID, OwnerEmail: owner.Email, Name: "old", Visibility: "private", CreatedAt: oldAt}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, owner, tenant.RunMeta{ID: keepID, OwnerEmail: owner.Email, Name: "keep", Visibility: "private", CreatedAt: keepAt}); err != nil {
		t.Fatal(err)
	}
	preview := postSettings(t, ts, srv, testOwner, map[string]any{"days": 30})
	previewBody := readBody(t, preview)
	if preview.StatusCode != http.StatusConflict || !strings.Contains(previewBody, `"would_delete":1`) {
		t.Fatalf("preview %d %s", preview.StatusCode, previewBody)
	}
	if _, err := srv.accounts.GetRun(ctx, owner, oldID); err != nil {
		t.Fatal("preview deleted the step")
	}
	saved := postSettings(t, ts, srv, testOwner, map[string]any{"days": 30, "confirm": true})
	if saved.StatusCode != http.StatusOK {
		t.Fatalf("save %d %s", saved.StatusCode, readBody(t, saved))
	}
	if _, err := srv.accounts.GetRun(ctx, owner, oldID); err == nil {
		t.Fatal("confirmed save left the old step")
	}
	if _, err := srv.accounts.GetRun(ctx, owner, keepID); err != nil {
		t.Fatalf("young step deleted: %v", err)
	}
	again, err := srv.PurgeDue(ctx)
	if err != nil || again != 0 {
		t.Fatalf("second purge %d %v", again, err)
	}
	who, _, _, err := srv.accounts.LastAudit(ctx, owner.OrgID, "set_retention", "")
	if err != nil || who != testOwner {
		t.Fatalf("retention audit %q %v", who, err)
	}

	if err := srv.accounts.SetPlan(ctx, owner.OrgID, "free", "canceled", "", ""); err != nil {
		t.Fatal(err)
	}
	graceID := "77777777-7777-4777-8777-777777777777"
	graceAt := time.Now().UTC().Add(-20 * 24 * time.Hour).Format(time.RFC3339Nano)
	if err := srv.accounts.InsertRun(ctx, owner, tenant.RunMeta{ID: graceID, OwnerEmail: owner.Email, Name: "grace", Visibility: "private", CreatedAt: graceAt}); err != nil {
		t.Fatal(err)
	}
	n, err := srv.PurgeDue(ctx)
	if err != nil || n != 0 {
		t.Fatalf("downgrade purge %d %v", n, err)
	}
	if _, err := srv.accounts.GetRun(ctx, owner, graceID); err != nil {
		t.Fatalf("grace deleted the step: %v", err)
	}
	downgraded := sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", testOwner)
	downHTML := readBody(t, downgraded)
	if !strings.Contains(downHTML, "nothing is deleted until") || strings.Contains(downHTML, `name="days"`) {
		t.Fatal("downgrade settings did not explain the grace")
	}

	outsider, err := srv.accounts.EnsureUserOrg(ctx, "other-retain@example.com")
	if err != nil {
		t.Fatal(err)
	}
	otherID := "88888888-8888-4888-8888-888888888888"
	if err := srv.accounts.InsertRun(ctx, outsider, tenant.RunMeta{ID: otherID, OwnerEmail: outsider.Email, Visibility: "private", CreatedAt: graceAt}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetPlan(ctx, outsider.OrgID, "pro", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetRetention(ctx, outsider, intPtr(30)); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.accounts.GetRun(ctx, outsider, otherID); err != nil {
		t.Fatalf("other org step %v", err)
	}
}

func postSettings(t *testing.T, ts *httptest.Server, srv *Server, email string, body map[string]any) *http.Response {
	t.Helper()
	body["csrf"] = srv.csrfToken(email)
	raw, _ := json.Marshal(body)
	return sessionJSON(t, ts.URL+"/app/settings", string(raw), email)
}

func sessionJSON(t *testing.T, url, body, email string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if email != "" {
		req.AddCookie(stepCookie(email))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func sessionPatchStep(t *testing.T, url, body, email string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPatch, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if email != "" {
		req.AddCookie(stepCookie(email))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestStepRetentionPerStepAndTooltip(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	run := createRun(t, ts, 200, 100, 1)
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()

	// Make org-visible so testMember can view it.
	visPatch := sessionPatchStep(t, ts.URL+"/s/"+share.ShareID, `{"visibility":"org"}`, testOwner)
	if visPatch.StatusCode != http.StatusOK {
		t.Fatalf("vis patch %d: %s", visPatch.StatusCode, readBody(t, visPatch))
	}
	visPatch.Body.Close()

	// 1. Free plan: owner sees tooltip reason and cannot change retention.
	freeDocRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var freeDoc contract.StepDocument
	if err := json.NewDecoder(freeDocRes.Body).Decode(&freeDoc); err != nil {
		t.Fatal(err)
	}
	freeDocRes.Body.Close()
	if freeDoc.CanChangeRetention || !strings.Contains(freeDoc.RetentionDisabledReason, "Free plans keep screenshots for 14 days and step text for 30 days") {
		t.Fatalf("unexpected free doc retention flags: can=%v reason=%q", freeDoc.CanChangeRetention, freeDoc.RetentionDisabledReason)
	}

	freePatch := sessionPatchStep(t, ts.URL+"/s/"+share.ShareID, `{"retention_mode":"days","retention_days":90}`, testOwner)
	if freePatch.StatusCode != http.StatusForbidden || !strings.Contains(readBody(t, freePatch), "free plans cannot change retention") {
		t.Fatalf("expected 403 on free plan patch, got %d", freePatch.StatusCode)
	}

	// 2. Paid plan: Pro caps step retention at 180d; Team caps at 365d; Enterprise allows 365+ days & forever.
	if err := srv.accounts.SetPlan(ctx, owner.OrgID, "pro", "active", "cus_step", "sub_step"); err != nil {
		t.Fatal(err)
	}
	proTooLong := sessionPatchStep(t, ts.URL+"/s/"+share.ShareID, `{"retention_mode":"days","retention_days":200}`, testOwner)
	if proTooLong.StatusCode != http.StatusBadRequest || !strings.Contains(readBody(t, proTooLong), "180 days") {
		t.Fatalf("expected 400 for 200d step retention on Pro, got %d", proTooLong.StatusCode)
	}
	proForeverStep := sessionPatchStep(t, ts.URL+"/s/"+share.ShareID, `{"retention_mode":"forever"}`, testOwner)
	if proForeverStep.StatusCode != http.StatusBadRequest || !strings.Contains(readBody(t, proForeverStep), "Enterprise") {
		t.Fatalf("expected 400 for forever step retention on Pro, got %d", proForeverStep.StatusCode)
	}

	if err := srv.accounts.SetPlan(ctx, owner.OrgID, "team", "active", "cus_step", "sub_step"); err != nil {
		t.Fatal(err)
	}
	memberDocRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testMember)
	var memberDoc contract.StepDocument
	if err := json.NewDecoder(memberDocRes.Body).Decode(&memberDoc); err != nil {
		t.Fatal(err)
	}
	memberDocRes.Body.Close()
	if memberDoc.CanChangeRetention || !strings.Contains(memberDoc.RetentionDisabledReason, "Only the step owner") {
		t.Fatalf("unexpected member doc retention flags: can=%v reason=%q", memberDoc.CanChangeRetention, memberDoc.RetentionDisabledReason)
	}
	memberPatch := sessionPatchStep(t, ts.URL+"/s/"+share.ShareID, `{"retention_mode":"days","retention_days":90}`, testMember)
	if memberPatch.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner member, got %d", memberPatch.StatusCode)
	}
	memberPatch.Body.Close()

	paidDocRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var paidDoc contract.StepDocument
	if err := json.NewDecoder(paidDocRes.Body).Decode(&paidDoc); err != nil {
		t.Fatal(err)
	}
	paidDocRes.Body.Close()
	if !paidDoc.CanChangeRetention || paidDoc.RetentionDisabledReason != "" || paidDoc.RetentionMode != "default" || paidDoc.RetentionMaxDays != 365 || paidDoc.CanKeepForever {
		t.Fatalf("unexpected team owner doc: can=%v reason=%q mode=%q max=%d forever=%v", paidDoc.CanChangeRetention, paidDoc.RetentionDisabledReason, paidDoc.RetentionMode, paidDoc.RetentionMaxDays, paidDoc.CanKeepForever)
	}

	// Set step retention to 90 days on Team; >365d is rejected until Enterprise.
	teamOver := sessionPatchStep(t, ts.URL+"/s/"+share.ShareID, `{"retention_mode":"days","retention_days":400}`, testOwner)
	if teamOver.StatusCode != http.StatusBadRequest || !strings.Contains(readBody(t, teamOver), "365 days") {
		t.Fatalf("expected 400 for 400d on Team, got %d", teamOver.StatusCode)
	}
	set90 := sessionPatchStep(t, ts.URL+"/s/"+share.ShareID, `{"retention_mode":"days","retention_days":90}`, testOwner)
	if set90.StatusCode != http.StatusOK {
		t.Fatalf("set 90d status %d: %s", set90.StatusCode, readBody(t, set90))
	}
	var set90Resp contract.ShareResponse
	if err := json.NewDecoder(set90.Body).Decode(&set90Resp); err != nil {
		t.Fatal(err)
	}
	set90.Body.Close()
	if set90Resp.RetentionMode != "days" || set90Resp.RetentionDays == nil || *set90Resp.RetentionDays != 90 || !strings.Contains(set90Resp.ExpiresLabel, "89 days") && !strings.Contains(set90Resp.ExpiresLabel, "90 days") {
		t.Fatalf("unexpected 90d response: %+v", set90Resp)
	}
	who, _, _, err := srv.accounts.LastAudit(ctx, owner.OrgID, "set_step_retention", run.RunID)
	if err != nil || who != testOwner {
		t.Fatalf("audit who=%q err=%v", who, err)
	}

	// Upgrade to Enterprise -> allows 365+ day retention (e.g. 730d) and forever.
	if err := srv.accounts.SetPlan(ctx, owner.OrgID, "enterprise", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	set730 := sessionPatchStep(t, ts.URL+"/s/"+share.ShareID, `{"retention_mode":"days","retention_days":730}`, testOwner)
	if set730.StatusCode != http.StatusOK {
		t.Fatalf("expected Enterprise 730d step retention 200, got %d: %s", set730.StatusCode, readBody(t, set730))
	}
	set730.Body.Close()

	// Verify purge & settings impact honor per-step overrides (forever & longer days vs shorter days).
	fortyDaysAgo := time.Now().UTC().Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	defaultOldID := "91111111-1111-4111-8111-111111111111"
	foreverOldID := "92222222-2222-4222-8222-222222222222"
	ninetyOldID := "93333333-3333-4333-8333-333333333333"
	ninetyDays := 90
	if err := srv.accounts.InsertRun(ctx, owner, tenant.RunMeta{ID: defaultOldID, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: fortyDaysAgo}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, owner, tenant.RunMeta{ID: foreverOldID, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: fortyDaysAgo, RetentionForever: true}); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.InsertRun(ctx, owner, tenant.RunMeta{ID: ninetyOldID, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: fortyDaysAgo, RetentionDays: &ninetyDays}); err != nil {
		t.Fatal(err)
	}

	// Saving org default 30d should preview would_delete=1 (only defaultOldID, NOT foreverOldID or ninetyOldID).
	preview := postSettings(t, ts, srv, testOwner, map[string]any{"days": 30})
	previewBody := readBody(t, preview)
	if preview.StatusCode != http.StatusConflict || !strings.Contains(previewBody, `"would_delete":1`) {
		t.Fatalf("expected would_delete=1 with per-step overrides, got %d %s", preview.StatusCode, previewBody)
	}
	confirmSave := postSettings(t, ts, srv, testOwner, map[string]any{"days": 30, "confirm": true})
	if confirmSave.StatusCode != http.StatusOK {
		t.Fatalf("confirm save %d: %s", confirmSave.StatusCode, readBody(t, confirmSave))
	}
	confirmSave.Body.Close()
	if _, err := srv.accounts.GetRun(ctx, owner, defaultOldID); err == nil {
		t.Fatal("default 40d step should have been purged under 30d org retention")
	}
	if _, err := srv.accounts.GetRun(ctx, owner, foreverOldID); err != nil {
		t.Fatalf("forever step was deleted: %v", err)
	}
	if _, err := srv.accounts.GetRun(ctx, owner, ninetyOldID); err != nil {
		t.Fatalf("90d step was deleted at 40d: %v", err)
	}

	// If org default is forever, a step with a finite 7d override older than 7d is still purged.
	saveForever := postSettings(t, ts, srv, testOwner, map[string]any{"forever": true})
	if saveForever.StatusCode != http.StatusOK {
		t.Fatalf("save forever %d: %s", saveForever.StatusCode, readBody(t, saveForever))
	}
	saveForever.Body.Close()
	sevenDays := 7
	shortStepID := "94444444-4444-4444-8444-444444444444"
	tenDaysAgo := time.Now().UTC().Add(-10 * 24 * time.Hour).Format(time.RFC3339Nano)
	if err := srv.accounts.InsertRun(ctx, owner, tenant.RunMeta{ID: shortStepID, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: tenDaysAgo, RetentionDays: &sevenDays}); err != nil {
		t.Fatal(err)
	}
	deleted, err := srv.PurgeDue(ctx)
	if err != nil || deleted != 1 {
		t.Fatalf("expected PurgeDue to delete 1 custom-shortened step on forever org, got %d err=%v", deleted, err)
	}
	if _, err := srv.accounts.GetRun(ctx, owner, shortStepID); err == nil {
		t.Fatal("custom 7d step remained after 10d")
	}

	// Resetting step retention back to default clears custom override.
	resetPatch := sessionPatchStep(t, ts.URL+"/s/"+share.ShareID, `{"retention_mode":"default"}`, testOwner)
	if resetPatch.StatusCode != http.StatusOK {
		t.Fatalf("reset patch %d: %s", resetPatch.StatusCode, readBody(t, resetPatch))
	}
	var resetResp contract.ShareResponse
	if err := json.NewDecoder(resetPatch.Body).Decode(&resetResp); err != nil {
		t.Fatal(err)
	}
	resetPatch.Body.Close()
	if resetResp.RetentionMode != "default" || resetResp.RetentionDays != nil {
		t.Fatalf("expected default retention after reset, got %+v", resetResp)
	}
}

func TestStepRetentionTooltipAndPickerInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	run := createRun(t, ts, 240, 140, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 40, Y: 30, WindowTitle: "Retention Demo", App: "Chrome", URL: "https://example.com", Button: intPtr(1),
	}, true)
	putPNG(t, up.UploadURL, tinyPNG(t))
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := json.NewDecoder(shareRes.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	shareRes.Body.Close()

	port, ws, logBuf := launchChrome(t)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 820, "deviceScaleFactor": 1, "mobile": false,
	})

	// 1. Free user opens step: sees "Expires in 6 days", locked state, and tooltip on click/hover.
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById('expires') !== null && !document.getElementById('expires').hidden`)

	freeState := evalJS(t, ws, `(function(){
		var btn = document.getElementById('expires');
		btn.click();
		var tip = document.getElementById('expires-tip');
		var pop = document.getElementById('expires-pop');
		return JSON.stringify({
			text: btn.textContent,
			locked: btn.classList.contains('is-locked'),
			ariaDisabled: btn.getAttribute('aria-disabled'),
			tipVisible: !tip.hidden,
			tipText: tip.textContent,
			popHidden: pop.hidden
		});
	})()`)
	if !strings.Contains(freeState, `"locked":true`) || !strings.Contains(freeState, `"ariaDisabled":"true"`) || !strings.Contains(freeState, `"tipVisible":true`) || !strings.Contains(freeState, `Free plans keep screenshots for 14 days and step text for 30 days`) || !strings.Contains(freeState, `"popHidden":true`) {
		t.Fatalf("unexpected free browser state: %s", freeState)
	}
	time.Sleep(500 * time.Millisecond)

	// 2. Upgrade to Enterprise: reload and test preset selection (90d, 730d), custom days, and keep forever.
	if err := srv.accounts.SetPlan(ctx, owner.OrgID, "enterprise", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById('expires') !== null && document.getElementById('expires').classList.contains('is-editable')`)

	// Open popover and click 90d preset.
	evalJS(t, ws, `(function(){
		document.getElementById('expires').click();
		var btns = document.querySelectorAll('#expires-presets button');
		for (var i = 0; i < btns.length; i++) {
			if (btns[i].textContent === '90d') { btns[i].click(); return 'clicked'; }
		}
		return 'missing';
	})()`)
	waitJS(t, ws, `document.getElementById('expires-pop').hidden === true && document.getElementById('expires').textContent.indexOf('89 days') !== -1 || document.getElementById('expires').textContent.indexOf('90 days') !== -1`)

	// Open popover and submit custom 45 days.
	evalJS(t, ws, `(function(){
		document.getElementById('expires').click();
		var inp = document.getElementById('expires-days-input');
		inp.value = '45';
		document.getElementById('expires-custom-form').dispatchEvent(new Event('submit', {cancelable: true}));
		return 'submitted';
	})()`)
	waitJS(t, ws, `document.getElementById('expires-pop').hidden === true && (document.getElementById('expires').textContent.indexOf('44 days') !== -1 || document.getElementById('expires').textContent.indexOf('45 days') !== -1)`)

	// Open popover and choose Keep forever.
	evalJS(t, ws, `(function(){
		document.getElementById('expires').click();
		var btns = document.querySelectorAll('#expires-presets button');
		for (var i = 0; i < btns.length; i++) {
			if (btns[i].textContent === 'Keep forever') { btns[i].click(); return 'clicked'; }
		}
		return 'missing';
	})()`)
	waitJS(t, ws, `document.getElementById('expires-pop').hidden === true && document.getElementById('expires').textContent === 'Kept forever'`)
	// Re-open popover briefly so the live screenshot shows the picker UI cleanly.
	evalJS(t, ws, `(function(){ document.getElementById('expires').click(); return 'open'; })()`)
	time.Sleep(900 * time.Millisecond)
}

func TestDecoupledMediaPurgePreservesRunTextAndMetadata(t *testing.T) {
	localDir := t.TempDir()
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: localDir,
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	// Create a run with a PNG screenshot + shell command + finalized metadata on a Free org.
	run := createRun(t, ts, 240, 140, 1)
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		X: 40, Y: 30, WindowTitle: "Decoupled Purge Demo", App: "Chrome", URL: "https://example.com", Button: intPtr(1),
	}, true)
	putPNG(t, up.UploadURL, tinyPNG(t))
	authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/commands",
		`{"seq":1,"command":"go test ./...","exit_code":0,"started_at":"2026-11-24T12:00:00Z","duration_ms":300}`).Body.Close()
	authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()

	runDir := filepath.Join(localDir, "runs", run.RunID)
	framePNG := filepath.Join(runDir, "frames", "000001.png")
	runJSON := filepath.Join(runDir, "run.json")
	if _, err := os.Stat(framePNG); err != nil {
		t.Fatalf("expected uploaded PNG at %s: %v", framePNG, err)
	}
	if _, err := os.Stat(runJSON); err != nil {
		t.Fatalf("expected run.json at %s: %v", runJSON, err)
	}

	// Age the run to 20 days old (past 14d Free media retention, still inside 30d Free text retention).
	twentyDaysAgo := time.Now().UTC().Add(-20 * 24 * time.Hour)
	if err := srv.accounts.SetRunCreatedAtForTest(ctx, owner.OrgID, run.RunID, twentyDaysAgo); err != nil {
		t.Fatalf("backdate run to 20d: %v", err)
	}

	// Phase 1 purge should delete PNG media blobs while preserving run.json & Postgres text/commands!
	deletedRuns, err := srv.PurgeDue(ctx)
	if err != nil {
		t.Fatalf("PurgeDue phase 1: %v", err)
	}
	if deletedRuns != 0 {
		t.Fatalf("expected 0 fully deleted runs at 20d on Free, got %d", deletedRuns)
	}
	if _, err := os.Stat(framePNG); !os.IsNotExist(err) {
		t.Fatalf("expected PNG frame deleted after 14d media window, stat err=%v", err)
	}
	if _, err := os.Stat(runJSON); err != nil {
		t.Fatalf("expected run.json preserved during 30d text window: %v", err)
	}
	gotMeta, err := srv.accounts.GetRun(ctx, owner, run.RunID)
	if err != nil || gotMeta.MediaPurgedAt == "" {
		t.Fatalf("expected run preserved in Postgres with media_purged_at stamped, got %+v err=%v", gotMeta, err)
	}
	cmds, err := srv.accounts.ListCommands(ctx, owner.OrgID, run.RunID)
	if err != nil || len(cmds) != 1 {
		t.Fatalf("expected commands preserved after media purge, got %d err=%v", len(cmds), err)
	}

	// Age the run to 35 days old (past 30d Free text retention) -> Phase 2 fully deletes run!
	thirtyFiveDaysAgo := time.Now().UTC().Add(-35 * 24 * time.Hour)
	if err := srv.accounts.SetRunCreatedAtForTest(ctx, owner.OrgID, run.RunID, thirtyFiveDaysAgo); err != nil {
		t.Fatalf("backdate run to 35d: %v", err)
	}
	deletedRuns, err = srv.PurgeDue(ctx)
	if err != nil || deletedRuns != 1 {
		t.Fatalf("expected 1 fully deleted run at 35d on Free, got %d err=%v", deletedRuns, err)
	}
	if _, err := srv.accounts.GetRun(ctx, owner, run.RunID); err == nil {
		t.Fatal("expected run deleted after 30d text window")
	}
}
