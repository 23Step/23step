package tenant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPIKeyCacheHitAndImmediateInvalidation(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "owner@acme.com", []string{"bob@acme.com", "carol@acme.com"}); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "owner@acme.com")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := db.PrincipalForEmail(ctx, "bob@acme.com")
	if err != nil {
		t.Fatal(err)
	}
	carol, err := db.PrincipalForEmail(ctx, "carol@acme.com")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Key resolution populates cache and returns isolated Scopes maps.
	plainOwner, ownerInfo, err := db.CreateKey(ctx, owner, "owner-k", []string{ScopeRead, ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := db.ResolveKey(ctx, plainOwner)
	if err != nil || p1.KeyID != ownerInfo.ID {
		t.Fatalf("ResolveKey first: %+v err=%v", p1, err)
	}
	// Mutating returned Scopes must not poison cached entry.
	p1.Scopes[ScopePluginsRead] = true
	p2, err := db.ResolveKey(ctx, plainOwner)
	if err != nil || p2.Has(ScopePluginsRead) {
		t.Fatalf("cached principal scopes poisoned: %+v err=%v", p2, err)
	}

	// 2. RevokeKey immediately invalidates cache (no waiting for 45s TTL).
	if err := db.RevokeKey(ctx, owner, ownerInfo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveKey(ctx, plainOwner); err != ErrNotFound {
		t.Fatalf("ResolveKey after RevokeKey = %v, want ErrNotFound", err)
	}

	// 3. SetOrgMemberEnabled(false) immediately invalidates member's cached key.
	plainBob, _, err := db.CreateKey(ctx, bob, "bob-k", []string{ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveKey(ctx, plainBob); err != nil {
		t.Fatalf("ResolveKey bob: %v", err)
	}
	if err := db.SetOrgMemberEnabled(ctx, owner, "bob@acme.com", false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveKey(ctx, plainBob); err != ErrNotFound {
		t.Fatalf("ResolveKey bob after disable = %v, want ErrNotFound", err)
	}

	// 4. RemoveOrgMember immediately invalidates removed member's cached key.
	plainCarol, _, err := db.CreateKey(ctx, carol, "carol-k", []string{ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveKey(ctx, plainCarol); err != nil {
		t.Fatalf("ResolveKey carol: %v", err)
	}
	if err := db.RemoveOrgMember(ctx, owner, "carol@acme.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveKey(ctx, plainCarol); err != ErrNotFound {
		t.Fatalf("ResolveKey carol after remove = %v, want ErrNotFound", err)
	}
}

func TestRunFeedbackSeqMonotonicAndSessionSum(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "owner@acme.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "owner@acme.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-fb-1", OwnerEmail: owner.Email, Prompt: "Turn 1", SessionID: "sess-fb-1", CreatedAt: "2026-11-26T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-fb-2", OwnerEmail: owner.Email, Prompt: "Turn 2", SessionID: "sess-fb-1", CreatedAt: "2026-11-26T00:01:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	if seq, err := db.RunFeedbackSeq(ctx, owner.OrgID, "run-fb-2", true); err != nil || seq != 0 {
		t.Fatalf("initial seq = %d err=%v, want 0", seq, err)
	}
	// Bumping turn 1 must also advance session-wide feedback_seq observed from turn 2.
	if s1, err := db.BumpRunFeedbackSeq(ctx, owner.OrgID, "run-fb-1"); err != nil || s1 != 1 {
		t.Fatalf("BumpRunFeedbackSeq(run-fb-1) = %d err=%v, want 1", s1, err)
	}
	if seqSingle, err := db.RunFeedbackSeq(ctx, owner.OrgID, "run-fb-2", false); err != nil || seqSingle != 0 {
		t.Fatalf("single-run seq(run-fb-2) = %d err=%v, want 0", seqSingle, err)
	}
	if seqSess, err := db.RunFeedbackSeq(ctx, owner.OrgID, "run-fb-2", true); err != nil || seqSess != 1 {
		t.Fatalf("session seq(run-fb-2) = %d err=%v, want 1", seqSess, err)
	}
	if s2, err := db.BumpRunFeedbackSeq(ctx, owner.OrgID, "run-fb-2"); err != nil || s2 != 1 {
		t.Fatalf("BumpRunFeedbackSeq(run-fb-2) = %d err=%v, want 1", s2, err)
	}
	if seqSess, err := db.RunFeedbackSeq(ctx, owner.OrgID, "run-fb-2", true); err != nil || seqSess != 2 {
		t.Fatalf("session seq after both bumped = %d err=%v, want 2", seqSess, err)
	}
}

func TestPGTraceVectorExprBoundsPayloads(t *testing.T) {
	expr := pgTraceVectorExpr("")
	for _, want := range []string{
		"left(coalesce(text, ''), 4096)",
		"left(coalesce(args, ''), 1024)",
		"left(coalesce(result, ''), 512)",
		"coalesce(tool_name, '')",
		"coalesce(hostname, '')",
	} {
		if !strings.Contains(expr, want) {
			t.Fatalf("pgTraceVectorExpr missing %q in:\n%s", want, expr)
		}
	}
}

func TestLifecycleRunsJSONAllowsLongRetentionAndPrunesNoncurrent(t *testing.T) {
	var raw []byte
	var err error
	for _, cand := range []string{
		filepath.Join("..", "..", "deploy", "lifecycle-runs.json"),
		filepath.Join("..", "..", "..", "web-app", "deploy", "lifecycle-runs.json"),
	} {
		raw, err = os.ReadFile(cand)
		if err == nil {
			break
		}
	}
	if err != nil {
		t.Skipf("deploy/lifecycle-runs.json not present in standalone 23step-backend checkout (%v)", err)
	}
	var cfg struct {
		Rule []struct {
			Action struct {
				Type string `json:"type"`
			} `json:"action"`
			Condition struct {
				Age                     *int     `json:"age"`
				IsLive                  *bool    `json:"isLive"`
				DaysSinceNoncurrentTime *int     `json:"daysSinceNoncurrentTime"`
				NumNewerVersions        *int     `json:"numNewerVersions"`
				MatchesPrefix           []string `json:"matchesPrefix"`
			} `json:"condition"`
		} `json:"rule"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("invalid lifecycle JSON: %v", err)
	}
	var hasNoncurrentAge, hasNoncurrentCount, hasAbortMPU bool
	for _, r := range cfg.Rule {
		if r.Action.Type == "Delete" {
			if r.Condition.IsLive == nil || *r.Condition.IsLive {
				t.Fatalf("lifecycle-runs.json must not delete live objects (breaks 90d Team / 365d+ Enterprise retention): %+v", r)
			}
			if r.Condition.DaysSinceNoncurrentTime != nil && *r.Condition.DaysSinceNoncurrentTime > 0 {
				hasNoncurrentAge = true
			}
			if r.Condition.NumNewerVersions != nil && *r.Condition.NumNewerVersions > 0 {
				hasNoncurrentCount = true
			}
		}
		if r.Action.Type == "AbortIncompleteMultipartUpload" {
			hasAbortMPU = true
		}
	}
	if !hasNoncurrentAge || !hasNoncurrentCount || !hasAbortMPU {
		t.Fatalf("missing expected lifecycle safeguards: noncurrentAge=%v noncurrentCount=%v abortMPU=%v", hasNoncurrentAge, hasNoncurrentCount, hasAbortMPU)
	}
}
