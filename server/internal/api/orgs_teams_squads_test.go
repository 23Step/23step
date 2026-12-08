package api

import (
	"context"
	"net"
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

func TestOrgsTeamsSquadsHierarchyAndMultiMembership(t *testing.T) {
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

	// Cannot remove org owner.
	remOwner := postSettings(t, ts, srv, testOwner, map[string]any{
		"action": "org_remove_member", "email": testOwner,
	})
	readBody(t, remOwner)
	if remOwner.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 removing owner, got %d", remOwner.StatusCode)
	}

	// On Free (1 seat), adding another enabled member is blocked until upgraded to Team.
	freeAdd := postSettings(t, ts, srv, testOwner, map[string]any{
		"action": "org_add_member", "email": "alice@example.com",
	})
	if freeAdd.StatusCode != http.StatusForbidden || !strings.Contains(readBody(t, freeAdd), "1 enabled seat") {
		t.Fatalf("expected 403 seat limit adding member on Free plan, got %d", freeAdd.StatusCode)
	}
	if err := srv.accounts.SetPlan(context.Background(), tenant.SeedOrgID, "team", "active", "cus_team", "sub_team"); err != nil {
		t.Fatal(err)
	}

	// Add alice and bob to the org subscription.
	for _, em := range []string{"alice@example.com", "bob@example.com"} {
		res := postSettings(t, ts, srv, testOwner, map[string]any{
			"action": "org_add_member", "email": em,
		})
		readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("add org member %s: %d", em, res.StatusCode)
		}
	}

	// Non-owner cannot manage teams/squads/org members.
	forbidTeam := postSettings(t, ts, srv, "alice@example.com", map[string]any{
		"action": "team_create", "team_name": "Rogue",
	})
	readBody(t, forbidTeam)
	if forbidTeam.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner team_create, got %d", forbidTeam.StatusCode)
	}

	// Create two teams: Alpha and Beta.
	createTeam := func(name string) string {
		t.Helper()
		res := postSettings(t, ts, srv, testOwner, map[string]any{
			"action": "team_create", "team_name": name,
		})
		var out struct {
			Team struct {
				ID string `json:"id"`
			} `json:"team"`
		}
		if res.StatusCode != http.StatusOK || decodeJSON(t, res, &out) != nil || out.Team.ID == "" {
			t.Fatalf("create team %s failed: %d", name, res.StatusCode)
		}
		return out.Team.ID
	}
	alphaID := createTeam("Alpha")
	betaID := createTeam("Beta")

	// Outsider not in the org cannot be designated into a team.
	badTM := postSettings(t, ts, srv, testOwner, map[string]any{
		"action": "team_add_member", "team_id": alphaID, "email": "outsider@nope.test",
	})
	readBody(t, badTM)
	if badTM.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 adding non-org member to team, got %d", badTM.StatusCode)
	}

	// Alice belongs to BOTH Alpha and Beta (multi-team); Bob belongs only to Beta.
	for _, add := range []struct{ tid, email string }{
		{alphaID, testOwner},
		{alphaID, "alice@example.com"},
		{betaID, testOwner},
		{betaID, "alice@example.com"},
		{betaID, "bob@example.com"},
	} {
		res := postSettings(t, ts, srv, testOwner, map[string]any{
			"action": "team_add_member", "team_id": add.tid, "email": add.email,
		})
		readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("team_add_member %+v: %d", add, res.StatusCode)
		}
	}

	// Create squads under Alpha and Beta.
	createSquad := func(tid, name string) string {
		t.Helper()
		res := postSettings(t, ts, srv, testOwner, map[string]any{
			"action": "squad_create", "team_id": tid, "squad_name": name,
		})
		var out struct {
			Squad struct {
				ID string `json:"id"`
			} `json:"squad"`
		}
		if res.StatusCode != http.StatusOK || decodeJSON(t, res, &out) != nil || out.Squad.ID == "" {
			t.Fatalf("create squad %s failed: %d", name, res.StatusCode)
		}
		return out.Squad.ID
	}
	sqCheckout := createSquad(alphaID, "Checkout")
	sqPayments := createSquad(alphaID, "Payments")
	sqInfra := createSquad(betaID, "Infra")

	// Bob is in Beta, NOT Alpha -> cannot be designated into Alpha's Checkout squad!
	badSQ := postSettings(t, ts, srv, testOwner, map[string]any{
		"action": "squad_add_member", "squad_id": sqCheckout, "email": "bob@example.com",
	})
	readBody(t, badSQ)
	if badSQ.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 adding non-team member to squad, got %d", badSQ.StatusCode)
	}

	// Alice belongs to multiple squads (Checkout, Payments, and Infra).
	for _, add := range []struct{ sid, email string }{
		{sqCheckout, testOwner},
		{sqCheckout, "alice@example.com"},
		{sqPayments, "alice@example.com"},
		{sqInfra, "alice@example.com"},
		{sqInfra, "bob@example.com"},
	} {
		res := postSettings(t, ts, srv, testOwner, map[string]any{
			"action": "squad_add_member", "squad_id": add.sid, "email": add.email,
		})
		readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("squad_add_member %+v: %d", add, res.StatusCode)
		}
	}

	ctx := context.Background()
	if !srv.accounts.SharesSquad(ctx, tenant.SeedOrgID, testOwner, "alice@example.com") {
		t.Fatal("owner and alice should share Checkout squad")
	}
	if !srv.accounts.SharesSquad(ctx, tenant.SeedOrgID, "alice@example.com", "bob@example.com") {
		t.Fatal("alice and bob should share Infra squad")
	}
	if srv.accounts.SharesSquad(ctx, tenant.SeedOrgID, testOwner, "bob@example.com") {
		t.Fatal("owner and bob should not share a squad")
	}

	// Check member read-only view on /app/organization lists Alice's multiple teams & squads.
	aliceOrg := sessionReq(t, http.MethodGet, ts.URL+"/app/organization", "", "alice@example.com")
	aliceHTML := readBody(t, aliceOrg)
	if !strings.Contains(aliceHTML, "Alpha") || !strings.Contains(aliceHTML, "Beta") || !strings.Contains(aliceHTML, "Checkout (Alpha)") || !strings.Contains(aliceHTML, "Infra (Beta)") {
		t.Fatalf("alice organization missing teams/squads summary: %s", aliceHTML)
	}

	// Removing Alice from Alpha cascades to Alpha's squads (Checkout, Payments) while keeping Alice in Beta & Infra!
	remTM := postSettings(t, ts, srv, testOwner, map[string]any{
		"action": "team_remove_member", "team_id": alphaID, "email": "alice@example.com",
	})
	readBody(t, remTM)
	if remTM.StatusCode != http.StatusOK {
		t.Fatalf("team_remove_member: %d", remTM.StatusCode)
	}
	if srv.accounts.SharesSquad(ctx, tenant.SeedOrgID, testOwner, "alice@example.com") {
		t.Fatal("alice should be removed from Alpha squads after leaving Alpha")
	}
	if !srv.accounts.SharesSquad(ctx, tenant.SeedOrgID, "alice@example.com", "bob@example.com") {
		t.Fatal("alice should still share Beta's Infra squad with bob")
	}

	// Removing Bob from the org cascades to Beta and Infra.
	remOrg := postSettings(t, ts, srv, testOwner, map[string]any{
		"action": "org_remove_member", "email": "bob@example.com",
	})
	readBody(t, remOrg)
	if remOrg.StatusCode != http.StatusOK {
		t.Fatalf("org_remove_member: %d", remOrg.StatusCode)
	}
	if srv.accounts.IsMember(ctx, tenant.SeedOrgID, "bob@example.com") || srv.accounts.SharesTeam(ctx, tenant.SeedOrgID, "alice@example.com", "bob@example.com") {
		t.Fatal("bob should be removed from org, teams, and squads")
	}
}

func TestStepsTabsLiveWidgetsAndMutedNotifications(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
		Team:       "squadmate@example.com,teammate@example.com,orgonly@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	tm, err := srv.accounts.CreateTeam(ctx, ownerP, "CoreTeam")
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range []string{testOwner, "squadmate@example.com", "teammate@example.com"} {
		if err := srv.accounts.AddTeamMember(ctx, ownerP, tm.ID, em); err != nil {
			t.Fatal(err)
		}
	}
	sq, err := srv.accounts.CreateSquad(ctx, ownerP, tm.ID, "CoreSquad")
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range []string{testOwner, "squadmate@example.com"} {
		if err := srv.accounts.AddSquadMember(ctx, ownerP, sq.ID, em); err != nil {
			t.Fatal(err)
		}
	}

	makeRunWithAccess := func(name, vis, disc string) (string, string) {
		t.Helper()
		res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":800,"screen_h":600,"scale":1,"run_name":"`+name+`","prompt":"Prompt for `+name+`"}`)
		var created contract.CreateRunResponse
		if err := decodeJSON(t, res, &created); err != nil {
			t.Fatal(err)
		}
		sres := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
		var shared contract.ShareResponse
		if err := decodeJSON(t, sres, &shared); err != nil {
			t.Fatal(err)
		}
		if vis != contract.VisPrivate || disc != contract.DiscHidden {
			patch := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shared.ShareID, `{"visibility":"`+vis+`","discoverability":"`+disc+`"}`, testOwner)
			if patch.StatusCode != http.StatusOK {
				t.Fatalf("patch %s (%s/%s): %d %s", name, vis, disc, patch.StatusCode, readBody(t, patch))
			}
			patch.Body.Close()
		}
		return created.RunID, shared.ShareID
	}

	privID, _ := makeRunWithAccess("OwnerPrivateRun", contract.VisPrivate, contract.DiscHidden)
	squadID, squadShare := makeRunWithAccess("OwnerSquadRun", contract.VisSquad, contract.DiscSquad)
	teamID, teamShare := makeRunWithAccess("OwnerTeamRun", contract.VisTeam, contract.DiscTeam)
	orgID, orgShare := makeRunWithAccess("OwnerOrgRun", contract.VisOrg, contract.DiscOrg)
	pubID, _ := makeRunWithAccess("OwnerPublicRun", contract.VisPublic, contract.DiscOrg)

	// Invalid discoverability > visibility must be rejected.
	badDisc := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+squadShare, `{"discoverability":"team"}`, testOwner)
	readBody(t, badDisc)
	if badDisc.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 setting discoverability=team on squad visibility, got %d", badDisc.StatusCode)
	}

	// Verify /app/steps tabs: squad, team, org.
	sqTab := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=squad", "", "squadmate@example.com"))
	if !strings.Contains(sqTab, squadShare) || strings.Contains(sqTab, teamShare) || strings.Contains(sqTab, orgShare) {
		t.Fatalf("squadmate squad tab unexpected: %s", sqTab)
	}
	tmOnSqTab := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=squad", "", "teammate@example.com"))
	if strings.Contains(tmOnSqTab, squadShare) {
		t.Fatal("non-squad teammate saw squad step in Squad tab")
	}
	tmTab := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=team", "", "teammate@example.com"))
	if !strings.Contains(tmTab, teamShare) || strings.Contains(tmTab, squadShare) {
		t.Fatalf("teammate team tab unexpected: %s", tmTab)
	}
	orgOnTmTab := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=team", "", "orgonly@example.com"))
	if strings.Contains(orgOnTmTab, teamShare) {
		t.Fatal("org-only member saw team step in Team tab")
	}
	orgTab := readBody(t, sessionReq(t, http.MethodGet, ts.URL+"/app/steps?view=org", "", "orgonly@example.com"))
	if !strings.Contains(orgTab, orgShare) {
		t.Fatal("org-only member did not see org step in Org tab")
	}

	// Verify /app/live/snapshot: owner ALWAYS sees all of their own runs (including org & public),
	// while other members only see squad (their squad) and team (their team) runs — never org or public!
	liveIDsFor := func(email string) (map[string]LiveAgent, livePayload) {
		t.Helper()
		res := sessionReq(t, http.MethodGet, ts.URL+"/app/live/snapshot", "", email)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("live snapshot %s: %d", email, res.StatusCode)
		}
		var p livePayload
		if err := decodeJSON(t, res, &p); err != nil {
			t.Fatal(err)
		}
		m := make(map[string]LiveAgent, len(p.Agents))
		for _, a := range p.Agents {
			m[a.RunID] = a
		}
		return m, p
	}

	ownerLive, _ := liveIDsFor(testOwner)
	if _, ok := ownerLive[privID]; !ok {
		t.Fatal("owner live missing private run")
	}
	if _, ok := ownerLive[squadID]; !ok {
		t.Fatal("owner live missing squad run")
	}
	if _, ok := ownerLive[teamID]; !ok {
		t.Fatal("owner live missing team run")
	}
	if a, ok := ownerLive[orgID]; !ok || !a.IsMine || a.Visibility != "org" {
		t.Fatalf("owner live missing own org run (or IsMine=false): %+v", a)
	}
	if a, ok := ownerLive[pubID]; !ok || !a.IsMine || a.Visibility != "public" {
		t.Fatalf("owner live missing own public run (or IsMine=false): %+v", a)
	}

	squadLive, squadPayload := liveIDsFor("squadmate@example.com")
	if len(squadLive) != 2 || squadLive[squadID].Visibility != "squad" || squadLive[squadID].IsMine || squadLive[teamID].Visibility != "team" || squadLive[teamID].IsMine {
		t.Fatalf("squadmate live expected squad+team runs only (IsMine=false), got %+v", squadLive)
	}
	if squadPayload.NotifySquads == nil || !*squadPayload.NotifySquads || squadPayload.NotifyTeams == nil || !*squadPayload.NotifyTeams {
		t.Fatalf("default notifications should be enabled, got %+v", squadPayload)
	}

	teamLive, _ := liveIDsFor("teammate@example.com")
	if len(teamLive) != 1 || teamLive[teamID].Visibility != "team" {
		t.Fatalf("teammate live expected team run only, got %+v", teamLive)
	}

	orgLive, _ := liveIDsFor("orgonly@example.com")
	if len(orgLive) != 0 {
		t.Fatalf("org-only member live expected 0 runs, got %+v", orgLive)
	}

	// Regular member turns off team notifications in /app/settings.
	saveNotif := postSettings(t, ts, srv, "squadmate@example.com", map[string]any{
		"action":        "notifications",
		"notify_squads": true,
		"notify_teams":  false,
	})
	if saveNotif.StatusCode != http.StatusOK {
		t.Fatalf("member save notifications: %d %s", saveNotif.StatusCode, readBody(t, saveNotif))
	}
	saveNotif.Body.Close()

	_, updatedPayload := liveIDsFor("squadmate@example.com")
	if updatedPayload.NotifySquads == nil || !*updatedPayload.NotifySquads || updatedPayload.NotifyTeams == nil || *updatedPayload.NotifyTeams {
		t.Fatalf("updated squadmate notifications unexpected: ns=%v nt=%v", updatedPayload.NotifySquads, updatedPayload.NotifyTeams)
	}
}

func TestLiveDockMutedTabBrowser(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: "squadmate@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	ownerP, _ := srv.accounts.PrincipalForEmail(ctx, testOwner)
	squadP, _ := srv.accounts.PrincipalForEmail(ctx, "squadmate@example.com")
	tm, _ := srv.accounts.CreateTeam(ctx, ownerP, "Frontend")
	_ = srv.accounts.AddTeamMember(ctx, ownerP, tm.ID, testOwner)
	_ = srv.accounts.AddTeamMember(ctx, ownerP, tm.ID, "squadmate@example.com")
	sq, _ := srv.accounts.CreateSquad(ctx, ownerP, tm.ID, "UI")
	_ = srv.accounts.AddSquadMember(ctx, ownerP, sq.ID, testOwner)
	_ = srv.accounts.AddSquadMember(ctx, ownerP, sq.ID, "squadmate@example.com")
	// Mute both squad and team notifications for owner to verify owner ALWAYS sees their own runs unmuted,
	// and mute team notifications for squadmate while keeping squad notifications enabled.
	if err := srv.accounts.SetMemberNotifications(ctx, ownerP, false, false); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.SetMemberNotifications(ctx, squadP, true, false); err != nil {
		t.Fatal(err)
	}

	makeLiveRun := func(name, vis string) string {
		res := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":800,"screen_h":600,"scale":1,"run_name":"`+name+`","prompt":"`+name+`"}`)
		var created contract.CreateRunResponse
		if err := decodeJSON(t, res, &created); err != nil {
			t.Fatal(err)
		}
		sres := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
		var shared contract.ShareResponse
		if err := decodeJSON(t, sres, &shared); err != nil {
			t.Fatal(err)
		}
		patch := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shared.ShareID, `{"visibility":"`+vis+`"}`, testOwner)
		patch.Body.Close()
		return created.RunID
	}

	squadRunID := makeLiveRun("Active Squad Agent", contract.VisSquad)
	teamRunID := makeLiveRun("Muted Team Agent", contract.VisTeam)
	_ = makeLiveRun("Owner Org Agent", contract.VisOrg)
	_ = makeLiveRun("Owner Public Agent", contract.VisPublic)

	port, ws, logBuf := launchChrome(t, "--force-device-scale-factor=1")
	setChromeWindow(t, port, ws, 1280, 900)

	// 1. Verify owner organization page renders Organization, Teams & Squads and settings renders Default Visibility options,
	//    AND owner sees all 4 of their own runs (squad, team, org, public) unmuted in the live dock!
	ownerCookie := stepCookie(testOwner)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": ownerCookie.Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/organization"})
	time.Sleep(500 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.body.textContent.indexOf("Frontend") >= 0 && document.body.textContent.indexOf("UI") >= 0`)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings"})
	time.Sleep(700 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll('select[name="default_visibility"] option').length === 4`)
	waitJS(t, ws, `window.__agentDock && document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 4`)
	evalJS(t, ws, `window.__agentDock.expand()`)
	waitJS(t, ws, `document.querySelector("[data-tab-live-count]").textContent === "4" && document.querySelector("[data-tab-muted-count]").textContent === "0" && !!document.querySelector('.agent-scope-pill[data-scope="public"]') && !!document.querySelector('.agent-scope-pill[data-scope="org"]')`)

	// 2. Verify /app/steps tabs (Mine / Squad / Team / Org).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/steps?view=mine"})
	time.Sleep(700 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.querySelectorAll(".steps-views .seg .seg-btn").length === 4`)

	// 3. Switch to squadmate with team notifications muted and squad notifications enabled.
	sumCookie := stepCookie("squadmate@example.com")
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": sumCookie.Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app/settings"})
	time.Sleep(700 * time.Millisecond)
	ws = waitPage(t, port, logBuf)

	// Wait for live dock to receive snapshot with 1 unmuted rail dot (squadRunID) and 0 muted rail dots.
	waitJS(t, ws, `window.__agentDock && document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 1`)
	railID := evalJS(t, ws, `document.querySelector("[data-rail-dots] [data-run-id]").getAttribute("data-run-id")`)
	if railID != squadRunID {
		t.Fatalf("rail dot run_id = %q, want %q (muted team run should not be on rail)", railID, squadRunID)
	}

	// Expand dock -> Live and Muted tabs appear; Live shows Squad agent, Muted shows Team agent.
	evalJS(t, ws, `window.__agentDock.expand()`)
	waitJS(t, ws, `!document.querySelector("[data-dock-tabs]").hidden && document.querySelector("[data-tab-live-count]").textContent === "1" && document.querySelector("[data-tab-muted-count]").textContent === "1"`)

	liveRowID := evalJS(t, ws, `document.querySelector("[data-running-list] [data-agent-row]") ? document.querySelector("[data-running-list] [data-agent-row]").getAttribute("data-agent-row") : ""`)
	if liveRowID != squadRunID {
		t.Fatalf("Live tab row = %q, want %q", liveRowID, squadRunID)
	}

	evalJS(t, ws, `document.querySelector('[data-dock-tab="muted"]').click()`)
	waitJS(t, ws, `window.__agentDock.getTab() === "muted"`)
	mutedRowID := evalJS(t, ws, `document.querySelector("[data-running-list] [data-agent-row]") ? document.querySelector("[data-running-list] [data-agent-row]").getAttribute("data-agent-row") : ""`)
	if mutedRowID != teamRunID {
		t.Fatalf("Muted tab row = %q, want %q", mutedRowID, teamRunID)
	}
	time.Sleep(1000 * time.Millisecond)

	// Re-enable team notifications via checkbox -> immediately unmutes onto rail & switches back to Live tab!
	evalJS(t, ws, `document.getElementById("pref-notify-teams").click()`)
	waitJS(t, ws, `document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 2 && window.__agentDock.getTab() === "live" && document.querySelectorAll("[data-running-list] [data-agent-row]").length === 2`)
	time.Sleep(800 * time.Millisecond)
}

func TestDesktopOverlayMutedTabAndSettingsBrowser(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	desktopDir, err := filepath.Abs("../../../desktop")
	if err != nil {
		t.Fatal(err)
	}
	const mockBridgeJS = `
		window.__mockPrefs = {
			hideOverlay: false, showLogo: true, notifySquads: false, notifyTeams: true,
			stagePulseEnabled: true, stagePulseDurationSec: 2.3, blurRadiusPx: 6,
			startFlashEnabled: true, doneFlashEnabled: true, flashCount: 3, flashSpeedMs: 560,
			shotBlinkEnabled: true, shotPopupEnabled: true, screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true, shotPopupSec: 4.8
		};
		window.__payloadListeners = [];
		window.__settingsListeners = [];
		window.step23Desktop = {
			getSettings: function() { return Promise.resolve({ state: "live", apiUrl: "https://api.23step.com", appUrl: "https://app.23step.com", hasToken: true, tokenPreview: "st_ab…1234", preferences: window.__mockPrefs }); },
			updateSettings: function(p) { window.__mockPrefs = Object.assign({}, window.__mockPrefs, p); window.__settingsListeners.forEach(function(fn){ fn(window.__mockPrefs); }); return Promise.resolve({ preferences: window.__mockPrefs }); },
			resetBlinkSettings: function() { return Promise.resolve({ preferences: window.__mockPrefs }); },
			saveConnection: function() { return Promise.resolve({ preferences: window.__mockPrefs }); },
			openSettingsWindow: function() {},
			previewEffect: function() {},
			openExternal: function() {},
			setInteractive: function() {},
			setLayoutState: function() {},
			onPayload: function(fn) { window.__payloadListeners.push(fn); },
			onSettingsUpdated: function(fn) { window.__settingsListeners.push(fn); },
			onPreviewEffect: function() {},
			onConnectionState: function() {},
			onToggleExpand: function() {}
		};
	`
	staticFS := http.FileServer(http.Dir(desktopDir))
	fileServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mock-bridge.js" {
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(mockBridgeJS))
			return
		}
		if r.URL.Path == "/settings.html" || r.URL.Path == "/index.html" {
			raw, err := os.ReadFile(filepath.Join(desktopDir, strings.TrimPrefix(r.URL.Path, "/")))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			html := strings.Replace(string(raw), "</head>", `<script src="./mock-bridge.js"></script></head>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(html))
			return
		}
		staticFS.ServeHTTP(w, r)
	}))
	t.Cleanup(fileServer.Close)

	desktopChromeArgs := []string{"--force-device-scale-factor=1", "--remote-debugging-address=127.0.0.1"}
	if ln, err := net.Listen("tcp", "127.0.0.1:9222"); err == nil {
		_ = ln.Close()
		desktopChromeArgs = append(desktopChromeArgs, "--remote-debugging-port=9222")
	}
	port, ws, logBuf := launchChrome(t, desktopChromeArgs...)
	setChromeWindow(t, port, ws, 540, 740)

	// 1. Verify desktop/settings.html renders Background & Plugin (both off by default), Squad & Team notification toggles, and screenshot popup toggles (both on by default).
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/settings.html"})
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!document.getElementById("pref-notify-background") && document.getElementById("pref-notify-background").checked === false && !!document.getElementById("pref-notify-plugins") && document.getElementById("pref-notify-plugins").checked === false && !!document.getElementById("pref-notify-squads") && !!document.getElementById("pref-notify-teams") && document.getElementById("pref-notify-squads").checked === false && document.getElementById("pref-notify-teams").checked === true && !!document.getElementById("pref-screenshot-popups") && document.getElementById("pref-screenshot-popups").checked === true && !!document.getElementById("pref-bg-shot-popup") && document.getElementById("pref-bg-shot-popup").checked === true`)
	saveShot(t, ws, "desktop-settings-bg-notifs.png")
	time.Sleep(800 * time.Millisecond)

	// 2. Verify desktop/index.html + renderer.js puts background agents in Background tab, plugins in Plugins tab
	//    (both quiet on rail/popups by default), and mutes squad runs into the Muted tab when expanded.
	setChromeWindow(t, port, ws, 420, 760)
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": fileServer.URL + "/index.html"})
	time.Sleep(600 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `!!window.__desktopOverlay`)
	evalJS(t, ws, `
		window.__payloadListeners.forEach(function(fn) {
			fn({
				reason: "snapshot",
				notify_squads: true,
				notify_teams: true,
				notify_background: false,
				notify_plugins: false,
				agents: [
					{ run_id: "run-priv", label: "Private Task", visibility: "private", is_background: false, running: true, finalized: false, progress: 42, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", thinking_level: "high", thinking_label: "High", token_summary: "4.2k tokens", duration_label: "9s" },
					{ run_id: "run-priv-done", label: "Finished Private Task", visibility: "private", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "2.0k tokens", duration_label: "4s" },
					{ run_id: "run-bg", label: "Verify UI Subagent", visibility: "private", is_background: true, background_kind: "subagent", running: true, finalized: false, progress: 55, stage: "subagent", stage_label: "Subagent active", stage_color: "#22d3ee", thinking_level: "medium", thinking_label: "Medium", token_summary: "3.1k tokens", duration_label: "6s" },
					{ run_id: "run-bg-done", label: "Finished Bg Command", visibility: "private", is_background: true, background_kind: "command", running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "1.1k tokens", duration_label: "2s" },
					{ run_id: "run-squad", label: "Muted Squad Task", visibility: "squad", is_background: false, running: true, finalized: false, progress: 65, stage: "tool", stage_label: "Running tool", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "8.1k tokens", duration_label: "14s" },
					{ run_id: "run-squad-done", label: "Muted Squad Done", visibility: "squad", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "5.0k tokens", duration_label: "11s" }
				],
				plugins: [
					{ id: "aegis:sess-priv", plugin_id: "aegis", plugin_name: "Aegis", plugin_icon: "🛡", unit_label: "scan", session_id: "sess-priv", title: "Private Security Review", status: "processing", status_label: "Scanning", stage_label: "Scanning", visibility: "private", is_mine: true },
					{ id: "lastlook:sess-priv-done", plugin_id: "lastlook", plugin_name: "LastLook", plugin_icon: "✦", unit_label: "brief", session_id: "sess-priv-done", title: "Finished Brief Session", status: "ready", status_label: "Brief ready", stage_label: "Brief ready", verdict: "Ready to Merge", summary: "Clean PR", visibility: "private", is_mine: true }
				]
			});
		});
	`)
	// Only foreground unmuted run-priv is on the rail when notifyBackground and notifyPlugins are off (default).
	waitJS(t, ws, `document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 1 && document.querySelector("[data-rail-dots] [data-run-id]").getAttribute("data-run-id") === "run-priv"`)

	// Background agent screenshot pops open [data-shot-pop] by default even when notifyBackground is off (keeping rail foreground-only),
	// stays open across follow-up updates without new shots, and respects backgroundShotPopupEnabled & screenshotPopupsEnabled toggles.
	evalJS(t, ws, `
		(function() {
			var sampleImg = "data:image/svg+xml;charset=utf-8," + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180"><rect width="320" height="180" fill="#1e293b"/></svg>');
			window.__payloadListeners.forEach(function(fn) {
				fn({
					reason: "screenshot",
					run_id: "run-bg",
					notify_squads: true,
					notify_teams: true,
					notify_background: false,
					notify_plugins: false,
					agents: [
						{ run_id: "run-priv", label: "Private Task", visibility: "private", is_background: false, running: true, finalized: false, progress: 42, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", thinking_level: "high", thinking_label: "High", token_summary: "4.2k tokens", duration_label: "9s" },
						{ run_id: "run-priv-done", label: "Finished Private Task", visibility: "private", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "2.0k tokens", duration_label: "4s" },
						{ run_id: "run-bg", label: "Verify UI Subagent", visibility: "private", is_background: true, background_kind: "subagent", running: true, finalized: false, progress: 55, stage: "capturing", stage_label: "Capturing screen", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "3.1k tokens", duration_label: "6s", latest_shot: { seq: 1, thumb_url: sampleImg, image_url: sampleImg, caption: "Chrome · Subagent QA" } },
						{ run_id: "run-bg-done", label: "Finished Bg Command", visibility: "private", is_background: true, background_kind: "command", running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "1.1k tokens", duration_label: "2s" },
						{ run_id: "run-squad", label: "Muted Squad Task", visibility: "squad", is_background: false, running: true, finalized: false, progress: 65, stage: "tool", stage_label: "Running tool", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "8.1k tokens", duration_label: "14s" },
						{ run_id: "run-squad-done", label: "Muted Squad Done", visibility: "squad", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "5.0k tokens", duration_label: "11s" }
					],
					plugins: [
						{ id: "aegis:sess-priv", plugin_id: "aegis", plugin_name: "Aegis", plugin_icon: "🛡", unit_label: "scan", session_id: "sess-priv", title: "Private Security Review", status: "processing", status_label: "Scanning", stage_label: "Scanning", visibility: "private", is_mine: true },
						{ id: "lastlook:sess-priv-done", plugin_id: "lastlook", plugin_name: "LastLook", plugin_icon: "✦", unit_label: "brief", session_id: "sess-priv-done", title: "Finished Brief Session", status: "ready", status_label: "Brief ready", stage_label: "Brief ready", verdict: "Ready to Merge", summary: "Clean PR", visibility: "private", is_mine: true }
					]
				});
			});
		})();
	`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-pop]").getAttribute("data-flash-kind") === "shot" && document.querySelector("[data-shot-title]").textContent === "Verify UI Subagent" && !document.querySelector("[data-shot-thumb-wrap]").hidden && document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 1`)

	// Follow-up tick for run-bg without a new screenshot keeps the screenshot popup open and updates tokens.
	evalJS(t, ws, `
		(function() {
			var sampleImg = "data:image/svg+xml;charset=utf-8," + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180"><rect width="320" height="180" fill="#1e293b"/></svg>');
			window.__payloadListeners.forEach(function(fn) {
				fn({
					reason: "run_updated",
					run_id: "run-bg",
					notify_squads: true,
					notify_teams: true,
					notify_background: false,
					notify_plugins: false,
					agents: [
						{ run_id: "run-priv", label: "Private Task", visibility: "private", is_background: false, running: true, finalized: false, progress: 42, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", thinking_level: "high", thinking_label: "High", token_summary: "4.2k tokens", duration_label: "9s" },
						{ run_id: "run-priv-done", label: "Finished Private Task", visibility: "private", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "2.0k tokens", duration_label: "4s" },
						{ run_id: "run-bg", label: "Verify UI Subagent", visibility: "private", is_background: true, background_kind: "subagent", running: true, finalized: false, progress: 60, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", thinking_level: "medium", thinking_label: "Medium", token_summary: "3.9k tokens", duration_label: "7s", latest_shot: { seq: 1, thumb_url: sampleImg, image_url: sampleImg, caption: "Chrome · Subagent QA" } },
						{ run_id: "run-bg-done", label: "Finished Bg Command", visibility: "private", is_background: true, background_kind: "command", running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "1.1k tokens", duration_label: "2s" },
						{ run_id: "run-squad", label: "Muted Squad Task", visibility: "squad", is_background: false, running: true, finalized: false, progress: 65, stage: "tool", stage_label: "Running tool", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "8.1k tokens", duration_label: "14s" },
						{ run_id: "run-squad-done", label: "Muted Squad Done", visibility: "squad", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "5.0k tokens", duration_label: "11s" }
					],
					plugins: [
						{ id: "aegis:sess-priv", plugin_id: "aegis", plugin_name: "Aegis", plugin_icon: "🛡", unit_label: "scan", session_id: "sess-priv", title: "Private Security Review", status: "processing", status_label: "Scanning", stage_label: "Scanning", visibility: "private", is_mine: true },
						{ id: "lastlook:sess-priv-done", plugin_id: "lastlook", plugin_name: "LastLook", plugin_icon: "✦", unit_label: "brief", session_id: "sess-priv-done", title: "Finished Brief Session", status: "ready", status_label: "Brief ready", stage_label: "Brief ready", verdict: "Ready to Merge", summary: "Clean PR", visibility: "private", is_mine: true }
					]
				});
			});
		})();
	`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-tokens]").textContent === "3.9k tokens"`)

	// Turning off backgroundShotPopupEnabled immediately hides the open background screenshot popup and blocks further background screenshots while allowing foreground screenshots.
	evalJS(t, ws, `window.step23Desktop.updateSettings({ backgroundShotPopupEnabled: false })`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true`)
	evalJS(t, ws, `
		(function() {
			var sampleImg = "data:image/svg+xml;charset=utf-8," + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180"><rect width="320" height="180" fill="#1e293b"/></svg>');
			window.__payloadListeners.forEach(function(fn) {
				fn({
					reason: "screenshot",
					run_id: "run-bg",
					notify_squads: true,
					notify_teams: true,
					notify_background: false,
					notify_plugins: false,
					agents: [
						{ run_id: "run-priv", label: "Private Task", visibility: "private", is_background: false, running: true, finalized: false, progress: 42, stage: "thinking", stage_label: "Thinking", stage_color: "#a78bfa", thinking_level: "high", thinking_label: "High", token_summary: "4.2k tokens", duration_label: "9s" },
						{ run_id: "run-priv-done", label: "Finished Private Task", visibility: "private", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "2.0k tokens", duration_label: "4s" },
						{ run_id: "run-bg", label: "Verify UI Subagent", visibility: "private", is_background: true, background_kind: "subagent", running: true, finalized: false, progress: 65, stage: "capturing", stage_label: "Capturing screen", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "4.1k tokens", duration_label: "8s", latest_shot: { seq: 2, thumb_url: sampleImg, image_url: sampleImg, caption: "Chrome · Subagent QA 2" } },
						{ run_id: "run-bg-done", label: "Finished Bg Command", visibility: "private", is_background: true, background_kind: "command", running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "1.1k tokens", duration_label: "2s" },
						{ run_id: "run-squad", label: "Muted Squad Task", visibility: "squad", is_background: false, running: true, finalized: false, progress: 65, stage: "tool", stage_label: "Running tool", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "8.1k tokens", duration_label: "14s" },
						{ run_id: "run-squad-done", label: "Muted Squad Done", visibility: "squad", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "5.0k tokens", duration_label: "11s" }
					],
					plugins: [
						{ id: "aegis:sess-priv", plugin_id: "aegis", plugin_name: "Aegis", plugin_icon: "🛡", unit_label: "scan", session_id: "sess-priv", title: "Private Security Review", status: "processing", status_label: "Scanning", stage_label: "Scanning", visibility: "private", is_mine: true },
						{ id: "lastlook:sess-priv-done", plugin_id: "lastlook", plugin_name: "LastLook", plugin_icon: "✦", unit_label: "brief", session_id: "sess-priv-done", title: "Finished Brief Session", status: "ready", status_label: "Brief ready", stage_label: "Brief ready", verdict: "Ready to Merge", summary: "Clean PR", visibility: "private", is_mine: true }
					]
				});
			});
		})();
	`)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("expected background screenshot to stay hidden when backgroundShotPopupEnabled=false")
	}

	// Foreground screenshot still pops up when only backgroundShotPopupEnabled is off, then turning screenshotPopupsEnabled off hides and blocks it too.
	evalJS(t, ws, `
		(function() {
			var sampleImg = "data:image/svg+xml;charset=utf-8," + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180"><rect width="320" height="180" fill="#1e293b"/></svg>');
			window.__payloadListeners.forEach(function(fn) {
				fn({
					reason: "screenshot",
					run_id: "run-priv",
					notify_squads: true,
					notify_teams: true,
					notify_background: false,
					notify_plugins: false,
					agents: [
						{ run_id: "run-priv", label: "Private Task", visibility: "private", is_background: false, running: true, finalized: false, progress: 48, stage: "capturing", stage_label: "Capturing screen", stage_color: "#60a5fa", thinking_level: "high", thinking_label: "High", token_summary: "4.6k tokens", duration_label: "10s", latest_shot: { seq: 1, thumb_url: sampleImg, image_url: sampleImg, caption: "Chrome · Private UI" } },
						{ run_id: "run-priv-done", label: "Finished Private Task", visibility: "private", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "2.0k tokens", duration_label: "4s" },
						{ run_id: "run-bg", label: "Verify UI Subagent", visibility: "private", is_background: true, background_kind: "subagent", running: true, finalized: false, progress: 65, stage: "capturing", stage_label: "Capturing screen", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "4.1k tokens", duration_label: "8s", latest_shot: { seq: 2, thumb_url: sampleImg, image_url: sampleImg, caption: "Chrome · Subagent QA 2" } },
						{ run_id: "run-bg-done", label: "Finished Bg Command", visibility: "private", is_background: true, background_kind: "command", running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "1.1k tokens", duration_label: "2s" },
						{ run_id: "run-squad", label: "Muted Squad Task", visibility: "squad", is_background: false, running: true, finalized: false, progress: 65, stage: "tool", stage_label: "Running tool", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "8.1k tokens", duration_label: "14s" },
						{ run_id: "run-squad-done", label: "Muted Squad Done", visibility: "squad", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "5.0k tokens", duration_label: "11s" }
					],
					plugins: [
						{ id: "aegis:sess-priv", plugin_id: "aegis", plugin_name: "Aegis", plugin_icon: "🛡", unit_label: "scan", session_id: "sess-priv", title: "Private Security Review", status: "processing", status_label: "Scanning", stage_label: "Scanning", visibility: "private", is_mine: true },
						{ id: "lastlook:sess-priv-done", plugin_id: "lastlook", plugin_name: "LastLook", plugin_icon: "✦", unit_label: "brief", session_id: "sess-priv-done", title: "Finished Brief Session", status: "ready", status_label: "Brief ready", stage_label: "Brief ready", verdict: "Ready to Merge", summary: "Clean PR", visibility: "private", is_mine: true }
					]
				});
			});
		})();
	`)
	waitJS(t, ws, `!document.querySelector("[data-shot-pop]").hidden && document.querySelector("[data-shot-title]").textContent === "Private Task"`)
	evalJS(t, ws, `window.step23Desktop.updateSettings({ screenshotPopupsEnabled: false })`)
	waitJS(t, ws, `document.querySelector("[data-shot-pop]").hidden === true`)
	evalJS(t, ws, `
		(function() {
			var sampleImg = "data:image/svg+xml;charset=utf-8," + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180"><rect width="320" height="180" fill="#1e293b"/></svg>');
			window.__payloadListeners.forEach(function(fn) {
				fn({
					reason: "screenshot",
					run_id: "run-priv",
					notify_squads: true,
					notify_teams: true,
					notify_background: false,
					notify_plugins: false,
					agents: [
						{ run_id: "run-priv", label: "Private Task", visibility: "private", is_background: false, running: true, finalized: false, progress: 52, stage: "capturing", stage_label: "Capturing screen", stage_color: "#60a5fa", thinking_level: "high", thinking_label: "High", token_summary: "4.9k tokens", duration_label: "11s", latest_shot: { seq: 2, thumb_url: sampleImg, image_url: sampleImg, caption: "Chrome · Private UI 2" } },
						{ run_id: "run-priv-done", label: "Finished Private Task", visibility: "private", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "2.0k tokens", duration_label: "4s" },
						{ run_id: "run-bg", label: "Verify UI Subagent", visibility: "private", is_background: true, background_kind: "subagent", running: true, finalized: false, progress: 65, stage: "capturing", stage_label: "Capturing screen", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "4.1k tokens", duration_label: "8s", latest_shot: { seq: 2, thumb_url: sampleImg, image_url: sampleImg, caption: "Chrome · Subagent QA 2" } },
						{ run_id: "run-bg-done", label: "Finished Bg Command", visibility: "private", is_background: true, background_kind: "command", running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "1.1k tokens", duration_label: "2s" },
						{ run_id: "run-squad", label: "Muted Squad Task", visibility: "squad", is_background: false, running: true, finalized: false, progress: 65, stage: "tool", stage_label: "Running tool", stage_color: "#60a5fa", thinking_level: "medium", thinking_label: "Medium", token_summary: "8.1k tokens", duration_label: "14s" },
						{ run_id: "run-squad-done", label: "Muted Squad Done", visibility: "squad", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "5.0k tokens", duration_label: "11s" }
					],
					plugins: [
						{ id: "aegis:sess-priv", plugin_id: "aegis", plugin_name: "Aegis", plugin_icon: "🛡", unit_label: "scan", session_id: "sess-priv", title: "Private Security Review", status: "processing", status_label: "Scanning", stage_label: "Scanning", visibility: "private", is_mine: true },
						{ id: "lastlook:sess-priv-done", plugin_id: "lastlook", plugin_name: "LastLook", plugin_icon: "✦", unit_label: "brief", session_id: "sess-priv-done", title: "Finished Brief Session", status: "ready", status_label: "Brief ready", stage_label: "Brief ready", verdict: "Ready to Merge", summary: "Clean PR", visibility: "private", is_mine: true }
					]
				});
			});
		})();
	`)
	if evalJS(t, ws, `String(document.querySelector("[data-shot-pop]").hidden)`) != "true" {
		t.Fatalf("expected foreground screenshot to stay hidden when screenshotPopupsEnabled=false")
	}
	evalJS(t, ws, `window.step23Desktop.updateSettings({ screenshotPopupsEnabled: true, backgroundShotPopupEnabled: true })`)

	evalJS(t, ws, `window.__desktopOverlay.expand()`)
	waitJS(t, ws, `!document.querySelector("[data-dock-tabs]").hidden && document.querySelector("[data-tab-live-count]").textContent === "1" && document.querySelector("[data-tab-bg-count]").textContent === "1" && document.querySelector("[data-tab-plugins-count]").textContent === "1" && document.querySelector("[data-tab-muted-count]").textContent === "1"`)

	// Verify 4-tab bar (Live, Background, Plugins, Muted) fits cleanly inside the 332px panel with zero wrapping or overlap.
	tabGeom := evalJS(t, ws, `(function(){
		var btns = Array.prototype.slice.call(document.querySelectorAll("[data-dock-tabs] button:not([hidden])"));
		if (btns.length !== 4) return "btns=" + btns.length;
		var top0 = Math.round(btns[0].getBoundingClientRect().top);
		for (var i = 1; i < btns.length; i++) {
			if (Math.abs(Math.round(btns[i].getBoundingClientRect().top) - top0) > 2) return "wrapped";
		}
		var panelR = document.querySelector("[data-dock-panel]").getBoundingClientRect();
		var lastR = btns[btns.length - 1].getBoundingClientRect();
		return lastR.right <= panelR.right + 1 ? "ok" : ("overflow:" + lastR.right + ">" + panelR.right);
	})()`)
	if tabGeom != "ok" {
		t.Fatalf("desktop 4-tab geometry check failed: %s", tabGeom)
	}

	// Switch to Background tab -> shows run-bg with Subagent badge.
	evalJS(t, ws, `document.querySelector('[data-dock-tab="background"]').click()`)
	waitJS(t, ws, `window.__desktopOverlay.getTab() === "background" && document.querySelector("[data-running-list] [data-agent-row]").getAttribute("data-agent-row") === "run-bg" && document.querySelector("[data-running-list] .agent-bg-pill").textContent === "Subagent"`)
	saveShot(t, ws, "desktop-overlay-background-tab.png")

	// Switch to Plugins tab -> shows running Aegis scan + completed LastLook brief with plugin pills.
	evalJS(t, ws, `document.querySelector('[data-dock-tab="plugins"]').click()`)
	waitJS(t, ws, `window.__desktopOverlay.getTab() === "plugins" && !!document.querySelector('[data-running-list] [data-plugin-row="aegis:sess-priv"]') && !!document.querySelector('[data-done-list] [data-dock-plugin="lastlook:sess-priv-done"]')`)
	saveShot(t, ws, "desktop-overlay-plugins-tab.png")

	// Switch to Muted tab -> shows run-squad.
	evalJS(t, ws, `document.querySelector('[data-dock-tab="muted"]').click()`)
	waitJS(t, ws, `window.__desktopOverlay.getTab() === "muted" && document.querySelector("[data-running-list] [data-agent-row]").getAttribute("data-agent-row") === "run-squad"`)

	// Enable notifyBackground & notifyPlugins in Electron preferences -> run-bg and aegis:sess-priv appear on the rail, while remaining in their tabs!
	evalJS(t, ws, `window.step23Desktop.updateSettings({ notifyBackground: true, notifyPlugins: true })`)
	waitJS(t, ws, `document.querySelectorAll("[data-rail-dots] [data-run-id]").length === 3 && document.querySelector("[data-tab-bg-count]").textContent === "1" && document.querySelector("[data-tab-plugins-count]").textContent === "1" && document.querySelector("[data-tab-live-count]").textContent === "1"`)

	// Complete all running tasks -> tab badges drop to 0 while completed lists remain populated in each tab.
	evalJS(t, ws, `
		window.__payloadListeners.forEach(function(fn) {
			fn({
				reason: "run_completed",
				run_id: "run-squad",
				notify_squads: true,
				notify_teams: true,
				notify_background: true,
				notify_plugins: true,
				agents: [
					{ run_id: "run-priv", label: "Private Task", visibility: "private", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "4.2k tokens", duration_label: "10s" },
					{ run_id: "run-bg", label: "Verify UI Subagent", visibility: "private", is_background: true, background_kind: "subagent", running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "3.1k tokens", duration_label: "7s" },
					{ run_id: "run-squad", label: "Muted Squad Task", visibility: "squad", is_background: false, running: false, finalized: true, progress: 100, stage: "completed", stage_label: "Completed", status_label: "Completed", stage_color: "#34d399", token_summary: "8.1k tokens", duration_label: "15s" }
				],
				plugins: [
					{ id: "aegis:sess-priv", plugin_id: "aegis", plugin_name: "Aegis", plugin_icon: "🛡", unit_label: "scan", session_id: "sess-priv", title: "Private Security Review", status: "ready", status_label: "Scan ready", stage_label: "Scan ready", score: 96, has_score: true, verdict: "Pass", visibility: "private", is_mine: true },
					{ id: "lastlook:sess-priv-done", plugin_id: "lastlook", plugin_name: "LastLook", plugin_icon: "✦", unit_label: "brief", session_id: "sess-priv-done", title: "Finished Brief Session", status: "ready", status_label: "Brief ready", stage_label: "Brief ready", verdict: "Ready to Merge", summary: "Clean PR", visibility: "private", is_mine: true }
				]
			});
		});
	`)
	waitJS(t, ws, `document.querySelector("[data-tab-live-count]").textContent === "0" && document.querySelector("[data-tab-bg-count]").textContent === "0" && document.querySelector("[data-tab-plugins-count]").textContent === "0" && document.querySelector("[data-tab-muted-count]").textContent === "0" && document.querySelectorAll("[data-done-list] [data-session-card]").length === 2 && document.querySelectorAll("[data-done-list] [data-agent-row]").length === 0`)
	evalJS(t, ws, `document.querySelector('[data-done-list] [data-session-toggle="run:run-squad"]').click()`)
	waitJS(t, ws, `document.querySelectorAll("[data-done-list] [data-agent-row]").length === 1 && document.querySelector("[data-done-list] [data-agent-row]").getAttribute("data-agent-row") === "run-squad"`)
	time.Sleep(1000 * time.Millisecond)
}
