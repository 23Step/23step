package tenant

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestEnterpriseInquiriesCRUDAndIsolation(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	aliceP, _, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("alice@acme.io", "acme.io"))
	if err != nil {
		t.Fatal(err)
	}
	bobP, _, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("bob@other.io", "other.io"))
	if err != nil {
		t.Fatal(err)
	}

	// Missing required fields are rejected.
	if _, err := db.CreateEnterpriseInquiry(ctx, aliceP, EnterpriseInquiry{
		ContactName: "",
		WorkEmail:   "alice@acme.io",
		CompanyName: "Acme Corp",
		SeatsNeeded: "25-100",
		Timeline:    "immediate",
	}); err == nil {
		t.Fatal("expected error for missing contact name")
	}
	if _, err := db.CreateEnterpriseInquiry(ctx, aliceP, EnterpriseInquiry{
		ContactName: "Alice",
		WorkEmail:   "not-an-email",
		CompanyName: "Acme Corp",
		SeatsNeeded: "25-100",
		Timeline:    "immediate",
	}); err == nil {
		t.Fatal("expected error for invalid work email")
	}

	created, err := db.CreateEnterpriseInquiry(ctx, aliceP, EnterpriseInquiry{
		OrgName:           "Acme Corp",
		ContactName:       "Alice Smith",
		WorkEmail:         "alice@acme.io",
		CompanyName:       "Acme Corp",
		RoleTitle:         "VP of Engineering",
		SeatsNeeded:       "25-100",
		MonthlyVolume:     "25k_100k",
		CodingAgents:      []string{"claude_code", "cursor"},
		Capabilities:      []string{"unlimited_credits", "attest_governance", "sso_rbac"},
		RetentionNeeds:    "forever",
		SSOProvider:       "okta",
		DeploymentModel:   "cloud_residency",
		Timeline:          "this_quarter",
		BillingPreference: "annual_invoice",
		Notes:             "Need SOC 2 Type II + Attest for 45 engineers.",
		Snapshot: EnterpriseWorkspaceSnapshot{
			OrgID:          aliceP.OrgID,
			OrgName:        "Acme Corp",
			PrimaryDomain:  "acme.io",
			Plan:           "team",
			PlanStatus:     "active",
			MemberCount:    6,
			EnabledMembers: 6,
			TeamCount:      2,
			RunsLast31d:    420,
			AICreditsUsed:  580,
			AICreditsLimit: 600,
			ActivePlugins:  []string{"LastLook", "Aegis"},
		},
	})
	if err != nil {
		t.Fatalf("CreateEnterpriseInquiry: %v", err)
	}
	if created.ID == "" || created.Status != "new" {
		t.Fatalf("unexpected created inquiry: %+v", created)
	}

	got, err := db.GetEnterpriseInquiry(ctx, aliceP.OrgID, created.ID)
	if err != nil {
		t.Fatalf("GetEnterpriseInquiry: %v", err)
	}
	if got.ContactName != "Alice Smith" || got.Snapshot.AICreditsUsed != 580 || len(got.Capabilities) != 3 {
		t.Fatalf("unexpected fetched inquiry: %+v", got)
	}

	// Tenant isolation: Bob cannot read Alice's inquiry.
	if _, err := db.GetEnterpriseInquiry(ctx, bobP.OrgID, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-org read, got %v", err)
	}
	if _, found, err := db.LatestEnterpriseInquiry(ctx, bobP.OrgID); err != nil || found {
		t.Fatalf("expected no latest inquiry for bob org, found=%v err=%v", found, err)
	}

	latest, found, err := db.LatestEnterpriseInquiry(ctx, aliceP.OrgID)
	if err != nil || !found || latest.ID != created.ID {
		t.Fatalf("LatestEnterpriseInquiry = %+v found=%v err=%v", latest, found, err)
	}

	// Admin counts, listing, and status update.
	newCnt, err := db.AdminCountNewEnterpriseInquiries(ctx)
	if err != nil || newCnt != 1 {
		t.Fatalf("AdminCountNewEnterpriseInquiries = %d err=%v, want 1", newCnt, err)
	}
	all, err := db.AdminListEnterpriseInquiries(ctx, "all", 50)
	if err != nil || len(all) != 1 || all[0].ID != created.ID {
		t.Fatalf("AdminListEnterpriseInquiries = %+v err=%v", all, err)
	}
	if err := db.AdminUpdateEnterpriseInquiryStatus(ctx, "konrad@23step.com", created.ID, "qualified", "Demo scheduled Tuesday"); err != nil {
		t.Fatalf("AdminUpdateEnterpriseInquiryStatus: %v", err)
	}
	newCntAfter, err := db.AdminCountNewEnterpriseInquiries(ctx)
	if err != nil || newCntAfter != 0 {
		t.Fatalf("expected 0 new inquiries after triage, got %d err=%v", newCntAfter, err)
	}
	updated, err := db.GetEnterpriseInquiry(ctx, aliceP.OrgID, created.ID)
	if err != nil || updated.Status != "qualified" || updated.AdminNotes != "Demo scheduled Tuesday" {
		t.Fatalf("expected updated inquiry status/notes, got %+v err=%v", updated, err)
	}

	// Audit log captured both submission and admin triage.
	audits, err := db.AdminListAudit(ctx, aliceP.OrgID, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	var sawSubmit, sawAdmin bool
	for _, a := range audits {
		if a.Tool == "enterprise_inquiry" && a.StepID == created.ID {
			sawSubmit = true
		}
		if a.Tool == "admin_enterprise_inquiry_status" && a.StepID == created.ID && a.Outcome == "qualified" {
			sawAdmin = true
		}
	}
	if !sawSubmit || !sawAdmin {
		t.Fatalf("expected audit entries for submit (%v) and admin update (%v), got %+v", sawSubmit, sawAdmin, audits)
	}
}

func TestOrgRecentHarnesses(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	p, _, err := db.EnsureIdentityOrg(ctx, GoogleIdentityLogin("eng@acme.io", "acme.io"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id      string
		harness string
	}{
		{"run_h1", "claude-code"},
		{"run_h2", "cursor"},
		{"run_h3", "claude-code"},
	} {
		if err := db.InsertRun(ctx, p, RunMeta{
			ID:        tc.id,
			OrgID:     p.OrgID,
			Name:      tc.id,
			Harness:   tc.harness,
			CreatedAt: "2026-11-28T10:00:00Z",
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.InsertTraceEvents(ctx, p, []TraceEvent{{
			ID:       "ev_" + tc.id,
			RunID:    tc.id,
			Kind:     "tool",
			ToolName: "bash",
			Harness:  tc.harness,
			Ts:       "2026-11-28T10:00:01Z",
		}}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.OrgRecentHarnesses(ctx, p.OrgID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 distinct harnesses, got %v", got)
	}
}
