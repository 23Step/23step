package tenant

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestDemoRequestsCRUDAndValidation(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "demo.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Validation rejects missing name, invalid email, missing features, missing use cases.
	if _, err := db.CreateDemoRequest(ctx, DemoRequest{
		WorkEmail: "alex@acme.dev",
		Features:  []string{"visual_replay"},
		UseCases:  []string{"pr_review"},
	}); err == nil {
		t.Fatal("expected error for missing name")
	}
	if _, err := db.CreateDemoRequest(ctx, DemoRequest{
		ContactName: "Alex Rivera",
		WorkEmail:   "not-an-email",
		Features:    []string{"visual_replay"},
		UseCases:    []string{"pr_review"},
	}); err == nil {
		t.Fatal("expected error for invalid email")
	}
	if _, err := db.CreateDemoRequest(ctx, DemoRequest{
		ContactName: "Alex Rivera",
		WorkEmail:   "alex@acme.dev",
		UseCases:    []string{"pr_review"},
	}); err == nil {
		t.Fatal("expected error for missing features")
	}
	if _, err := db.CreateDemoRequest(ctx, DemoRequest{
		ContactName: "Alex Rivera",
		WorkEmail:   "alex@acme.dev",
		Features:    []string{"visual_replay"},
	}); err == nil {
		t.Fatal("expected error for missing use cases")
	}

	// Valid public submission with "other" free-text fields succeeds with no org/user context.
	created, err := db.CreateDemoRequest(ctx, DemoRequest{
		ContactName:    "  Alex Rivera  ",
		WorkEmail:      "ALEX@ACME.DEV",
		CompanyName:    "Acme Robotics",
		Features:       []string{"visual_replay", "plugins_security", "visual_replay"},
		FeaturesOther:  "Custom webhook export",
		Agents:         []string{"claude_code", "cursor"},
		AgentsOther:    "Internal SWE bot",
		UseCases:       []string{"pr_review", "security_audit"},
		UseCasesOther:  "SOC 2 evidence",
		TeamSize:       "mid_11_50",
		Notes:          "Want to walk through LastLook + Aegis on GitHub PRs.",
		SourceReferrer: "https://23step.com/pricing",
	})
	if err != nil {
		t.Fatalf("CreateDemoRequest: %v", err)
	}
	if !strings.HasPrefix(created.ID, "demo_") {
		t.Fatalf("unexpected id %q", created.ID)
	}
	if created.Status != "new" {
		t.Fatalf("status = %q, want new", created.Status)
	}
	if created.WorkEmail != "alex@acme.dev" {
		t.Fatalf("work_email = %q, want normalized alex@acme.dev", created.WorkEmail)
	}
	if len(created.Features) != 2 {
		t.Fatalf("expected deduplicated features, got %#v", created.Features)
	}

	// "Other" alone satisfies required feature/use-case validation.
	otherOnly, err := db.CreateDemoRequest(ctx, DemoRequest{
		ContactName:   "Sam Chen",
		WorkEmail:     "sam@example.org",
		FeaturesOther: "MCP telemetry ingestion",
		UseCasesOther: "Custom agent compliance",
	})
	if err != nil {
		t.Fatalf("CreateDemoRequest other-only: %v", err)
	}

	got, err := db.AdminGetDemoRequest(ctx, created.ID)
	if err != nil {
		t.Fatalf("AdminGetDemoRequest: %v", err)
	}
	if got.CompanyName != "Acme Robotics" || got.TeamSize != "mid_11_50" || got.FeaturesOther != "Custom webhook export" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}

	cnt, err := db.AdminCountNewDemoRequests(ctx)
	if err != nil || cnt != 2 {
		t.Fatalf("AdminCountNewDemoRequests = %d, %v; want 2", cnt, err)
	}

	// Admin status update transitions status and stores notes.
	if err := db.AdminUpdateDemoRequestStatus(ctx, created.ID, "scheduled", "Booked for Thursday 2pm UTC"); err != nil {
		t.Fatalf("AdminUpdateDemoRequestStatus: %v", err)
	}
	if err := db.AdminUpdateDemoRequestStatus(ctx, "demo_missing", "contacted", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing id, got %v", err)
	}
	if err := db.AdminUpdateDemoRequestStatus(ctx, created.ID, "invalid_status", ""); err == nil {
		t.Fatal("expected error for invalid status")
	}

	cnt, err = db.AdminCountNewDemoRequests(ctx)
	if err != nil || cnt != 1 {
		t.Fatalf("AdminCountNewDemoRequests after update = %d, %v; want 1", cnt, err)
	}

	list, err := db.AdminListDemoRequests(ctx, "all", 50)
	if err != nil {
		t.Fatalf("AdminListDemoRequests: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("list len = %d, want 2", len(list))
	}
	// Untriaged 'new' sorts ahead of 'scheduled'.
	if list[0].ID != otherOnly.ID || list[1].ID != created.ID {
		t.Fatalf("unexpected triage sort order: %q then %q", list[0].ID, list[1].ID)
	}
	if list[1].Status != "scheduled" || list[1].AdminNotes != "Booked for Thursday 2pm UTC" {
		t.Fatalf("updated fields not persisted: %+v", list[1])
	}

	filtered, err := db.AdminListDemoRequests(ctx, "scheduled", 50)
	if err != nil || len(filtered) != 1 || filtered[0].ID != created.ID {
		t.Fatalf("status filter mismatch: %+v err=%v", filtered, err)
	}
}
