package tenant

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRetentionBoundaryGraceAndPlan(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	org, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	days, forever, grace := org.EffectiveDays(time.Now())
	if org.Paid() || days != FreeRetentionDays || forever || grace {
		t.Fatalf("new free org days %d forever %v grace %v paid %v", days, forever, grace, org.Paid())
	}

	now := time.Now().UTC()
	exactAt := now.Add(-time.Duration(FreeRetentionDays) * 24 * time.Hour)
	olderAt := exactAt.Add(-time.Second)
	exactID := "11111111-1111-4111-8111-111111111111"
	olderID := "22222222-2222-4222-8222-222222222222"
	if err := db.InsertRun(ctx, owner, RunMeta{ID: exactID, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: exactAt.Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{ID: olderID, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: olderAt.Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	cutoff := CutoffUnixNano(FreeRetentionDays, now)
	n, err := db.CountOlderThan(ctx, owner.OrgID, cutoff)
	if err != nil || n != 1 {
		t.Fatalf("boundary count %d %v", n, err)
	}
	older, err := db.GetRun(ctx, owner, olderID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteExpired(ctx, older, cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetRun(ctx, owner, olderID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("older run remained %v", err)
	}
	if _, err := db.GetRun(ctx, owner, exactID); err != nil {
		t.Fatalf("exact boundary was deleted: %v", err)
	}
	if err := db.DeleteExpired(ctx, older, cutoff); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete %v", err)
	}
	who, _, _, err := db.LastAudit(ctx, owner.OrgID, "delete_step", olderID)
	if err != nil || who != "retention" {
		t.Fatalf("audit %q %v", who, err)
	}

	if err := db.SetPlan(ctx, owner.OrgID, "team", "active", "cus", "sub"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRetention(ctx, owner, intPtr(365)); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRetention(ctx, owner, intPtr(366)); !errors.Is(err, ErrRetention) {
		t.Fatalf("expected ErrRetention for 366d on team plan, got %v", err)
	}
	if err := db.SetRetention(ctx, owner, nil); !errors.Is(err, ErrRetention) {
		t.Fatalf("expected ErrRetention for forever on team plan, got %v", err)
	}
	if err := db.SetPlan(ctx, owner.OrgID, "free", "canceled", "cus", "sub"); err != nil {
		t.Fatal(err)
	}
	down, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	days, forever, grace = down.EffectiveDays(time.Now())
	if !grace || days != FreeRetentionDays || forever || down.DowngradedAt == "" {
		t.Fatalf("downgrade grace days %d forever %v grace %v at %q", days, forever, grace, down.DowngradedAt)
	}
	label, _, _, ok := down.StepExpiry(exactAt.Format(time.RFC3339Nano), time.Now())
	if !ok || label == "Expired" {
		t.Fatalf("grace label %q ok %v", label, ok)
	}

	past := time.Now().UTC().Add(-8 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := db.sql.ExecContext(ctx, `UPDATE orgs SET retention_downgraded_at = ? WHERE id = ?`, past, owner.OrgID); err != nil {
		t.Fatal(err)
	}
	elapsed, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	if _, waiting := elapsed.GraceEnd(time.Now()); waiting {
		t.Fatal("grace should have ended")
	}
	ancientID := "33333333-3333-4333-8333-333333333333"
	ancientAt := time.Now().UTC().Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	if err := db.InsertRun(ctx, owner, RunMeta{ID: ancientID, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: ancientAt}); err != nil {
		t.Fatal(err)
	}
	ancient, err := db.GetRun(ctx, owner, ancientID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteExpired(ctx, ancient, CutoffUnixNano(FreeRetentionDays, time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetRun(ctx, owner, ancientID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ancient run remained %v", err)
	}

	// Upgrading to Pro clamps previously saved 365d org retention to Pro's 180d upper limit;
	// upgrading to Team restores the full 365d setting.
	if err := db.SetPlan(ctx, owner.OrgID, "pro", "active", "cus", "sub"); err != nil {
		t.Fatal(err)
	}
	onPro, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	if proDays, proForever, _ := onPro.EffectiveDays(time.Now()); proDays != 180 || proForever {
		t.Fatalf("expected Pro plan to clamp effective retention to 180d, got days=%d forever=%v", proDays, proForever)
	}
	if err := db.SetPlan(ctx, owner.OrgID, "team", "active", "cus", "sub"); err != nil {
		t.Fatal(err)
	}
	back, err := db.Org(ctx, owner.OrgID)
	if err != nil || !back.Paid() || back.DowngradedAt != "" || back.RetentionDays == nil || *back.RetentionDays != 365 {
		t.Fatalf("upgrade restored %+v %v", back, err)
	}

	other, err := db.EnsureUserOrg(ctx, "ada-retain@example.com")
	if err != nil {
		t.Fatal(err)
	}
	otherID := "44444444-4444-4444-8444-444444444444"
	if err := db.InsertRun(ctx, other, RunMeta{ID: otherID, OwnerEmail: other.Email, Visibility: "private", CreatedAt: ancientAt}); err != nil {
		t.Fatal(err)
	}
	if n, err := db.CountOlderThan(ctx, other.OrgID, CutoffUnixNano(7, time.Now())); err != nil || n != 1 {
		t.Fatalf("other org count %d %v", n, err)
	}
	if _, err := db.GetRun(ctx, owner, exactID); err != nil {
		t.Fatalf("owner boundary step missing: %v", err)
	}
}

func TestPerStepRetentionOverrides(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlan(ctx, owner.OrgID, "enterprise", "active", "", ""); err != nil {
		t.Fatal(err)
	}
	// Enterprise supports 365+ day retention (e.g. 730 days) and forever.
	if err := db.SetRetention(ctx, owner, intPtr(730)); err != nil {
		t.Fatalf("expected Enterprise to allow 730d retention, got %v", err)
	}
	if err := db.SetRetention(ctx, owner, intPtr(30)); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	fortyDaysAgo := now.Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	tenDaysAgo := now.Add(-10 * 24 * time.Hour).Format(time.RFC3339Nano)

	runDefault := "a1111111-1111-4111-8111-111111111111"
	runForever := "a2222222-2222-4222-8222-222222222222"
	runLong := "a3333333-3333-4333-8333-333333333333"
	runShort := "a4444444-4444-4444-8444-444444444444"
	for id, created := range map[string]string{
		runDefault: fortyDaysAgo,
		runForever: fortyDaysAgo,
		runLong:    fortyDaysAgo,
		runShort:   tenDaysAgo,
	} {
		if err := db.InsertRun(ctx, owner, RunMeta{ID: id, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := db.SetStepRetention(ctx, owner, runForever, "forever", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetStepRetention(ctx, owner, runLong, "days", intPtr(730)); err != nil {
		t.Fatalf("expected Enterprise to allow 730d step retention, got %v", err)
	}
	if _, err := db.SetStepRetention(ctx, owner, runLong, "days", intPtr(240)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetStepRetention(ctx, owner, runShort, "days", intPtr(7)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetStepRetention(ctx, owner, runShort, "days", intPtr(0)); !errors.Is(err, ErrRetention) {
		t.Fatalf("expected ErrRetention for 0 days, got %v", err)
	}
	if _, err := db.SetStepRetention(ctx, owner, runShort, "days", intPtr(RetentionMaxEnterprise+1)); !errors.Is(err, ErrRetention) {
		t.Fatalf("expected ErrRetention above enterprise max, got %v", err)
	}

	org, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}

	gotForever, err := db.GetRun(ctx, owner, runForever)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := org.RunExpiry(gotForever, now); ok {
		t.Fatal("forever run should not report an expiry deadline")
	}

	gotLong, err := db.GetRun(ctx, owner, runLong)
	if err != nil {
		t.Fatal(err)
	}
	label, _, inDays, ok := org.RunExpiry(gotLong, now)
	if !ok || inDays < 199 || inDays > 200 {
		t.Fatalf("240d run at 40d got label=%q inDays=%d ok=%v", label, inDays, ok)
	}

	// Only runDefault (40d > 30d) and runShort (10d > 7d) should be due.
	impact, err := db.CountOrgRetentionImpact(ctx, org, intPtr(30), now)
	if err != nil || impact != 2 {
		t.Fatalf("expected impact 2, got %d err=%v", impact, err)
	}
	expired, err := db.ListExpiredRuns(ctx, org, now, 50)
	if err != nil || len(expired) != 2 {
		t.Fatalf("expected 2 expired runs, got %d err=%v", len(expired), err)
	}
	for _, r := range expired {
		if err := db.DeleteExpiredForOrg(ctx, org, r, now); err != nil {
			t.Fatalf("delete expired %s: %v", r.ID, err)
		}
	}
	if _, err := db.GetRun(ctx, owner, runForever); err != nil {
		t.Fatalf("forever run deleted: %v", err)
	}
	if _, err := db.GetRun(ctx, owner, runLong); err != nil {
		t.Fatalf("90d run deleted: %v", err)
	}

	// Downgrade to Pro clamps per-step 240d & forever overrides to 180d; upgrading to Team restores 240d.
	if err := db.SetPlan(ctx, owner.OrgID, "pro", "active", "cus", "sub"); err != nil {
		t.Fatal(err)
	}
	proOrg, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	if mode, d := proOrg.StepRetentionMode(gotLong); mode != "days" || d == nil || *d != 180 {
		t.Fatalf("expected Pro plan to clamp 240d step retention to 180d, got mode=%q days=%v", mode, d)
	}
	if _, err := db.SetStepRetention(ctx, owner, runLong, "days", intPtr(181)); !errors.Is(err, ErrRetention) {
		t.Fatalf("expected ErrRetention for 181d on Pro plan, got %v", err)
	}
	if _, err := db.SetStepRetention(ctx, owner, runLong, "forever", nil); !errors.Is(err, ErrRetention) {
		t.Fatalf("expected ErrRetention for forever on Pro plan, got %v", err)
	}

	// Downgrade to Free hides per-step override; re-upgrading to Team restores 240d.
	if err := db.SetPlan(ctx, owner.OrgID, "free", "canceled", "", ""); err != nil {
		t.Fatal(err)
	}
	freeOrg, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	if mode, _ := freeOrg.StepRetentionMode(gotLong); mode != "default" {
		t.Fatalf("expected default mode on free org, got %q", mode)
	}
	if err := db.SetPlan(ctx, owner.OrgID, "team", "active", "cus", "sub"); err != nil {
		t.Fatal(err)
	}
	repaidOrg, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	mode, d := repaidOrg.StepRetentionMode(gotLong)
	if mode != "days" || d == nil || *d != 240 {
		t.Fatalf("expected restored 240d mode after upgrade, got mode=%q days=%v", mode, d)
	}
}

func TestDecoupledMediaRetention(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	// Verify tier media retention windows: 14d Free, 30d Pro, 90d Team, 365d/forever Enterprise.
	freeOrg, err := db.Org(ctx, owner.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	if md, forever, grace := freeOrg.EffectiveMediaDays(now); md != 14 || forever || grace {
		t.Fatalf("free media retention = (%d, %v, %v), want (14, false, false)", md, forever, grace)
	}
	// 20-day-old run on Free: past 14d media window, still within 30d text window.
	twentyDaysAgo := now.Add(-20 * 24 * time.Hour).Format(time.RFC3339Nano)
	fiveDaysAgo := now.Add(-5 * 24 * time.Hour).Format(time.RFC3339Nano)
	mediaDueID := "b1111111-1111-4111-8111-111111111111"
	freshID := "b2222222-2222-4222-8222-222222222222"
	if err := db.InsertRun(ctx, owner, RunMeta{ID: mediaDueID, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: twentyDaysAgo}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{ID: freshID, OwnerEmail: owner.Email, Visibility: "private", CreatedAt: fiveDaysAgo}); err != nil {
		t.Fatal(err)
	}
	// Seed frame_meta for both runs so ListMediaExpiredRuns detects media even before summary_synced populates frame_count.
	for _, rid := range []string{mediaDueID, freshID} {
		if _, err := db.sql.ExecContext(ctx, `INSERT INTO frame_meta (run_id, org_id, seq, app, url, window_title) VALUES (?, ?, 1, 'Chrome', 'https://example.com', 'Demo')`, rid, owner.OrgID); err != nil {
			t.Fatal(err)
		}
	}
	dueMedia, err := db.ListMediaExpiredRuns(ctx, freeOrg, now, 50)
	if err != nil || len(dueMedia) != 1 || dueMedia[0].ID != mediaDueID {
		t.Fatalf("ListMediaExpiredRuns = %+v err=%v", dueMedia, err)
	}
	dueText, err := db.ListExpiredRuns(ctx, freeOrg, now, 50)
	if err != nil || len(dueText) != 0 {
		t.Fatalf("expected 0 text-expired runs at 20d on Free, got %d err=%v", len(dueText), err)
	}
	if err := db.MarkRunMediaPurged(ctx, freeOrg.ID, mediaDueID, now); err != nil {
		t.Fatalf("MarkRunMediaPurged: %v", err)
	}
	dueMediaAfter, err := db.ListMediaExpiredRuns(ctx, freeOrg, now, 50)
	if err != nil || len(dueMediaAfter) != 0 {
		t.Fatalf("expected 0 media-expired runs after marking purged, got %d err=%v", len(dueMediaAfter), err)
	}
	gotRun, err := db.GetRun(ctx, owner, mediaDueID)
	if err != nil || gotRun.MediaPurgedAt == "" {
		t.Fatalf("expected run text row preserved with MediaPurgedAt set, got %+v err=%v", gotRun, err)
	}

	// Verify Pro (30d) and Team (90d) media caps.
	if err := db.SetPlan(ctx, owner.OrgID, "pro", "active", "cus", "sub"); err != nil {
		t.Fatal(err)
	}
	proOrg, _ := db.Org(ctx, owner.OrgID)
	if md, forever, _ := proOrg.EffectiveMediaDays(now); md != 30 || forever {
		t.Fatalf("pro media retention = (%d, %v), want (30, false)", md, forever)
	}
	if err := db.SetPlan(ctx, owner.OrgID, "team", "active", "cus", "sub"); err != nil {
		t.Fatal(err)
	}
	teamOrg, _ := db.Org(ctx, owner.OrgID)
	if md, forever, _ := teamOrg.EffectiveMediaDays(now); md != 90 || forever {
		t.Fatalf("team media retention = (%d, %v), want (90, false)", md, forever)
	}
}

func intPtr(n int) *int { return &n }
