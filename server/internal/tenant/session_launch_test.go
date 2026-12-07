package tenant

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserHostHarnessTrackingAndLaunchQueue(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.EnsureSeed(ctx, "alice@acme.test", []string{"bob@acme.test"}); err != nil {
		t.Fatal(err)
	}
	alice, err := db.PrincipalForEmail(ctx, "alice@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := db.PrincipalForEmail(ctx, "bob@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	orgID := alice.OrgID

	if err := db.RecordUserHostHarness(ctx, orgID, alice.Email, "Alice-Mac.local", "antigravity-cli", "/Users/alice/app", "gemini-3-pro"); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordUserHostHarness(ctx, orgID, alice.Email, "alice-mac", "antigravity-app", "/Users/alice/app", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordUserHostHarness(ctx, orgID, bob.Email, "bob-linux", "claude-code", "/home/bob/repo", "claude-sonnet-4-6"); err != nil {
		t.Fatal(err)
	}

	// Host normalization (.local stripped) merges harnesses under alice-mac; Bob's host is hidden from Alice.
	aliceHosts, err := db.ListUserHostsWithHarnesses(ctx, alice, alice.Email)
	if err != nil {
		t.Fatal(err)
	}
	if len(aliceHosts) != 1 || aliceHosts[0].HostKey != "alice-mac" {
		t.Fatalf("expected 1 host alice-mac, got %+v", aliceHosts)
	}
	if len(aliceHosts[0].Harnesses) != 2 {
		t.Fatalf("expected 2 harnesses on alice-mac, got %+v", aliceHosts[0].Harnesses)
	}
	if aliceHosts[0].Harnesses[0].Harness != "antigravity-cli" || !aliceHosts[0].Harnesses[0].CLILaunchable || !aliceHosts[0].Harnesses[0].ResumeSupported {
		t.Fatalf("expected CLI+Resume antigravity-cli sorted first, got %+v", aliceHosts[0].Harnesses[0])
	}
	if aliceHosts[0].Harnesses[1].Harness != "antigravity-app" || !aliceHosts[0].Harnesses[1].CLILaunchable || aliceHosts[0].Harnesses[1].ResumeSupported || aliceHosts[0].Harnesses[1].Binary != "agy" {
		t.Fatalf("expected agy-launchable non-resumable antigravity-app second, got %+v", aliceHosts[0].Harnesses[1])
	}

	bobHosts, err := db.ListUserHostsWithHarnesses(ctx, bob, bob.Email)
	if err != nil {
		t.Fatal(err)
	}
	if len(bobHosts) != 1 || bobHosts[0].HostKey != "bob-linux" || bobHosts[0].Harnesses[0].Harness != "claude" || bobHosts[0].Harnesses[0].UILaunchURL != "claude://code/new" {
		t.Fatalf("expected bob-linux with canonical claude and UI launch URL, got %+v", bobHosts)
	}

	// Daemon heartbeat marks alice-mac online without exposing new un-run hosts.
	if err := db.TouchUserHostDaemon(ctx, alice, alice.Email, "alice-mac", "v0.4.5"); err != nil {
		t.Fatal(err)
	}
	if err := db.TouchUserHostDaemon(ctx, alice, alice.Email, "never-ran-host", "v0.4.5"); err != nil {
		t.Fatal(err)
	}
	aliceHosts, _ = db.ListUserHostsWithHarnesses(ctx, alice, alice.Email)
	if len(aliceHosts) != 1 || !aliceHosts[0].DaemonOnline || aliceHosts[0].DaemonCLIVersion != "v0.4.5" {
		t.Fatalf("expected alice-mac online only, got %+v", aliceHosts)
	}

	// Enqueue, atomic claim, owner isolation, status update, and cancel.
	job1, err := db.CreateSessionLaunch(ctx, alice, alice.Email, SessionLaunchJob{
		Hostname:        "Alice-Mac.local",
		Harness:         "antigravity-cli",
		Workspace:       "/Users/alice/app",
		PermissionMode:  LaunchPermDefault,
		Prompt:          "Fix lint",
		EffectivePrompt: "Fix lint",
		Mode:            LaunchModeNew,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Bob cannot claim Alice's job even if he passes alice-mac!
	bobClaim, err := db.ClaimSessionLaunches(ctx, bob, bob.Email, "alice-mac", 4)
	if err != nil || len(bobClaim) != 0 {
		t.Fatalf("bob claimed alice's job: %+v err=%v", bobClaim, err)
	}
	// Alice's daemon claims once atomically; second claim returns empty.
	c1, err := db.ClaimSessionLaunches(ctx, alice, alice.Email, "alice-mac", 4)
	if err != nil || len(c1) != 1 || c1[0].ID != job1.ID || c1[0].Status != LaunchStatusClaimed {
		t.Fatalf("unexpected first claim: %+v err=%v", c1, err)
	}
	c2, err := db.ClaimSessionLaunches(ctx, alice, alice.Email, "alice-mac.local", 4)
	if err != nil || len(c2) != 0 {
		t.Fatalf("expected empty second claim, got %+v err=%v", c2, err)
	}
	// Bob cannot update Alice's job status.
	if _, err := db.UpdateSessionLaunchStatus(ctx, bob, bob.Email, job1.ID, UpdateSessionLaunchStatusInput{Status: LaunchStatusRunning, PID: 42}); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden for bob status update, got %v", err)
	}
	upd, err := db.UpdateSessionLaunchStatus(ctx, alice, alice.Email, job1.ID, UpdateSessionLaunchStatusInput{
		Status:     LaunchStatusCompleted,
		PID:        1234,
		LogPath:    "/Users/alice/.local/share/23step/launches/" + job1.ID + ".log",
		OutputTail: "all green",
	})
	if err != nil || upd.Status != LaunchStatusCompleted || upd.PID != 1234 || !strings.Contains(upd.OutputTail, "all green") {
		t.Fatalf("unexpected updated job: %+v err=%v", upd, err)
	}

	// Cancel pending job succeeds for owner, fails for Bob.
	job2, err := db.CreateSessionLaunch(ctx, alice, alice.Email, SessionLaunchJob{
		Hostname: "alice-mac", Harness: "antigravity-cli", PermissionMode: LaunchPermDefault,
		Prompt: "Cancel me", EffectivePrompt: "Cancel me", Mode: LaunchModeNew,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CancelSessionLaunch(ctx, bob, bob.Email, job2.ID); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden for bob cancel, got %v", err)
	}
	canceledJob, ok, err := db.CancelSessionLaunch(ctx, alice, alice.Email, job2.ID)
	if err != nil || !ok || canceledJob.Status != LaunchStatusCanceled {
		t.Fatalf("unexpected cancel result: ok=%v job=%+v err=%v", ok, canceledJob, err)
	}
}
