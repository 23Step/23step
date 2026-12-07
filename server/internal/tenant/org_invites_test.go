package tenant

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestCreateUserOrgAndMultiOrgPrincipalResolution(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)

	// 1. Personal login creates a personal org.
	personalP, created, err := db.EnsureIdentityOrg(ctx, IdentityLogin{Email: "konrad@outlook.com"})
	if err != nil || !created {
		t.Fatalf("EnsureIdentityOrg personal = (%+v, %v, %v)", personalP, created, err)
	}

	// 2. User creates a real OSS organization self-serve.
	ossOrg, err := db.CreateUserOrg(ctx, "konrad@outlook.com", "OpenUI Collective")
	if err != nil {
		t.Fatalf("CreateUserOrg: %v", err)
	}
	if ossOrg.Name != "OpenUI Collective" || ossOrg.OwnerEmail != "konrad@outlook.com" || ossOrg.Plan != "free" {
		t.Fatalf("unexpected ossOrg: %+v", ossOrg)
	}

	// 3. ListUserOrgs returns both organizations.
	orgs, err := db.ListUserOrgs(ctx, "konrad@outlook.com")
	if err != nil {
		t.Fatalf("ListUserOrgs: %v", err)
	}
	if len(orgs) != 2 {
		t.Fatalf("ListUserOrgs count = %d, want 2: %+v", len(orgs), orgs)
	}

	// 4. PrincipalForEmailInOrg honors preferred org and falls back cleanly for non-member orgs.
	pOSS, err := db.PrincipalForEmailInOrg(ctx, "konrad@outlook.com", ossOrg.ID)
	if err != nil || pOSS.OrgID != ossOrg.ID {
		t.Fatalf("PrincipalForEmailInOrg(oss) = (%+v, %v)", pOSS, err)
	}
	pPersonal, err := db.PrincipalForEmailInOrg(ctx, "konrad@outlook.com", personalP.OrgID)
	if err != nil || pPersonal.OrgID != personalP.OrgID {
		t.Fatalf("PrincipalForEmailInOrg(personal) = (%+v, %v)", pPersonal, err)
	}
	pFallback, err := db.PrincipalForEmailInOrg(ctx, "konrad@outlook.com", "org_does_not_exist")
	if err != nil || (pFallback.OrgID != personalP.OrgID && pFallback.OrgID != ossOrg.ID) {
		t.Fatalf("PrincipalForEmailInOrg(unknown) = (%+v, %v)", pFallback, err)
	}

	// 5. Enforces MaxOwnedOrgsPerUser cap.
	for i := len(orgs); i < MaxOwnedOrgsPerUser; i++ {
		if _, err := db.CreateUserOrg(ctx, "konrad@outlook.com", fmt.Sprintf("Extra Org %d", i)); err != nil {
			t.Fatalf("CreateUserOrg %d: %v", i, err)
		}
	}
	if _, err := db.CreateUserOrg(ctx, "konrad@outlook.com", "One Too Many"); !errors.Is(err, ErrOrgLimit) {
		t.Fatalf("expected ErrOrgLimit, got %v", err)
	}
}

func TestOrgInviteLinksSeatLimitsConcurrencyAndRevocation(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)

	ossOrg, err := db.CreateUserOrg(ctx, "maintainer@outlook.com", "OpenStep OSS")
	if err != nil {
		t.Fatal(err)
	}
	ownerP := Principal{OrgID: ossOrg.ID, UserID: "maintainer@outlook.com", Email: "maintainer@outlook.com", Session: true}

	// Reject invalid role & expired timestamp.
	if _, err := db.CreateOrgInvite(ctx, ownerP, "bad role", "owner", 0, nil); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("expected ErrInvalidName for role=owner, got %v", err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := db.CreateOrgInvite(ctx, ownerP, "past", "member", 0, &past); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("expected ErrInvalidName for past expiry, got %v", err)
	}

	// Create a valid invite link while org is still on Free (1 seat).
	exp := time.Now().UTC().Add(24 * time.Hour)
	inv, err := db.CreateOrgInvite(ctx, ownerP, "Discord contributors", "member", 2, &exp)
	if err != nil {
		t.Fatalf("CreateOrgInvite: %v", err)
	}
	if !ValidOrgInviteToken(inv.Token) {
		t.Fatalf("generated invalid invite token %q", inv.Token)
	}

	// Free plan (1 seat) rejects joining and must NOT burn uses_count.
	if _, _, err := db.AcceptOrgInvite(ctx, inv.Token, "contrib1@gmail.com", time.Now().UTC()); !errors.Is(err, ErrSeatLimit) {
		t.Fatalf("expected ErrSeatLimit on Free org, got %v", err)
	}
	prev, err := db.LookupOrgInvite(ctx, inv.Token)
	if err != nil || prev.Invite.UsesCount != 0 || prev.SeatLimit != 1 {
		t.Fatalf("unexpected preview after blocked join: %+v err=%v", prev, err)
	}

	// Upgrade to Team (8 seats) so contributors can join.
	if err := db.SetPlan(ctx, ossOrg.ID, "team", "active", "cus_oss", "sub_oss"); err != nil {
		t.Fatal(err)
	}

	// Concurrent joins against max_uses=2: strictly 2 succeed and the rest fail with ErrInviteExhausted.
	var wg sync.WaitGroup
	var mu sync.Mutex
	succeeded := 0
	exhausted := 0
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			em := fmt.Sprintf("contrib%d@gmail.com", idx)
			_, _, aerr := db.AcceptOrgInvite(ctx, inv.Token, em, time.Now().UTC())
			mu.Lock()
			defer mu.Unlock()
			switch {
			case aerr == nil:
				succeeded++
			case errors.Is(aerr, ErrInviteExhausted):
				exhausted++
			default:
				t.Errorf("unexpected concurrent accept error for %s: %v", em, aerr)
			}
		}(i)
	}
	wg.Wait()
	if succeeded != 2 || exhausted != 4 {
		t.Fatalf("concurrent max_uses=2: succeeded=%d exhausted=%d, want 2 and 4", succeeded, exhausted)
	}

	// Create an admin invite with unlimited uses; an existing member accepting it
	// upgrades to admin without burning a use, and owner stays owner.
	adminInv, err := db.CreateOrgInvite(ctx, ownerP, "Maintainers", "admin", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Find one of the members who joined.
	members, err := db.ListOrgMembers(ctx, ossOrg.ID)
	if err != nil {
		t.Fatal(err)
	}
	var joinedMember string
	for _, m := range members {
		if m.Role == "member" {
			joinedMember = m.Email
			break
		}
	}
	if joinedMember == "" {
		t.Fatalf("expected at least one joined member, got %+v", members)
	}
	if _, already, err := db.AcceptOrgInvite(ctx, adminInv.Token, joinedMember, time.Now().UTC()); err != nil || !already {
		t.Fatalf("existing member admin upgrade = (%v, %v), want (true, nil)", already, err)
	}
	if role, ok := db.MemberRole(ctx, ossOrg.ID, joinedMember); !ok || role != "admin" {
		t.Fatalf("upgraded role = (%q, %v), want (admin, true)", role, ok)
	}
	// Owner accepting a member invite is never downgraded.
	if _, already, err := db.AcceptOrgInvite(ctx, adminInv.Token, "maintainer@outlook.com", time.Now().UTC()); err != nil || !already {
		t.Fatalf("owner accept = (%v, %v)", already, err)
	}
	if role, ok := db.MemberRole(ctx, ossOrg.ID, "maintainer@outlook.com"); !ok || role != "owner" {
		t.Fatalf("owner role mutated to (%q, %v)", role, ok)
	}

	// Expiration check using future timestamp.
	expInv, err := db.CreateOrgInvite(ctx, ownerP, "Short lived", "member", 0, &exp)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AcceptOrgInvite(ctx, expInv.Token, "late@gmail.com", exp.Add(time.Minute)); !errors.Is(err, ErrInviteExpired) {
		t.Fatalf("expected ErrInviteExpired, got %v", err)
	}

	// Revocation clears stored token and rejects joins.
	if err := db.RevokeOrgInvite(ctx, ownerP, adminInv.ID); err != nil {
		t.Fatalf("RevokeOrgInvite: %v", err)
	}
	if _, _, err := db.AcceptOrgInvite(ctx, adminInv.Token, "newbie@gmail.com", time.Now().UTC()); !errors.Is(err, ErrInviteRevoked) {
		t.Fatalf("expected ErrInviteRevoked, got %v", err)
	}
	listed, err := db.ListOrgInvites(ctx, ossOrg.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range listed {
		if item.ID == adminInv.ID && (item.Token != "" || !item.Revoked) {
			t.Fatalf("revoked invite should clear plaintext token: %+v", item)
		}
	}
}

func TestLeaveOrgRoleChangesAndOwnershipTransfer(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)

	ossOrg, err := db.CreateUserOrg(ctx, "founder@oss.dev", "Kernel OSS")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlan(ctx, ossOrg.ID, "team", "active", "cus_k", "sub_k"); err != nil {
		t.Fatal(err)
	}
	founderP := Principal{OrgID: ossOrg.ID, UserID: "founder@oss.dev", Email: "founder@oss.dev", Session: true}

	// Add alice and bob, put alice in a team + squad, and mint an API key + OAuth token for alice.
	if _, err := db.AddOrgMembers(ctx, founderP, "alice@gmail.com,bob@gmail.com", true); err != nil {
		t.Fatal(err)
	}
	team, err := db.CreateTeam(ctx, founderP, "Core")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddTeamMember(ctx, founderP, team.ID, "alice@gmail.com"); err != nil {
		t.Fatal(err)
	}
	sq, err := db.CreateSquad(ctx, founderP, team.ID, "Runtime")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddSquadMember(ctx, founderP, sq.ID, "alice@gmail.com"); err != nil {
		t.Fatal(err)
	}
	aliceP := Principal{OrgID: ossOrg.ID, UserID: "alice@gmail.com", Email: "alice@gmail.com", Session: true}
	aliceKey, _, err := db.CreateKey(ctx, aliceP, "alice-cli", []string{ScopeRead, ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	aliceOAuth, _, _, err := db.CreateOAuthTokenPairWithLabel(ctx, "", ossOrg.ID, "alice@gmail.com", "23step-cli", "laptop", "https://api.23step.com", []string{ScopeRead}, now)
	if err != nil {
		t.Fatal(err)
	}
	// Verify both credentials work before leaving.
	if _, err := db.ResolveKey(ctx, aliceKey); err != nil {
		t.Fatalf("ResolveKey before leave: %v", err)
	}
	if _, err := db.ResolveOAuthAccessToken(ctx, aliceOAuth, "https://api.23step.com", now); err != nil {
		t.Fatalf("ResolveOAuthAccessToken before leave: %v", err)
	}

	// Alice leaves Kernel OSS -> removed from org/teams/squads and keys/OAuth immediately stop working.
	if err := db.LeaveOrg(ctx, aliceP); err != nil {
		t.Fatalf("LeaveOrg(alice): %v", err)
	}
	if db.IsMember(ctx, ossOrg.ID, "alice@gmail.com") {
		t.Fatal("alice is still a member after leaving")
	}
	if _, err := db.ResolveKey(ctx, aliceKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("alice API key should stop working after leaving, got %v", err)
	}
	if _, err := db.ResolveOAuthAccessToken(ctx, aliceOAuth, "https://api.23step.com", now); err == nil {
		t.Fatal("alice OAuth token should be revoked after leaving")
	}
	teamsAfter, _ := db.ListTeams(ctx, ossOrg.ID)
	if len(teamsAfter) == 1 && len(teamsAfter[0].Members) != 0 {
		t.Fatalf("alice not cleaned from team: %+v", teamsAfter[0].Members)
	}

	// Owner cannot leave directly before transferring ownership.
	if err := db.LeaveOrg(ctx, founderP); !errors.Is(err, ErrOwnerRequired) {
		t.Fatalf("expected ErrOwnerRequired for owner LeaveOrg, got %v", err)
	}

	// Non-owner cannot promote roles or transfer ownership.
	bobP := Principal{OrgID: ossOrg.ID, UserID: "bob@gmail.com", Email: "bob@gmail.com", Session: true}
	if err := db.SetOrgMemberRole(ctx, bobP, "bob@gmail.com", "admin"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-owner SetOrgMemberRole = %v, want ErrForbidden", err)
	}
	if err := db.TransferOrgOwnership(ctx, bobP, "bob@gmail.com"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-owner TransferOrgOwnership = %v, want ErrForbidden", err)
	}

	// Owner promotes bob -> admin, then transfers ownership to bob, then founder leaves cleanly!
	if err := db.SetOrgMemberRole(ctx, founderP, "bob@gmail.com", "admin"); err != nil {
		t.Fatalf("SetOrgMemberRole: %v", err)
	}
	if role, _ := db.MemberRole(ctx, ossOrg.ID, "bob@gmail.com"); role != "admin" {
		t.Fatalf("bob role = %q, want admin", role)
	}
	if err := db.TransferOrgOwnership(ctx, founderP, "bob@gmail.com"); err != nil {
		t.Fatalf("TransferOrgOwnership: %v", err)
	}
	updatedOrg, err := db.Org(ctx, ossOrg.ID)
	if err != nil || updatedOrg.OwnerEmail != "bob@gmail.com" {
		t.Fatalf("updated org owner = %q (err=%v), want bob@gmail.com", updatedOrg.OwnerEmail, err)
	}
	if role, _ := db.MemberRole(ctx, ossOrg.ID, "founder@oss.dev"); role != "admin" {
		t.Fatalf("previous owner role = %q, want admin", role)
	}
	if err := db.LeaveOrg(ctx, founderP); err != nil {
		t.Fatalf("former owner LeaveOrg after transfer: %v", err)
	}
	if db.IsMember(ctx, ossOrg.ID, "founder@oss.dev") {
		t.Fatal("founder still a member after leaving")
	}
}
