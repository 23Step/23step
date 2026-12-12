package tenant

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func runSelfHostAndRelaySuite(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()

	if err := db.EnsureSeed(ctx, "seed@23step.local", nil); err != nil {
		t.Fatalf("EnsureSeed: %v", err)
	}

	// 1. Local auth CRUD & password verification.
	has, err := db.HasLocalUsers(ctx)
	if err != nil || has {
		t.Fatalf("HasLocalUsers initial = (%v, %v), want (false, nil)", has, err)
	}
	u, err := db.UpsertLocalUser(ctx, SeedOrgID, "admin@acme.internal", "Admin User", "super-secret-pass", "owner")
	if err != nil {
		t.Fatalf("UpsertLocalUser: %v", err)
	}
	if u.Email != "admin@acme.internal" || u.OrgID != SeedOrgID || u.Role != "owner" {
		t.Fatalf("unexpected local user: %+v", u)
	}
	has, err = db.HasLocalUsers(ctx)
	if err != nil || !has {
		t.Fatalf("HasLocalUsers after upsert = (%v, %v), want (true, nil)", has, err)
	}
	if _, err := db.VerifyLocalUser(ctx, "admin@acme.internal", "wrong-password"); !errors.Is(err, ErrInvalidLocalCreds) {
		t.Fatalf("VerifyLocalUser wrong pass = %v, want ErrInvalidLocalCreds", err)
	}
	verified, err := db.VerifyLocalUser(ctx, "ADMIN@ACME.INTERNAL", "super-secret-pass")
	if err != nil || verified.Email != "admin@acme.internal" {
		t.Fatalf("VerifyLocalUser valid = (%+v, %v)", verified, err)
	}
	pAdmin, err := db.PrincipalForEmail(ctx, "admin@acme.internal")
	if err != nil || pAdmin.OrgID != SeedOrgID {
		t.Fatalf("PrincipalForEmail local user = (%+v, %v)", pAdmin, err)
	}

	// 1b. CreateLocalUserIfAbsent prevents overwriting an existing password; UpdateLocalPassword rotates it.
	if _, err := db.CreateLocalUserIfAbsent(ctx, SeedOrgID, "admin@acme.internal", "Attacker", "hijack-pass-999", "member"); !errors.Is(err, ErrLocalUserExists) {
		t.Fatalf("CreateLocalUserIfAbsent existing user = %v, want ErrLocalUserExists", err)
	}
	if _, err := db.VerifyLocalUser(ctx, "admin@acme.internal", "super-secret-pass"); err != nil {
		t.Fatalf("existing user password should remain intact after conflict: %v", err)
	}
	u2, err := db.CreateLocalUserIfAbsent(ctx, SeedOrgID, "bob@acme.internal", "Bob Dev", "bob-initial-pass", "member")
	if err != nil || u2.Email != "bob@acme.internal" {
		t.Fatalf("CreateLocalUserIfAbsent bob = (%+v, %v)", u2, err)
	}
	if err := db.UpdateLocalPassword(ctx, "bob@acme.internal", "bob-rotated-pass"); err != nil {
		t.Fatalf("UpdateLocalPassword: %v", err)
	}
	if _, err := db.VerifyLocalUser(ctx, "bob@acme.internal", "bob-initial-pass"); !errors.Is(err, ErrInvalidLocalCreds) {
		t.Fatalf("old password should fail after UpdateLocalPassword, got %v", err)
	}
	if _, err := db.VerifyLocalUser(ctx, "bob@acme.internal", "bob-rotated-pass"); err != nil {
		t.Fatalf("new password should succeed after UpdateLocalPassword: %v", err)
	}
	if err := db.UpdateLocalPassword(ctx, "nobody@acme.internal", "some-new-pass"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateLocalPassword unknown = %v, want ErrNotFound", err)
	}

	// 1c. ClaimSeedOrgOwner transfers ownership away from placeholder admin@localhost.
	if err := db.EnsureSeed(ctx, "admin@localhost", nil); err != nil {
		t.Fatalf("EnsureSeed placeholder: %v", err)
	}
	_ = db.execOrg(ctx, SeedOrgID, `UPDATE orgs SET owner_email = 'admin@localhost' WHERE id = ?`, SeedOrgID)
	if err := db.ClaimSeedOrgOwner(ctx, "admin@acme.internal"); err != nil {
		t.Fatalf("ClaimSeedOrgOwner: %v", err)
	}
	claimedOrg, err := db.Org(ctx, SeedOrgID)
	if err != nil || claimedOrg.OwnerEmail != "admin@acme.internal" {
		t.Fatalf("after ClaimSeedOrgOwner org = (%+v, %v), want owner admin@acme.internal", claimedOrg, err)
	}
	if db.IsMember(ctx, SeedOrgID, "admin@localhost") {
		t.Fatalf("unused placeholder admin@localhost should be removed after ClaimSeedOrgOwner")
	}

	// 1d. SetSelfHost lifts Cloud Free seat/run/retention caps cleanly without mutating DB schema.
	db.SetSelfHost(true, false, 0)
	shOrg, err := db.Org(ctx, SeedOrgID)
	if err != nil {
		t.Fatalf("Org(selfhost): %v", err)
	}
	if !shOrg.Paid() || shOrg.EffectivePlanID() != "selfhost" || shOrg.PlanSeatLimit() != 0 || shOrg.PlanRunsLimit() != 0 {
		t.Fatalf("unexpected self-host org plan semantics: %+v", shOrg)
	}
	_, _, allowCustom, allowForever := shOrg.PlanRetentionLimits()
	if !allowCustom || !allowForever {
		t.Fatalf("expected self-host org to allow custom & forever retention")
	}
	db.SetSelfHost(false, false, 0)

	// 2. Self-host member auto-provisioning (OIDC / Auth Proxy).
	pProxy, err := db.EnsureSelfHostMember(ctx, "alice@acme.internal", SeedOrgID)
	if err != nil || pProxy.OrgID != SeedOrgID || pProxy.Email != "alice@acme.internal" {
		t.Fatalf("EnsureSelfHostMember = (%+v, %v)", pProxy, err)
	}

	// 3. Badge Relay CRUD, public lookup, base URL update, revocation, and cross-org RLS isolation.
	orgA, err := db.EnsureUserOrg(ctx, "free-a@example.com")
	if err != nil {
		t.Fatalf("EnsureUserOrg A: %v", err)
	}
	orgB, err := db.EnsureUserOrg(ctx, "free-b@example.com")
	if err != nil {
		t.Fatalf("EnsureUserOrg B: %v", err)
	}
	inst, plainKey, err := db.CreateRelayInstance(ctx, orgA, "Prod Corp", "https://23step.corp.example.com/")
	if err != nil {
		t.Fatalf("CreateRelayInstance: %v", err)
	}
	if inst.BaseURL != "https://23step.corp.example.com" || plainKey == "" {
		t.Fatalf("unexpected relay instance: %+v key=%q", inst, plainKey)
	}

	listA, err := db.ListRelayInstances(ctx, orgA)
	if err != nil || len(listA) != 1 {
		t.Fatalf("ListRelayInstances A = (%d, %v), want 1", len(listA), err)
	}
	listB, err := db.ListRelayInstances(ctx, orgB)
	if err != nil || len(listB) != 0 {
		t.Fatalf("ListRelayInstances B = (%d, %v), want 0 (RLS isolation)", len(listB), err)
	}

	resolved, err := db.ResolveRelayKey(ctx, plainKey)
	if err != nil || resolved.ID != inst.ID {
		t.Fatalf("ResolveRelayKey = (%+v, %v)", resolved, err)
	}

	badge, err := db.UpsertRelayBadge(ctx, resolved, RelayBadgeUpsert{
		Kind:            RelayKindLastLook,
		ExternalShareID: "lastlook_share_123",
		TargetPath:      "/c/lastlook_share_123",
		Status:          LastLookStatusReady,
		Verdict:         "Safe to merge",
		Score:           94,
		ScoreSet:        true,
		PrimaryCount:    1,
		SecondaryCount:  2,
	})
	if err != nil {
		t.Fatalf("UpsertRelayBadge: %v", err)
	}
	gotBadge, err := db.GetRelayBadge(ctx, badge.ID)
	if err != nil || gotBadge.BaseURL != "https://23step.corp.example.com" || gotBadge.Badge.Score != 94 {
		t.Fatalf("GetRelayBadge = (%+v, %v)", gotBadge, err)
	}

	// Cross-org update & revoke must fail closed.
	if _, err := db.UpdateRelayInstanceBaseURL(ctx, orgB, inst.ID, "https://evil.example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org UpdateRelayInstanceBaseURL = %v, want ErrNotFound", err)
	}
	if err := db.RevokeRelayInstance(ctx, orgB, inst.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org RevokeRelayInstance = %v, want ErrNotFound", err)
	}

	updated, err := db.UpdateRelayInstanceBaseURL(ctx, orgA, inst.ID, "https://new.corp.example.com")
	if err != nil || updated.BaseURL != "https://new.corp.example.com" {
		t.Fatalf("UpdateRelayInstanceBaseURL = (%+v, %v)", updated, err)
	}
	gotBadge, err = db.GetRelayBadge(ctx, badge.ID)
	if err != nil || gotBadge.BaseURL != "https://new.corp.example.com" {
		t.Fatalf("GetRelayBadge after base_url update = (%+v, %v)", gotBadge, err)
	}

	if err := db.RevokeRelayInstance(ctx, orgA, inst.ID); err != nil {
		t.Fatalf("RevokeRelayInstance: %v", err)
	}
	if _, err := db.ResolveRelayKey(ctx, plainKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ResolveRelayKey after revoke = %v, want ErrNotFound", err)
	}
	if _, err := db.GetRelayBadge(ctx, badge.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRelayBadge after revoke = %v, want ErrNotFound", err)
	}
}

func TestSQLiteSelfHostAuthAndRelay(t *testing.T) {
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "selfhost.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	runSelfHostAndRelaySuite(t, db)
}

func TestPostgresV58SelfHostAuthAndRelayRLS(t *testing.T) {
	db := openRuntime(t, "step23_v58")
	runSelfHostAndRelaySuite(t, db)
}
