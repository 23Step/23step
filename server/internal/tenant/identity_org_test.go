package tenant

import (
	"context"
	"errors"
	"testing"
)

func TestGoogleHDAutomaticOrgsEnableAllIndividualTogglesAndMultiIdP(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	// 1. First Google Workspace user from acme.com creates a domain org needing onboarding.
	alice, created, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("alice@acme.com", "acme.com"))
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("expected new org for first acme.com Workspace login")
	}
	org, err := db.Org(ctx, alice.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	if org.PrimaryDomain != "acme.com" || org.AutoEnableDomain || org.OnboardingCompleted {
		t.Fatalf("unexpected initial domain org state: %+v", org)
	}

	// Cannot disable org owner.
	if err := db.SetOrgMemberEnabled(ctx, alice, "alice@acme.com", false); !errors.Is(err, ErrOwnerRequired) {
		t.Fatalf("expected ErrOwnerRequired disabling owner, got %v", err)
	}

	// 2. Second Google Workspace user (bob@acme.com) signs in while "All" is off -> held pending (disabled).
	_, bobCreated, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("bob@acme.com", "acme.com"))
	var disErr *DisabledMemberError
	if !errors.As(err, &disErr) || !errors.Is(err, ErrMemberDisabled) || bobCreated {
		t.Fatalf("expected DisabledMemberError for bob while auto_enable_domain=0, got created=%v err=%v", bobCreated, err)
	}
	if disErr.OrgID != alice.OrgID || disErr.OwnerEmail != "alice@acme.com" {
		t.Fatalf("unexpected disabled error metadata: %+v", disErr)
	}
	if db.IsMember(ctx, alice.OrgID, "bob@acme.com") {
		t.Fatal("disabled member must not pass IsMember")
	}
	if _, err := db.PrincipalForEmail(ctx, "bob@acme.com"); !errors.Is(err, ErrMemberDisabled) {
		t.Fatalf("PrincipalForEmail for disabled bob = %v, want ErrMemberDisabled", err)
	}

	// Bob appears in ListOrgMembers as Enabled=false so Alice can toggle him On.
	members, err := db.ListOrgMembers(ctx, alice.OrgID)
	if err != nil || len(members) != 2 {
		t.Fatalf("ListOrgMembers = %+v, err=%v", members, err)
	}
	if !members[0].Enabled || members[1].Email != "bob@acme.com" || members[1].Enabled {
		t.Fatalf("unexpected member states: %+v", members)
	}

	// 3. On Free/Pro (1 seat), enabling a second member or "All" is rejected by ErrSeatLimit.
	if err := db.SetOrgMemberEnabled(ctx, alice, "bob@acme.com", true); !errors.Is(err, ErrSeatLimit) {
		t.Fatalf("expected ErrSeatLimit enabling 2nd seat on free plan, got %v", err)
	}
	if err := db.SetAllOrgMembersEnabled(ctx, alice, true); !errors.Is(err, ErrSeatLimit) {
		t.Fatalf("expected ErrSeatLimit for SetAllOrgMembersEnabled on free plan, got %v", err)
	}

	// Upgrade acme.com to Team (up to 8 seats) -> Alice can toggle Bob ON individually and mint/use API keys.
	if err := db.SetPlan(ctx, alice.OrgID, "team", "active", "cus_acme", "sub_acme"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetOrgMemberEnabled(ctx, alice, "bob@acme.com", true); err != nil {
		t.Fatal(err)
	}
	bobP, err := db.PrincipalForEmail(ctx, "bob@acme.com")
	if err != nil || bobP.OrgID != alice.OrgID {
		t.Fatalf("PrincipalForEmail after enabling bob: %+v %v", bobP, err)
	}
	bobKey, _, err := db.CreateKey(ctx, bobP, "bob-cli", []string{ScopeRead, ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveKey(ctx, bobKey); err != nil {
		t.Fatalf("ResolveKey while bob enabled: %v", err)
	}

	// 4. Alice enables "All" (SetAllOrgMembersEnabled true) -> auto-enables new @acme.com logins (carol@acme.com).
	if err := db.SetAllOrgMembersEnabled(ctx, alice, true); err != nil {
		t.Fatal(err)
	}
	carolP, carolCreated, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("carol@acme.com", "acme.com"))
	if err != nil || carolCreated || carolP.OrgID != alice.OrgID {
		t.Fatalf("carol auto-enabled login = %+v created=%v err=%v", carolP, carolCreated, err)
	}

	// 5. Even with "All" enabled, turning Bob OFF individually keeps Bob blocked (and blocks Bob's API key).
	if err := db.SetOrgMemberEnabled(ctx, alice, "bob@acme.com", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("bob@acme.com", "acme.com")); !errors.Is(err, ErrMemberDisabled) {
		t.Fatalf("individually disabled bob should remain disabled on re-login even when auto_enable_domain=1: %v", err)
	}
	if _, err := db.ResolveKey(ctx, bobKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled member API key should not resolve: %v", err)
	}

	// 6. Consumer Gmail accounts never group together, even if a bogus hd="gmail.com" is passed.
	g1, g1New, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("dev1@gmail.com", "gmail.com"))
	if err != nil || !g1New {
		t.Fatalf("gmail 1: %v", err)
	}
	g2, g2New, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("dev2@gmail.com", ""))
	if err != nil || !g2New {
		t.Fatalf("gmail 2: %v", err)
	}
	if g1.OrgID == g2.OrgID {
		t.Fatalf("consumer gmail accounts must never share an automatic org: %s", g1.OrgID)
	}

	// 7. Microsoft Entra ID (tid) and Okta (issuer) link cleanly to the same acme.com org via verified domain,
	// while Microsoft's consumer tenant stays personal.
	msP, msNew, err := db.EnsureIdentityOrg(ctx, MicrosoftIdentityLogin("dave@acme.com", "72f988bf-86f1-41af-91ab-2d7cd011db47", "acme.com"))
	if err != nil || msNew || msP.OrgID != alice.OrgID {
		t.Fatalf("Microsoft Entra login on acme.com should join existing acme org: %+v new=%v err=%v", msP, msNew, err)
	}
	oktaP, oktaNew, err := db.EnsureIdentityOrg(ctx, OktaIdentityLogin("erin@acme.com", "https://acme.okta.com", "acme.com"))
	if err != nil || oktaNew || oktaP.OrgID != alice.OrgID {
		t.Fatalf("Okta login on acme.com should join existing acme org: %+v new=%v err=%v", oktaP, oktaNew, err)
	}
	identities, err := db.ListOrgIdentities(ctx, alice.OrgID)
	if err != nil || len(identities) != 4 {
		t.Fatalf("expected 4 bound identities (google_hd, microsoft_tid, okta_org, verified_domain), got %+v err=%v", identities, err)
	}

	msConsumer, msConsNew, err := db.EnsureIdentityOrg(ctx, MicrosoftIdentityLogin("solo@outlook.com", MicrosoftConsumerTenantID, "outlook.com"))
	if err != nil || !msConsNew || msConsumer.OrgID == alice.OrgID {
		t.Fatalf("Microsoft consumer tenant must create personal org: %+v new=%v err=%v", msConsumer, msConsNew, err)
	}

	// 8. Team plan enforces the 8-seat cap on auto-enabled logins and AddOrgMembers; downgrading to Pro trims enabled seats to 1.
	if _, err := db.AddOrgMembers(ctx, alice, "f1@acme.com, f2@acme.com, f3@acme.com, f4@acme.com", true); err != nil {
		t.Fatalf("filling seats up to 8 on Team plan: %v", err)
	}
	if _, err := db.AddOrgMembers(ctx, alice, "f5@acme.com", true); !errors.Is(err, ErrSeatLimit) {
		t.Fatalf("expected ErrSeatLimit for 9th seat on Team plan, got %v", err)
	}
	if _, _, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("ninth@acme.com", "acme.com")); !errors.Is(err, ErrMemberDisabled) {
		t.Fatalf("expected 9th domain login to be held disabled when Team 8-seat cap is full, got %v", err)
	}
	if err := db.SetPlan(ctx, alice.OrgID, "pro", "active", "cus_acme", "sub_acme"); err != nil {
		t.Fatal(err)
	}
	afterDowngrade, err := db.ListOrgMembers(ctx, alice.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	enabledAfterDowngrade := 0
	for _, m := range afterDowngrade {
		if m.Enabled {
			enabledAfterDowngrade++
		}
	}
	if enabledAfterDowngrade != 1 {
		t.Fatalf("expected Pro downgrade to trim enabled seats to 1, got %d", enabledAfterDowngrade)
	}
}
