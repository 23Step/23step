package tenant

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestSessionAccessControlsAndInheritance(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "step23.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.EnsureSeed(ctx, SeedEmail, []string{"teammate@23step.com", "orgonly@23step.com"}); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, SeedEmail)
	if err != nil {
		t.Fatal(err)
	}
	teammate, _ := db.PrincipalForEmail(ctx, "teammate@23step.com")
	orgOnly, _ := db.PrincipalForEmail(ctx, "orgonly@23step.com")

	tm, err := db.CreateTeam(ctx, owner, "Core")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddTeamMember(ctx, owner, tm.ID, owner.Email); err != nil {
		t.Fatal(err)
	}
	if err := db.AddTeamMember(ctx, owner, tm.ID, teammate.Email); err != nil {
		t.Fatal(err)
	}

	// Create a 2-run session (foreground turn + linked subagent in its own sub-session).
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-fg-1", OwnerEmail: owner.Email, Name: "Turn 1", Prompt: "Build feature",
		Visibility: contract.VisPrivate, SessionID: "sess-alpha", SessionTitle: "Alpha Session",
		CreatedAt: "2026-11-22T10:00:00Z", Finalized: true, CommandCount: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-sub-1", OwnerEmail: owner.Email, Name: "Subagent QA", Prompt: "Verify UI",
		Visibility: contract.VisPrivate, SessionID: "sess-sub-1", PreviousRunID: "run-fg-1",
		IsBackground: true, BackgroundKind: "subagent",
		CreatedAt: "2026-11-22T10:01:00Z", Finalized: true, CommandCount: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// Single-run SetStepAccess creates mixed visibility and does NOT mark session_access_set.
	if _, err := db.SetStepAccess(ctx, owner, "run-fg-1", contract.VisTeam, "", true, false); err != nil {
		t.Fatal(err)
	}
	allOwnerRuns, err := db.SessionRuns(ctx, owner, "sess-alpha")
	if err != nil {
		t.Fatal(err)
	}
	grouped := GroupRunsIntoSessions(allOwnerRuns)
	if len(grouped) != 1 || !grouped[0].MixedVisibility || grouped[0].Visibility != contract.VisTeam {
		t.Fatalf("expected MixedVisibility=true and Visibility=team, got %+v", grouped)
	}

	// Inserting Turn 2 before session-wide access is set keeps default private visibility.
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-fg-2", OwnerEmail: owner.Email, Name: "Turn 2", Prompt: "Polish tests",
		Visibility: contract.VisPrivate, SessionID: "sess-alpha",
		CreatedAt: "2026-11-22T10:02:00Z", Finalized: true, CommandCount: 1,
	}); err != nil {
		t.Fatal(err)
	}
	r2, err := db.GetRun(ctx, owner, "run-fg-2")
	if err != nil {
		t.Fatal(err)
	}
	if r2.Visibility != contract.VisPrivate {
		t.Fatalf("expected Turn 2 before session access to remain private, got %q", r2.Visibility)
	}

	// Non-owner cannot mutate session access -> ErrForbidden; unknown session -> ErrNotFound.
	if _, err := db.SetSessionAccess(ctx, teammate, "sess-alpha", contract.VisOrg, "", true, false); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden for non-owner, got %v", err)
	}
	if _, err := db.SetSessionAccess(ctx, owner, "sess-does-not-exist", contract.VisOrg, "", true, false); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for missing session, got %v", err)
	}
	// Invalid discoverability > visibility -> ErrScope.
	if _, err := db.SetSessionAccess(ctx, owner, "sess-alpha", contract.VisTeam, DiscOrg, true, true); err != ErrScope {
		t.Fatalf("expected ErrScope when discoverability > visibility, got %v", err)
	}

	// Apply session-wide visibility=team, discoverability=hidden (unlisted) from the subagent run!
	updated, rootSess, err := db.SetSessionAccessForRun(ctx, owner, "run-sub-1", contract.VisTeam, DiscHidden, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if rootSess != "sess-alpha" || len(updated) != 3 {
		t.Fatalf("expected rootSess=sess-alpha and 3 updated runs, got root=%q len=%d", rootSess, len(updated))
	}
	for _, ur := range updated {
		if ur.Visibility != contract.VisTeam || ur.Discoverability != DiscHidden {
			t.Fatalf("run %s expected team/hidden, got %s/%s", ur.ID, ur.Visibility, ur.Discoverability)
		}
	}

	// Teammate CAN open unlisted (hidden) session directly via SessionRuns, while org-only member CANNOT!
	tmRuns, err := db.SessionRuns(ctx, teammate, "sess-alpha")
	if err != nil || len(tmRuns) != 3 {
		t.Fatalf("expected teammate to view 3 runs in team-visible unlisted session, got len=%d err=%v", len(tmRuns), err)
	}
	if _, err := db.SessionRuns(ctx, orgOnly, "sess-alpha"); err != ErrNotFound {
		t.Fatalf("expected org-only member to get ErrNotFound on team session, got %v", err)
	}
	if !db.SessionHasAnyRun(ctx, owner.OrgID, "sess-alpha") {
		t.Fatal("expected SessionHasAnyRun=true for sess-alpha in org")
	}

	// Now set discoverability=team via SetSessionAccess so it appears in Team feed, then lower visibility=private and verify clamping!
	if _, err := db.SetSessionAccess(ctx, owner, "sess-alpha", "", DiscTeam, false, true); err != nil {
		t.Fatal(err)
	}
	// Insert Turn 3 and a new subagent AFTER SetSessionAccess -> both inherit team/team automatically!
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-fg-3", OwnerEmail: owner.Email, Name: "Turn 3", Prompt: "Follow-up",
		Visibility: contract.VisPrivate, SessionID: "sess-alpha",
		CreatedAt: "2026-11-22T10:03:00Z", Finalized: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-sub-2", OwnerEmail: owner.Email, Name: "Subagent 2", Prompt: "Sub check",
		Visibility: contract.VisPrivate, SessionID: "sess-sub-2", PreviousRunID: "run-fg-3",
		IsBackground: true, BackgroundKind: "subagent",
		CreatedAt: "2026-11-22T10:04:00Z", Finalized: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run-fg-3", "run-sub-2"} {
		got, err := db.GetRun(ctx, owner, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Visibility != contract.VisTeam || got.Discoverability != DiscTeam {
			t.Fatalf("inherited run %s expected team/team, got %s/%s", id, got.Visibility, got.Discoverability)
		}
	}

	// PublicSessionRuns only returns runs when visibility is public.
	if _, err := db.PublicSessionRuns(ctx, "sess-alpha"); err != ErrNotFound {
		t.Fatalf("expected non-public session to return ErrNotFound from PublicSessionRuns, got %v", err)
	}
	if _, err := db.SetSessionAccess(ctx, owner, "sess-alpha", contract.VisPublic, "", true, false); err != nil {
		t.Fatal(err)
	}
	pubRuns, err := db.PublicSessionRuns(ctx, "sess-alpha")
	if err != nil || len(pubRuns) != 5 {
		t.Fatalf("expected 5 public runs in PublicSessionRuns, got len=%d err=%v", len(pubRuns), err)
	}

	// Lowering session visibility to private clamps discoverability to hidden across all 5 runs.
	clamped, err := db.SetSessionAccess(ctx, owner, "sess-alpha", contract.VisPrivate, "", true, false)
	if err != nil || len(clamped) != 5 {
		t.Fatalf("clamp to private err=%v len=%d", err, len(clamped))
	}
	for _, cr := range clamped {
		if cr.Visibility != contract.VisPrivate || cr.Discoverability != DiscHidden {
			t.Fatalf("run %s expected private/hidden after clamp, got %s/%s", cr.ID, cr.Visibility, cr.Discoverability)
		}
	}

	// DeletableSessionRuns enforces ownership, org isolation, and includes linked subagent sub-sessions.
	if _, err := db.DeletableSessionRuns(ctx, teammate, "sess-alpha"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden for teammate DeletableSessionRuns, got %v", err)
	}
	if _, err := db.DeletableSessionRuns(ctx, owner, "sess-missing"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for missing session, got %v", err)
	}
	uploadP := owner
	uploadP.UploadRun = "run-fg-1"
	if _, err := db.DeletableSessionRuns(ctx, uploadP, "sess-alpha"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden for upload token, got %v", err)
	}
	deletable, err := db.DeletableSessionRuns(ctx, owner, "sess-alpha")
	if err != nil || len(deletable) != 5 {
		t.Fatalf("expected 5 deletable runs for owner on sess-alpha, got len=%d err=%v", len(deletable), err)
	}
	// If another org member uses the same session_id string, DeletableSessionRuns never returns their run.
	if err := db.InsertRun(ctx, teammate, RunMeta{
		ID: "run-tm-same-sid", OwnerEmail: teammate.Email, Name: "Teammate Turn", Prompt: "Other user",
		Visibility: contract.VisPrivate, SessionID: "sess-alpha",
		CreatedAt: "2026-11-22T10:05:00Z", Finalized: true,
	}); err != nil {
		t.Fatal(err)
	}
	ownerOnly, err := db.DeletableSessionRuns(ctx, owner, "sess-alpha")
	if err != nil || len(ownerOnly) != 5 {
		t.Fatalf("expected 5 owner-only runs, got len=%d err=%v", len(ownerOnly), err)
	}
	for _, r := range ownerOnly {
		if r.ID == "run-tm-same-sid" {
			t.Fatal("DeletableSessionRuns returned teammate's run to owner")
		}
	}
	tmOnly, err := db.DeletableSessionRuns(ctx, teammate, "sess-alpha")
	if err != nil || len(tmOnly) != 1 || tmOnly[0].ID != "run-tm-same-sid" {
		t.Fatalf("expected teammate to only get their own run, got %+v err=%v", tmOnly, err)
	}
}
