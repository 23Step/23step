package tenant

import (
	"context"
	"errors"
	"testing"
)

func TestOrgsTeamsSquadsAndLiveRuns(t *testing.T) {
	db, err := Open("sqlite", t.TempDir()+"/meta.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "owner@example.com", []string{
		"alice@example.com",
		"bob@example.com",
		"orgonly@example.com",
	}); err != nil {
		t.Fatal(err)
	}

	owner, err := db.PrincipalForEmail(ctx, "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := db.PrincipalForEmail(ctx, "alice@example.com")
	bob, _ := db.PrincipalForEmail(ctx, "bob@example.com")
	orgOnly, _ := db.PrincipalForEmail(ctx, "orgonly@example.com")

	// Non-org member cannot be added to a team.
	teamA, err := db.CreateTeam(ctx, owner, "Team Alpha")
	if err != nil {
		t.Fatal(err)
	}
	teamB, err := db.CreateTeam(ctx, owner, "Team Beta")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddTeamMember(ctx, owner, teamA.ID, "stranger@nope.test"); !errors.Is(err, ErrNotOrgMember) {
		t.Fatalf("expected ErrNotOrgMember, got %v", err)
	}

	// Alice is in Team Alpha AND Team Beta; Bob is in Team Beta only.
	for _, m := range []struct{ tid, email string }{
		{teamA.ID, owner.Email},
		{teamA.ID, alice.Email},
		{teamB.ID, alice.Email},
		{teamB.ID, bob.Email},
	} {
		if err := db.AddTeamMember(ctx, owner, m.tid, m.email); err != nil {
			t.Fatal(err)
		}
	}

	// Squads are designated from teams: Bob (not in Team Alpha) cannot join Squad A1.
	squadA1, err := db.CreateSquad(ctx, owner, teamA.ID, "Squad Checkout")
	if err != nil {
		t.Fatal(err)
	}
	squadB1, err := db.CreateSquad(ctx, owner, teamB.ID, "Squad Infra")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddSquadMember(ctx, owner, squadA1.ID, bob.Email); !errors.Is(err, ErrNotTeamMember) {
		t.Fatalf("expected ErrNotTeamMember, got %v", err)
	}

	// Alice joins both Squad Checkout (Alpha) and Squad Infra (Beta).
	for _, m := range []struct{ sid, email string }{
		{squadA1.ID, owner.Email},
		{squadA1.ID, alice.Email},
		{squadB1.ID, alice.Email},
		{squadB1.ID, bob.Email},
	} {
		if err := db.AddSquadMember(ctx, owner, m.sid, m.email); err != nil {
			t.Fatal(err)
		}
	}

	// Default visibility supports private, squad, team, org (and rejects public).
	for _, vis := range []string{"private", "squad", "team", "org"} {
		if err := db.SetDefaultVisibility(ctx, owner, vis); err != nil {
			t.Fatalf("SetDefaultVisibility(%s): %v", vis, err)
		}
		o, err := db.Org(ctx, owner.OrgID)
		if err != nil || o.EffectiveDefaultVisibility() != vis {
			t.Fatalf("EffectiveDefaultVisibility = %q, want %q (err=%v)", o.EffectiveDefaultVisibility(), vis, err)
		}
	}
	if err := db.SetDefaultVisibility(ctx, owner, "public"); !errors.Is(err, ErrDefaultVisibility) {
		t.Fatalf("expected ErrDefaultVisibility for public, got %v", err)
	}

	// Insert runs for owner across all 5 visibilities.
	for _, r := range []RunMeta{
		{ID: "r-priv", OwnerEmail: owner.Email, Visibility: "private", CreatedAt: "2026-06-01T00:00:01Z"},
		{ID: "r-squad", OwnerEmail: owner.Email, Visibility: "squad", CreatedAt: "2026-06-01T00:00:02Z"},
		{ID: "r-team", OwnerEmail: owner.Email, Visibility: "team", CreatedAt: "2026-06-01T00:00:03Z"},
		{ID: "r-org", OwnerEmail: owner.Email, Visibility: "org", CreatedAt: "2026-06-01T00:00:04Z"},
		{ID: "r-pub", OwnerEmail: owner.Email, Visibility: "public", CreatedAt: "2026-06-01T00:00:05Z"},
	} {
		if err := db.InsertRun(ctx, owner, r); err != nil {
			t.Fatal(err)
		}
	}

	// LiveRuns always includes all of the caller's own runs (regardless of visibility),
	// plus squad (your squad) and team (your team) runs — never other members' org or public runs.
	ownerLive, err := db.ListLiveRuns(ctx, owner, 24)
	if err != nil {
		t.Fatal(err)
	}
	if got := runIDs(ownerLive); len(got) != 5 || !hasID(got, "r-priv") || !hasID(got, "r-squad") || !hasID(got, "r-team") || !hasID(got, "r-org") || !hasID(got, "r-pub") {
		t.Fatalf("owner live runs = %v, want [r-pub r-org r-team r-squad r-priv]", got)
	}

	aliceLive, err := db.ListLiveRuns(ctx, alice, 24)
	if err != nil {
		t.Fatal(err)
	}
	if got := runIDs(aliceLive); len(got) != 2 || !hasID(got, "r-squad") || !hasID(got, "r-team") {
		t.Fatalf("alice live runs = %v, want [r-team r-squad]", got)
	}

	orgOnlyLive, err := db.ListLiveRuns(ctx, orgOnly, 24)
	if err != nil || len(orgOnlyLive) != 0 {
		t.Fatalf("orgOnly live runs = %v (err=%v), want empty", runIDs(orgOnlyLive), err)
	}

	// Member notifications persist per member; background notifications default to off.
	if err := db.SetMemberNotifications(ctx, alice, false, true); err != nil {
		t.Fatal(err)
	}
	alicePrefs, err := db.MemberNotifications(ctx, alice.OrgID, alice.Email)
	if err != nil || alicePrefs.NotifySquads || !alicePrefs.NotifyTeams || alicePrefs.NotifyBackground {
		t.Fatalf("alice notification prefs = %+v (err=%v)", alicePrefs, err)
	}
	ownerPrefs, err := db.MemberNotifications(ctx, owner.OrgID, owner.Email)
	if err != nil || !ownerPrefs.NotifySquads || !ownerPrefs.NotifyTeams || ownerPrefs.NotifyBackground {
		t.Fatalf("owner notification prefs = %+v (err=%v)", ownerPrefs, err)
	}
	if err := db.SetMemberNotificationSettings(ctx, alice, NotificationSettings{
		NotifySquads:     false,
		NotifyTeams:      true,
		NotifyBackground: true,
	}); err != nil {
		t.Fatal(err)
	}
	alicePrefs2, err := db.MemberNotifications(ctx, alice.OrgID, alice.Email)
	if err != nil || !alicePrefs2.NotifyBackground || alicePrefs2.NotifySquads || !alicePrefs2.NotifyTeams {
		t.Fatalf("alice updated notification prefs = %+v (err=%v)", alicePrefs2, err)
	}
	ownerPrefs2, err := db.MemberNotifications(ctx, owner.OrgID, owner.Email)
	if err != nil || ownerPrefs2.NotifyBackground {
		t.Fatalf("owner background notifications should remain false: %+v (err=%v)", ownerPrefs2, err)
	}

	// Member UI tuning preferences default to empty (progress bar off) and persist per member.
	if gotUI, err := db.MemberUIPrefs(ctx, owner.OrgID, owner.Email); err != nil || gotUI != "" {
		t.Fatalf("initial MemberUIPrefs = %q (err=%v)", gotUI, err)
	}
	if ownerPrefs2.HasShowProgressBar || ownerPrefs2.ShowProgressBar {
		t.Fatalf("expected ShowProgressBar off by default: %+v", ownerPrefs2)
	}
	if err := db.SetMemberUIPrefs(ctx, owner, `{"showLogo":false,"showProgressBar":true,"blurRadiusPx":11}`); err != nil {
		t.Fatal(err)
	}
	if gotUI, err := db.MemberUIPrefs(ctx, owner.OrgID, owner.Email); err != nil || gotUI != `{"showLogo":false,"showProgressBar":true,"blurRadiusPx":11}` {
		t.Fatalf("saved MemberUIPrefs = %q (err=%v)", gotUI, err)
	}
	ownerPrefs3, err := db.MemberNotifications(ctx, owner.OrgID, owner.Email)
	if err != nil || !ownerPrefs3.HasShowProgressBar || !ownerPrefs3.ShowProgressBar {
		t.Fatalf("expected ShowProgressBar=true from MemberNotifications after opt-in, got %+v (err=%v)", ownerPrefs3, err)
	}
	if aliceUI, err := db.MemberUIPrefs(ctx, alice.OrgID, alice.Email); err != nil || aliceUI != "" {
		t.Fatalf("alice MemberUIPrefs = %q, want empty (err=%v)", aliceUI, err)
	}
}
