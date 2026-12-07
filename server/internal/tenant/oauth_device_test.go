package tenant

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeDeviceUserCode(t *testing.T) {
	compact, display, ok := NormalizeDeviceUserCode("  bcdf-ghjk ")
	if !ok || compact != "BCDFGHJK" || display != "BCDF-GHJK" {
		t.Fatalf("expected valid normalized code, got ok=%v compact=%q display=%q", ok, compact, display)
	}
	compact, display, ok = NormalizeDeviceUserCode("bcdf ghjk")
	if !ok || compact != "BCDFGHJK" || display != "BCDF-GHJK" {
		t.Fatalf("expected spaces stripped, got ok=%v compact=%q display=%q", ok, compact, display)
	}
	for _, bad := range []string{"", "BCDF-GHJ", "BCDF-GHJKL", "ABCD-EFGH", "BCDF-1234", "BCDF-OOII"} {
		if _, _, ok := NormalizeDeviceUserCode(bad); ok {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
}

func TestOAuthDeviceCodeLifecycle(t *testing.T) {
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	rawDev, userCode, created, err := db.CreateOAuthDeviceCode(ctx, OAuthDeviceCode{
		ClientID: "23step-cli",
		Resource: "https://dev.23step.com/mcp",
		Scopes:   []string{ScopeWrite, ScopeRead},
		Label:    "23step-cli (remote-vm)",
	}, t0)
	if err != nil {
		t.Fatalf("CreateOAuthDeviceCode: %v", err)
	}
	if !strings.HasPrefix(rawDev, OAuthDeviceCodePrefix) {
		t.Fatalf("unexpected device code prefix: %q", rawDev)
	}
	if _, _, ok := NormalizeDeviceUserCode(userCode); !ok {
		t.Fatalf("generated invalid user code: %q", userCode)
	}
	if created.Resource != "https://dev.23step.com" {
		t.Fatalf("expected normalized resource, got %q", created.Resource)
	}

	// Lookup works with lowercase and without hyphen.
	lookedUp, err := db.LookupOAuthDeviceCodeByUserCode(ctx, strings.ToLower(strings.ReplaceAll(userCode, "-", "")), t0.Add(time.Second))
	if err != nil {
		t.Fatalf("LookupOAuthDeviceCodeByUserCode: %v", err)
	}
	if lookedUp.UserCodeDisplay != userCode || lookedUp.Label != "23step-cli (remote-vm)" {
		t.Fatalf("unexpected lookup record: %+v", lookedUp)
	}

	// First poll while pending -> ErrDeviceAuthPending.
	if _, err := db.PollOAuthDeviceCode(ctx, rawDev, "23step-cli", "https://dev.23step.com", t0.Add(2*time.Second)); !errors.Is(err, ErrDeviceAuthPending) {
		t.Fatalf("first poll err=%v, want ErrDeviceAuthPending", err)
	}

	// Polling again within interval (2s later) -> ErrDeviceSlowDown (bumps interval from 5s to 10s).
	if _, err := db.PollOAuthDeviceCode(ctx, rawDev, "23step-cli", "https://dev.23step.com", t0.Add(4*time.Second)); !errors.Is(err, ErrDeviceSlowDown) {
		t.Fatalf("fast poll err=%v, want ErrDeviceSlowDown", err)
	}

	// Polling 6s after the slow_down (< 10s bumped interval) -> still ErrDeviceSlowDown.
	if _, err := db.PollOAuthDeviceCode(ctx, rawDev, "23step-cli", "https://dev.23step.com", t0.Add(10*time.Second)); !errors.Is(err, ErrDeviceSlowDown) {
		t.Fatalf("poll under bumped interval err=%v, want ErrDeviceSlowDown", err)
	}

	// Client mismatch & resource mismatch are rejected.
	if _, err := db.PollOAuthDeviceCode(ctx, rawDev, "23step-recorder", "https://dev.23step.com", t0.Add(30*time.Second)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("client mismatch err=%v, want ErrForbidden", err)
	}
	if _, err := db.PollOAuthDeviceCode(ctx, rawDev, "23step-cli", "https://other.example.com", t0.Add(30*time.Second)); !errors.Is(err, ErrDeviceInvalidTarget) {
		t.Fatalf("resource mismatch err=%v, want ErrDeviceInvalidTarget", err)
	}

	// Approve the code.
	decided, err := db.DecideOAuthDeviceCode(ctx, userCode, "approve", "org_test", "alice@example.com", t0.Add(31*time.Second))
	if err != nil {
		t.Fatalf("DecideOAuthDeviceCode approve: %v", err)
	}
	if decided.Status != OAuthDeviceApproved || decided.OrgID != "org_test" || decided.UserEmail != "alice@example.com" {
		t.Fatalf("unexpected decided record: %+v", decided)
	}

	// Double-deciding fails with ErrForbidden.
	if _, err := db.DecideOAuthDeviceCode(ctx, userCode, "deny", "org_test", "alice@example.com", t0.Add(32*time.Second)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("double decide err=%v, want ErrForbidden", err)
	}

	// Poll consumes the approved code once.
	consumed, err := db.PollOAuthDeviceCode(ctx, rawDev, "23step-cli", "https://dev.23step.com", t0.Add(33*time.Second))
	if err != nil {
		t.Fatalf("PollOAuthDeviceCode approved: %v", err)
	}
	if consumed.OrgID != "org_test" || consumed.UserEmail != "alice@example.com" || consumed.Status != OAuthDeviceConsumed {
		t.Fatalf("unexpected consumed record: %+v", consumed)
	}

	// Replaying consumed code returns ErrNotFound.
	if _, err := db.PollOAuthDeviceCode(ctx, rawDev, "23step-cli", "https://dev.23step.com", t0.Add(40*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replay err=%v, want ErrNotFound", err)
	}

	// Deny flow.
	rawDeny, denyUser, _, err := db.CreateOAuthDeviceCode(ctx, OAuthDeviceCode{
		ClientID: "23step-cli",
		Resource: "https://dev.23step.com",
		Scopes:   []string{ScopeRead},
	}, t0)
	if err != nil {
		t.Fatalf("CreateOAuthDeviceCode deny: %v", err)
	}
	if _, err := db.DecideOAuthDeviceCode(ctx, denyUser, "deny", "org_test", "alice@example.com", t0.Add(time.Second)); err != nil {
		t.Fatalf("DecideOAuthDeviceCode deny: %v", err)
	}
	if _, err := db.PollOAuthDeviceCode(ctx, rawDeny, "23step-cli", "", t0.Add(2*time.Second)); !errors.Is(err, ErrDeviceAccessDenied) {
		t.Fatalf("denied poll err=%v, want ErrDeviceAccessDenied", err)
	}
	if _, err := db.PollOAuthDeviceCode(ctx, rawDeny, "23step-cli", "", t0.Add(10*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replay denied poll err=%v, want ErrNotFound", err)
	}

	// Expiry flow.
	rawExp, expUser, _, err := db.CreateOAuthDeviceCode(ctx, OAuthDeviceCode{
		ClientID: "23step-cli",
		Resource: "https://dev.23step.com",
		Scopes:   []string{ScopeRead},
	}, t0)
	if err != nil {
		t.Fatalf("CreateOAuthDeviceCode exp: %v", err)
	}
	afterExpiry := t0.Add(OAuthDeviceCodeTTL + time.Second)
	if _, err := db.LookupOAuthDeviceCodeByUserCode(ctx, expUser, afterExpiry); !errors.Is(err, ErrDeviceExpired) {
		t.Fatalf("expired lookup err=%v, want ErrDeviceExpired", err)
	}
	if _, err := db.PollOAuthDeviceCode(ctx, rawExp, "23step-cli", "", afterExpiry); !errors.Is(err, ErrDeviceExpired) {
		t.Fatalf("expired poll err=%v, want ErrDeviceExpired", err)
	}
}
