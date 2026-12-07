package tenant

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestAdminEnterpriseConfigLimitsSeatTrimAndCredits(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "enterprise_cfg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	owner, err := db.EnsureUserOrg(ctx, "ceo@entcorp.io")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Default Enterprise (no custom limits configured) is unlimited across seats, runs, and credits.
	if err := db.SetPlan(ctx, owner.OrgID, "enterprise", "active", "cus_ent_1", "sub_ent_1"); err != nil {
		t.Fatal(err)
	}
	org, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	if org.PlanSeatLimit() != 0 || org.PlanRunsLimit() != 0 || org.PlanAICreditLimit() != 0 {
		t.Fatalf("expected default Enterprise limits 0/0/0 (unlimited), got seats=%d runs=%d credits=%d",
			org.PlanSeatLimit(), org.PlanRunsLimit(), org.PlanAICreditLimit())
	}

	// 2. Configure custom Enterprise limits: 3 seats, 25 runs/31d, 12 monthly AI credits.
	updated, err := db.AdminSetEnterpriseConfig(ctx, "konrad@23step.com", owner.OrgID, EnterpriseConfig{
		Seats:        3,
		RunsPerMonth: 25,
		AICredits:    12,
	}, "active", true)
	if err != nil {
		t.Fatalf("AdminSetEnterpriseConfig: %v", err)
	}
	if updated.Plan != "enterprise" || updated.PlanStatus != "active" ||
		updated.PlanSeatLimit() != 3 || updated.PlanRunsLimit() != 25 || updated.PlanAICreditLimit() != 12 {
		t.Fatalf("unexpected custom Enterprise limits: %+v", updated)
	}

	// 3. Seat enforcement respects custom Enterprise seat cap (3 total including owner).
	if _, err := db.AddOrgMembers(ctx, owner, "dev1@entcorp.io, dev2@entcorp.io", true); err != nil {
		t.Fatalf("expected adding 2 members up to 3 seats to succeed, got %v", err)
	}
	if _, err := db.AddOrgMembers(ctx, owner, "dev3@entcorp.io", true); !errors.Is(err, ErrSeatLimit) {
		t.Fatalf("expected ErrSeatLimit for 4th seat on 3-seat Enterprise org, got %v", err)
	}

	// Lowering Enterprise seat cap from 3 -> 2 trims excess enabled non-owner members down to 2.
	if _, err := db.AdminSetEnterpriseConfig(ctx, "konrad@23step.com", owner.OrgID, EnterpriseConfig{
		Seats:        2,
		RunsPerMonth: 25,
		AICredits:    12,
	}, "active", true); err != nil {
		t.Fatalf("lowering enterprise seats: %v", err)
	}
	members, err := db.ListOrgMembers(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	enabledCount := 0
	for _, m := range members {
		if m.Enabled || m.Role == "owner" {
			enabledCount++
		}
	}
	if enabledCount != 2 {
		t.Fatalf("expected seat trim to 2 enabled members, got %d (%+v)", enabledCount, members)
	}

	// 4. Monthly AI credits enforcement uses the custom Enterprise cap (12) + extra credits overflow.
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	if used, lim, over, err := db.RecordOrgAICreditUsage(ctx, owner.OrgID, 11, now); err != nil || used != 11 || lim != 12 || over {
		t.Fatalf("expected 11/12 Enterprise credit usage, got used=%d lim=%d over=%v err=%v", used, lim, over, err)
	}
	if ex, used, lim, cost, err := db.CheckOrgAICredits(ctx, owner.OrgID, PluginLastLook, now); err != nil || ex || used != 11 || lim != 12 || cost != 1 {
		t.Fatalf("expected 1-credit LastLook allowed at 11/12, got ex=%v used=%d lim=%d cost=%d err=%v", ex, used, lim, cost, err)
	}
	if ex, used, lim, cost, err := db.CheckOrgAICredits(ctx, owner.OrgID, PluginAegis, now); err != nil || !ex || used != 11 || lim != 12 || cost != 2 {
		t.Fatalf("expected 2-credit Aegis exhausted at 11/12, got ex=%v used=%d lim=%d cost=%d err=%v", ex, used, lim, cost, err)
	}

	// Extra credits cover overflow beyond custom Enterprise monthly limit.
	if _, _, err := db.AddOrgExtraCredits(ctx, CreditPurchase{
		OrgID:       owner.OrgID,
		PackID:      "credits_100",
		Credits:     10,
		Source:      "admin",
		PurchasedBy: "konrad@23step.com",
	}); err != nil {
		t.Fatal(err)
	}
	if used, lim, over, err := db.RecordOrgAICreditUsage(ctx, owner.OrgID, 2, now); err != nil || used != 12 || lim != 12 || over {
		t.Fatalf("expected 12/12 monthly + 1 extra burn, got used=%d lim=%d over=%v err=%v", used, lim, over, err)
	}
	org, _ = db.Org(ctx, owner.OrgID)
	if org.ExtraAICredits() != 9 {
		t.Fatalf("expected 9 extra credits remaining, got %d", org.ExtraAICredits())
	}

	// 5. Downgrading off Enterprise uses standard tier limits; switching back restores stored Enterprise limits.
	if err := db.SetPlan(ctx, owner.OrgID, "team", "active", "cus_ent_1", "sub_ent_1"); err != nil {
		t.Fatal(err)
	}
	teamOrg, _ := db.Org(ctx, owner.OrgID)
	if teamOrg.PlanSeatLimit() != 8 || teamOrg.PlanRunsLimit() != 15000 || teamOrg.PlanAICreditLimit() != 600 {
		t.Fatalf("expected Team limits 8/15000/600 when off Enterprise, got %d/%d/%d",
			teamOrg.PlanSeatLimit(), teamOrg.PlanRunsLimit(), teamOrg.PlanAICreditLimit())
	}

	// 6. Resetting custom Enterprise limits back to 0 restores unlimited seats, runs, and credits.
	unlimOrg, err := db.AdminSetEnterpriseConfig(ctx, "konrad@23step.com", owner.OrgID, EnterpriseConfig{
		Seats:        0,
		RunsPerMonth: 0,
		AICredits:    0,
	}, "active", true)
	if err != nil {
		t.Fatal(err)
	}
	if unlimOrg.PlanSeatLimit() != 0 || unlimOrg.PlanRunsLimit() != 0 || unlimOrg.PlanAICreditLimit() != 0 {
		t.Fatalf("expected unlimited 0/0/0 after reset, got %d/%d/%d",
			unlimOrg.PlanSeatLimit(), unlimOrg.PlanRunsLimit(), unlimOrg.PlanAICreditLimit())
	}
	if ex, _, lim, _, err := db.CheckOrgAICredits(ctx, owner.OrgID, PluginAegis, now); err != nil || ex || lim != 0 {
		t.Fatalf("expected unlimited Enterprise credits after reset, got ex=%v lim=%d err=%v", ex, lim, err)
	}

	// 7. Bounds validation rejects negative and out-of-range values.
	for _, bad := range []EnterpriseConfig{
		{Seats: -1},
		{RunsPerMonth: -5},
		{AICredits: -10},
		{Seats: EnterpriseMaxSeats + 1},
		{RunsPerMonth: EnterpriseMaxRunsPerMonth + 1},
		{AICredits: EnterpriseMaxAICredits + 1},
	} {
		if _, err := db.AdminSetEnterpriseConfig(ctx, "konrad@23step.com", owner.OrgID, bad, "active", true); err == nil {
			t.Fatalf("expected validation error for %+v", bad)
		}
	}

	// 8. AdminListOrgs returns the Enterprise fields and enabled member counts.
	list, err := db.AdminListOrgs(ctx, AdminOrgFilter{Query: "entcorp.io", Limit: 10})
	if err != nil || len(list) != 1 || list[0].EnabledMembers != 2 || list[0].MemberCount != 3 {
		t.Fatalf("unexpected AdminListOrgs summary: %+v err=%v", list, err)
	}
}
