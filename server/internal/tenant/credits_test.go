package tenant

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestExtraAICreditsBurnOrderRolloverIdempotencyAndAdminAdjust(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "extra_credits.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	p, err := db.EnsureUserOrg(ctx, "owner@extra.test")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

	// 1. Add 100 extra credits via Stripe session (idempotent on stripe_session_id).
	bal, applied, err := db.AddOrgExtraCredits(ctx, CreditPurchase{
		OrgID:           p.OrgID,
		PackID:          "credits_100",
		Credits:         100,
		AmountCents:     1500,
		Currency:        "usd",
		Source:          "stripe",
		StripeSessionID: "cs_test_idem_1",
		PurchasedBy:     "owner@extra.test",
		Note:            "Purchased 100 AI Credits",
	})
	if err != nil || !applied || bal != 100 {
		t.Fatalf("expected initial credit grant 100, got bal=%d applied=%v err=%v", bal, applied, err)
	}
	// Duplicate fulfillment with the same Stripe session ID must be a no-op.
	balDup, appliedDup, err := db.AddOrgExtraCredits(ctx, CreditPurchase{
		OrgID:           p.OrgID,
		PackID:          "credits_100",
		Credits:         100,
		AmountCents:     1500,
		Currency:        "usd",
		Source:          "stripe",
		StripeSessionID: "cs_test_idem_1",
		PurchasedBy:     "owner@extra.test",
	})
	if err != nil || appliedDup || balDup != 100 {
		t.Fatalf("expected duplicate stripe_session_id to be idempotent, got bal=%d applied=%v err=%v", balDup, appliedDup, err)
	}

	// 2. Monthly credits (Free = 20) burn first; extra credits stay untouched while monthly remains.
	if used, lim, over, err := db.RecordOrgAICreditUsage(ctx, p.OrgID, 19, now); err != nil || used != 19 || lim != 20 || over {
		t.Fatalf("expected 19/20 monthly burn, got used=%d lim=%d over=%v err=%v", used, lim, over, err)
	}
	org, err := db.Org(ctx, p.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	if org.EffectiveAICreditsUsed(now) != 19 || org.ExtraAICredits() != 100 || org.TotalAICreditsRemaining(now) != 101 {
		t.Fatalf("expected 19 used, 100 extra, 101 total remaining, got %+v", org)
	}

	// 3. Aegis (2 credits) is NOT exhausted at 19/20 monthly because 100 extra credits cover overflow!
	if ex, used, lim, cost, err := db.CheckOrgAICredits(ctx, p.OrgID, PluginAegis, now); err != nil || ex || used != 19 || lim != 20 || cost != 2 {
		t.Fatalf("expected Aegis allowed with extra credits, got ex=%v used=%d lim=%d cost=%d err=%v", ex, used, lim, cost, err)
	}
	// Debiting 2 consumes the final 1 monthly credit (20/20) + 1 extra credit (99 left).
	if used, lim, over, err := db.RecordOrgAICreditUsage(ctx, p.OrgID, 2, now); err != nil || used != 20 || lim != 20 || over {
		t.Fatalf("expected 20/20 monthly + 1 extra burn with overage=false, got used=%d lim=%d over=%v err=%v", used, lim, over, err)
	}
	org, _ = db.Org(ctx, p.OrgID)
	if org.EffectiveAICreditsUsed(now) != 20 || org.ExtraAICredits() != 99 || org.TotalAICreditsRemaining(now) != 99 {
		t.Fatalf("expected 20 monthly used and 99 extra remaining, got used=%d extra=%d total=%d", org.EffectiveAICreditsUsed(now), org.ExtraAICredits(), org.TotalAICreditsRemaining(now))
	}

	// 4. Further usage burns purely from extra credits while monthly stays capped at 20/20.
	if used, lim, over, err := db.RecordOrgAICreditUsage(ctx, p.OrgID, 4, now); err != nil || used != 20 || lim != 20 || over {
		t.Fatalf("expected pure extra credit burn, got used=%d lim=%d over=%v err=%v", used, lim, over, err)
	}
	org, _ = db.Org(ctx, p.OrgID)
	if org.ExtraAICredits() != 95 || org.EffectiveAICreditsUsed(now) != 20 {
		t.Fatalf("expected 95 extra left, got extra=%d used=%d", org.ExtraAICredits(), org.EffectiveAICreditsUsed(now))
	}

	// 5. Next calendar month resets monthly usage to 0/20 while extra credits roll over intact (95)!
	nextMonth := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	if org.EffectiveAICreditsUsed(nextMonth) != 0 || org.MonthlyAICreditsRemaining(nextMonth) != 20 || org.TotalAICreditsRemaining(nextMonth) != 115 {
		t.Fatalf("expected next-month rollover 20 monthly + 95 extra = 115, got used=%d monthly=%d total=%d",
			org.EffectiveAICreditsUsed(nextMonth), org.MonthlyAICreditsRemaining(nextMonth), org.TotalAICreditsRemaining(nextMonth))
	}
	// Burning 5 credits in December consumes monthly first (5/20), leaving extra untouched at 95.
	if used, _, over, err := db.RecordOrgAICreditUsage(ctx, p.OrgID, 5, nextMonth); err != nil || used != 5 || over {
		t.Fatalf("expected December monthly burn 5/20, got used=%d over=%v err=%v", used, over, err)
	}
	org, _ = db.Org(ctx, p.OrgID)
	if org.ExtraAICredits() != 95 || org.TotalAICreditsRemaining(nextMonth) != 110 {
		t.Fatalf("expected extra credits untouched at 95 in next month, got extra=%d total=%d", org.ExtraAICredits(), org.TotalAICreditsRemaining(nextMonth))
	}

	// 6. Admin adjustment: deduct 200 clamps cleanly to 0, then grant +30.
	balAfterDeduct, err := db.AdminAdjustOrgExtraCredits(ctx, "konrad@23step.com", p.OrgID, -200, "Refund adjustment")
	if err != nil || balAfterDeduct != 0 {
		t.Fatalf("expected negative adjustment clamped to 0, got bal=%d err=%v", balAfterDeduct, err)
	}
	balAfterGrant, err := db.AdminAdjustOrgExtraCredits(ctx, "konrad@23step.com", p.OrgID, 30, "Support comp")
	if err != nil || balAfterGrant != 30 {
		t.Fatalf("expected +30 admin grant -> 30, got bal=%d err=%v", balAfterGrant, err)
	}

	// 7. Purchase history lists all 3 ledger entries (newest first).
	history, err := db.ListOrgCreditPurchases(ctx, p.OrgID, 10)
	if err != nil || len(history) != 3 {
		t.Fatalf("expected 3 credit purchase/adjustment rows, got %d err=%v", len(history), err)
	}
	if history[0].Credits != 30 || history[0].Source != "admin" || history[2].StripeSessionID != "cs_test_idem_1" {
		t.Fatalf("unexpected history ordering: %+v", history)
	}
}
