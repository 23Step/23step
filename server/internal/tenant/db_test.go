package tenant

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.EnsureSeed(context.Background(), "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestKeyScopesAndPrefix(t *testing.T) {
	db := newTestDB(t)
	owner, err := db.PrincipalForEmail(context.Background(), "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	plain, info, err := db.CreateKey(context.Background(), owner, "mcp", []string{ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	if len(plain) < 16 || plain[:3] != "st_" {
		t.Fatalf("plaintext %q", plain)
	}
	if info.Last4 != plain[len(plain)-4:] || len(info.Last4) != 4 {
		t.Fatalf("last4 %q", info.Last4)
	}
	listed, err := db.ListKeys(context.Background(), owner)
	if err != nil || len(listed) != 1 || listed[0].Last4 != info.Last4 {
		t.Fatalf("list %+v %v", listed, err)
	}
	for _, row := range listed {
		if len(row.Prefix) > 11 {
			t.Fatal("list exposed more than the prefix")
		}
	}
	got, err := db.ResolveKey(context.Background(), plain)
	if err != nil || got.OrgID != SeedOrgID || !got.Has(ScopeRead) || got.Has(ScopeWrite) || got.Email != owner.Email || got.Session || got.Legacy {
		t.Fatalf("resolve %+v %v", got, err)
	}
	nosess := owner
	nosess.Session = false
	if _, _, err := db.CreateKey(context.Background(), nosess, "nope", []string{ScopeRead}); err != ErrScope {
		t.Fatalf("key principal created a key: %v", err)
	}
	if _, err := db.ResolveKey(context.Background(), plain+"nope"); err == nil {
		t.Fatal("bad key resolved")
	}
	if listed[0].CreatedAt == "" || listed[0].Revoked || listed[0].RevokedAt != "" {
		t.Fatalf("active key timestamps = %+v", listed[0])
	}
	if err := db.RevokeKey(context.Background(), owner, info.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveKey(context.Background(), plain); err == nil {
		t.Fatal("revoked key resolved")
	}
	listedAfter, err := db.ListKeys(context.Background(), owner)
	if err != nil || len(listedAfter) != 1 || !listedAfter[0].Revoked || listedAfter[0].RevokedAt == "" {
		t.Fatalf("list after revoke = %+v %v", listedAfter, err)
	}
	if _, err := time.Parse(time.RFC3339, listedAfter[0].RevokedAt); err != nil {
		t.Fatalf("revoked_at not RFC3339: %q (%v)", listedAfter[0].RevokedAt, err)
	}
	firstRevokedAt := listedAfter[0].RevokedAt
	time.Sleep(1100 * time.Millisecond)
	if err := db.RevokeKey(context.Background(), owner, info.ID); err != nil {
		t.Fatal(err)
	}
	listedAgain, err := db.ListKeys(context.Background(), owner)
	if err != nil || len(listedAgain) != 1 || listedAgain[0].RevokedAt != firstRevokedAt {
		t.Fatalf("re-revoking overwrote revoked_at: got %q want %q", listedAgain[0].RevokedAt, firstRevokedAt)
	}
}

func TestRunIsolation(t *testing.T) {
	db := newTestDB(t)
	owner, err := db.PrincipalForEmail(context.Background(), "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUserOrg(context.Background(), "other@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(context.Background(), owner, RunMeta{ID: "run-a", OwnerEmail: owner.Email, Name: "alpha", CreatedAt: "2026-01-02T00:00:00Z", Source: "extension"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetRun(context.Background(), other, "run-a"); err != ErrNotFound {
		t.Fatalf("cross org get %v", err)
	}
	if _, err := db.GetRun(context.Background(), owner, "missing"); err != ErrNotFound {
		t.Fatalf("missing %v", err)
	}
	got, err := db.GetRun(context.Background(), owner, "run-a")
	if err != nil || got.OrgID != owner.OrgID || got.Name != "alpha" {
		t.Fatalf("owner get %+v %v", got, err)
	}
	if err := db.InsertRun(context.Background(), owner, RunMeta{
		ID: "run-pub", OwnerEmail: owner.Email, ShareID: "pub", Name: "visible", Visibility: "public", CreatedAt: "2026-01-03T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	pub, err := db.GetByShare(context.Background(), other, "pub")
	if err != nil || pub.ID != "run-pub" {
		t.Fatalf("public cross org %+v %v", pub, err)
	}
	if _, err := db.GetByShare(context.Background(), other, "missing-share"); err != ErrNotFound {
		t.Fatalf("missing share %v", err)
	}
	runs, err := db.ListRuns(context.Background(), owner, "", "", 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("page %+v %v", runs, err)
	}
	next := strconv.FormatInt(runs[0].CreatedUnix, 10) + "\t" + runs[0].ID
	rest, err := db.ListRuns(context.Background(), owner, "", next, 1)
	if err != nil || len(rest) != 1 || rest[0].ID == runs[0].ID {
		t.Fatalf("second page %+v %v", rest, err)
	}
	if err := db.IndexFrame(context.Background(), owner, "run-a", 1, "Chrome", "https://example.com/a_b", "100%_done", "", "", ""); err != nil {
		t.Fatal(err)
	}
	found, err := db.SearchRuns(context.Background(), owner, "", "", "example.com/a_b", "", 50)
	if err != nil || len(found) != 1 || found[0].ID != "run-a" {
		t.Fatalf("search %+v %v", found, err)
	}
	wild, err := db.SearchRuns(context.Background(), owner, "", "", "%", "", 50)
	if err != nil || len(wild) != 0 {
		t.Fatalf("wildcard was not escaped: %+v %v", wild, err)
	}
}

func TestDiscoverabilityAndAgentNotes(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-note", OwnerEmail: owner.Email, Name: "Login flow", Visibility: "private", CreatedAt: "2026-04-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDiscoverability(ctx, owner, "run-note", DiscTeam); err != ErrScope {
		t.Fatalf("team on private: %v", err)
	}
	if err := db.BindShare(ctx, owner, "run-note", "share-note", "team"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDiscoverability(ctx, owner, "run-note", DiscTeam); err != nil {
		t.Fatal(err)
	}
	if err := db.BindShare(ctx, owner, "run-note", "share-note", "private"); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetRun(ctx, owner, "run-note")
	if err != nil || got.Discoverability != DiscHidden || got.Visibility != "private" {
		t.Fatalf("reset %+v %v", got, err)
	}
	if got.Description != "" {
		t.Fatalf("description before the note: %q", got.Description)
	}
	if err := db.IndexFrame(ctx, owner, "run-note", 1, "Chrome", "https://example.com/login", "Sign in", "fixed the\x00 redirect", "daemon", ""); err != nil {
		t.Fatal(err)
	}
	got, err = db.GetRun(ctx, owner, "run-note")
	if err != nil || got.Description != "fixed the redirect" {
		t.Fatalf("snippet %+v %v", got, err)
	}
	found, err := db.SearchRuns(ctx, owner, "redirect", "", "", "", 50)
	if err != nil || len(found) != 1 || found[0].ID != "run-note" {
		t.Fatalf("note search %+v %v", found, err)
	}
	seq, err := db.AnnotateFrame(ctx, owner, "run-note", 0, "second note", "mcp")
	if err != nil || seq != 1 {
		t.Fatalf("annotate latest %d %v", seq, err)
	}
	notes, err := db.FrameNotes(ctx, owner.OrgID, "run-note")
	if err != nil || notes[1].Description != "fixed the redirect\nsecond note" || notes[1].Source != "agent" || notes[1].Origin != "daemon\nmcp" {
		t.Fatalf("notes %+v %v", notes, err)
	}
	filler := strings.Repeat("n", 500)
	for i := 0; i < 3; i++ {
		if _, err := db.AnnotateFrame(ctx, owner, "run-note", 1, filler, "pad"); err != nil {
			t.Fatalf("pad %d: %v", i, err)
		}
	}
	if _, err := db.AnnotateFrame(ctx, owner, "run-note", 1, filler, "overflow"); err != ErrNoteFull {
		t.Fatalf("cap %v", err)
	}
	if _, err := db.AnnotateFrame(ctx, owner, "run-note", 9, "phantom", "mcp"); err != ErrPastFrame {
		t.Fatalf("phantom seq %v", err)
	}
	mine, err := db.ListSteps(ctx, owner, StepFilter{Mine: true, Limit: 50})
	if err != nil || len(mine) != 1 || mine[0].ID != "run-note" {
		t.Fatalf("mine %+v %v", mine, err)
	}
	team, err := db.ListSteps(ctx, owner, StepFilter{Team: true, Limit: 50})
	if err != nil || len(team) != 0 {
		t.Fatalf("hidden team list %+v %v", team, err)
	}
	other, err := db.EnsureUserOrg(ctx, "other@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AnnotateFrame(ctx, other, "run-note", 1, "nope", "mcp"); err != ErrNotFound {
		t.Fatalf("cross org annotate %v", err)
	}
}

func TestRecordCommandAttachesToTheKeyAndOrdersByTime(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	plain, _, err := db.CreateKey(ctx, owner, "agent", []string{ScopeRead, ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	key, err := db.ResolveKey(ctx, plain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.LatestActiveRun(ctx, key); err != ErrNoActiveRun {
		t.Fatalf("empty active run %v", err)
	}
	if err := db.InsertRun(ctx, key, RunMeta{
		ID: "run-a", OwnerEmail: key.Email, Name: "first", CreatedAt: "2026-04-01T00:00:00Z", Visibility: "private",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, key, RunMeta{
		ID: "run-b", OwnerEmail: key.Email, Name: "second", CreatedAt: "2026-04-02T00:00:00Z", Visibility: "private",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkFinal(ctx, key, "run-b"); err != nil {
		t.Fatal(err)
	}
	active, err := db.LatestActiveRun(ctx, key)
	if err != nil || active != "run-a" {
		t.Fatalf("active %q %v", active, err)
	}
	exit1 := 0
	dur1 := 40
	if _, err := db.RecordCommand(ctx, key, CommandInput{
		RunID: "run-a", Command: "git status", Cwd: "/repo", Shell: "bash",
		ExitCode: &exit1, StartedAt: "2026-04-01T00:00:02Z", DurationMS: &dur1,
	}); err != nil {
		t.Fatal(err)
	}
	exit2 := 1
	if _, err := db.RecordCommand(ctx, key, CommandInput{
		RunID: "run-a", Command: "make", StartedAt: "2026-04-01T00:00:01Z", ExitCode: &exit2,
	}); err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUserOrg(ctx, "other@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordCommand(ctx, other, CommandInput{RunID: "run-a", Command: "nope", StartedAt: "2026-04-01T00:00:03Z"}); err != ErrNotFound {
		t.Fatalf("cross org %v", err)
	}
	got, err := db.ListCommands(ctx, key.OrgID, "run-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Command != "make" || got[1].Command != "git status" {
		t.Fatalf("order %+v", got)
	}
	if got[0].ExitCode == nil || *got[0].ExitCode != 1 || got[1].Cwd != "/repo" || got[1].DurationMS == nil || *got[1].DurationMS != 40 {
		t.Fatalf("fields %+v %+v", got[0], got[1])
	}
	found, err := db.SearchRuns(ctx, key, "make", "", "", "", 10)
	if err != nil || len(found) != 1 || found[0].ID != "run-a" {
		t.Fatalf("search %+v %v", found, err)
	}
	for i := 0; i < CommandPerSecond; i++ {
		if _, err := db.AllowCommand(ctx, key); err != nil {
			t.Fatalf("allow %d %v", i, err)
		}
	}
	if _, err := db.AllowCommand(ctx, key); err != ErrLimited {
		t.Fatalf("eleventh command %v", err)
	}
}

func TestPreV4KeyDeletesOnlyRunsItCreated(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	plain, info, err := db.CreateKey(ctx, owner, "old-writer", []string{ScopeRead, ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.ExecContext(ctx, `UPDATE api_keys SET created_by_email = '' WHERE id = ?`, info.ID); err != nil {
		t.Fatal(err)
	}
	key, err := db.ResolveKey(ctx, plain)
	if err != nil || key.Email != "" || key.KeyID != info.ID {
		t.Fatalf("blank creator %+v %v", key, err)
	}
	org, err := db.Org(ctx, key.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	ownID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	if err := db.InsertRun(ctx, key, RunMeta{ID: ownID, OwnerEmail: org.OwnerEmail, Name: "from key", Visibility: "private", CreatedAt: "2026-09-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	own, err := db.GetRun(ctx, key, ownID)
	if err != nil || own.KeyID != key.KeyID || own.OwnerEmail != org.OwnerEmail {
		t.Fatalf("stored %+v %v", own, err)
	}
	otherID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	if err := db.InsertRun(ctx, owner, RunMeta{ID: otherID, OwnerEmail: owner.Email, Name: "session", Visibility: "private", CreatedAt: "2026-09-02T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	other, err := db.GetRun(ctx, owner, otherID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteRun(ctx, key, other); !errors.Is(err, ErrScope) {
		t.Fatalf("other run %v", err)
	}
	movedID := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	if err := db.InsertRun(ctx, key, RunMeta{ID: movedID, OwnerEmail: "ada@example.com", Name: "reassigned", Visibility: "private", CreatedAt: "2026-09-03T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	moved, err := db.GetRun(ctx, key, movedID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteRun(ctx, key, moved); !errors.Is(err, ErrScope) {
		t.Fatalf("reassigned owner %v", err)
	}
	readPlain, readInfo, err := db.CreateKey(ctx, owner, "old-reader", []string{ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.ExecContext(ctx, `UPDATE api_keys SET created_by_email = '' WHERE id = ?`, readInfo.ID); err != nil {
		t.Fatal(err)
	}
	reader, err := db.ResolveKey(ctx, readPlain)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteRun(ctx, reader, own); !errors.Is(err, ErrScope) {
		t.Fatalf("read key %v", err)
	}
	if err := db.DeleteRun(ctx, key, own); err != nil {
		t.Fatal(err)
	}
	who, at, n, err := db.LastAudit(ctx, key.OrgID, "delete_step", ownID)
	if err != nil || who != "key:"+key.KeyID || at == "" || n != 0 {
		t.Fatalf("audit %q %s %d %v", who, at, n, err)
	}
	if _, err := db.GetRun(ctx, owner, ownID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("run remained %v", err)
	}
}

func TestBackfillEmptyRunOwner(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	plain, _, err := db.CreateKey(ctx, owner, "daemon", []string{ScopeRead, ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	key, err := db.ResolveKey(ctx, plain)
	if err != nil {
		t.Fatal(err)
	}
	if key.Email != owner.Email {
		t.Fatalf("key creator %q", key.Email)
	}
	ada, err := db.EnsureUserOrg(ctx, "ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddMember(ctx, ada.OrgID, "bea@example.com", "owner"); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, key, RunMeta{ID: "known-key", OwnerEmail: "", CreatedAt: "2026-08-01T00:00:00Z", Visibility: "private"}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, ada, RunMeta{ID: "two-owners", OwnerEmail: "", CreatedAt: "2026-08-02T00:00:00Z", Visibility: "private"}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertRun(ctx, owner, RunMeta{ID: "sole-owner", OwnerEmail: "", CreatedAt: "2026-08-03T00:00:00Z", Visibility: "private"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.ExecContext(ctx, ownerBackfill); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetRun(ctx, key, "known-key")
	if err != nil || got.OwnerEmail != owner.Email {
		t.Fatalf("key creator backfill %+v %v", got, err)
	}
	got, err = db.GetRun(ctx, ada, "two-owners")
	if err != nil || got.OwnerEmail != "" {
		t.Fatalf("two owners should stay empty %+v %v", got, err)
	}
	got, err = db.GetRun(ctx, owner, "sole-owner")
	if err != nil || got.OwnerEmail != owner.Email {
		t.Fatalf("sole owner backfill %+v %v", got, err)
	}
}

func TestResolveKeyWaitsForAWriter(t *testing.T) {
	db := newTestDB(t)
	plain := "cdp-test-token-0123456789abcdef"
	if err := db.ImportPlainKey(context.Background(), SeedOrgID, "imported-shared-token", plain, []string{ScopeRead, ScopeWrite}); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	errc := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				errc <- nil
				return
			default:
			}
			tx, err := db.sql.Begin()
			if err != nil {
				errc <- err
				return
			}
			if _, err := tx.Exec(`UPDATE orgs SET name = 'held' WHERE id = ?`, SeedOrgID); err != nil {
				tx.Rollback()
				errc <- err
				return
			}
			if err := tx.Commit(); err != nil {
				errc <- err
				return
			}
		}
	}()
	deadline := time.Now().Add(500 * time.Millisecond)
	var lookups int
	for time.Now().Before(deadline) {
		if _, err := db.ResolveKey(context.Background(), plain); err != nil {
			close(stop)
			t.Fatal(err)
		}
		lookups++
	}
	close(stop)
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if lookups < 10 {
		t.Fatalf("only %d lookups", lookups)
	}
}

func TestDedupeTraceEventsCollapsesCursorDuplicateThoughts(t *testing.T) {
	base := time.Date(2026, 11, 22, 1, 51, 50, 311_566_080, time.UTC)
	dup := base.Add(28 * time.Millisecond)
	later := base.Add(12 * time.Second)
	got := DedupeTraceEvents([]TraceEvent{
		{ID: "t1a", Kind: "thought", Ts: base.Format(time.RFC3339Nano), TsUnix: base.UnixNano(), DurationMS: 2944, Model: "grok-4.7", Text: "Let me read the main README and key docs."},
		{ID: "t1b", Kind: "thought", Ts: dup.Format(time.RFC3339Nano), TsUnix: dup.UnixNano(), DurationMS: 2944, Model: "grok-4.7-xhigh-fast", Text: "Let me read the main README and key docs."},
		{ID: "tc1", Kind: "tool_call", Ts: base.Add(3 * time.Second).Format(time.RFC3339Nano), TsUnix: base.Add(3 * time.Second).UnixNano(), ToolName: "Read"},
		{ID: "t2", Kind: "thought", Ts: later.Format(time.RFC3339Nano), TsUnix: later.UnixNano(), DurationMS: 750, Model: "grok-4.7-xhigh-fast", Text: "Let me read the main README and key docs."},
	})
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3: %+v", len(got), got)
	}
	if got[0].Kind != "thought" || got[0].Model != "grok-4.7-xhigh-fast" || got[0].DurationMS != 2944 {
		t.Fatalf("got[0] = %+v, want merged grok-4.7-xhigh-fast thought", got[0])
	}
	if got[2].Kind != "thought" || got[2].DurationMS != 750 {
		t.Fatalf("got[2] = %+v, want distinct later thought preserved", got[2])
	}
}

func TestRunsWithoutHumanPromptAreBackgroundTasks(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "meta.db")
	db, err := Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Foreground prompt run stays foreground.
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "fg-1", OwnerEmail: owner.Email, Prompt: "push", SessionID: "sess-1",
		Visibility: "private", CreatedAt: "2026-11-22T22:49:30Z", Finalized: true,
	}); err != nil {
		t.Fatal(err)
	}
	fg1, err := db.GetRun(ctx, owner, "fg-1")
	if err != nil || fg1.IsBackground {
		t.Fatalf("fg-1 = %+v, err=%v; want IsBackground=false", fg1, err)
	}

	// 2. Run without a human prompt defaults to IsBackground=true and links to fg-1.
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "bg-promptless", OwnerEmail: owner.Email, Prompt: "", SessionID: "sess-1",
		Visibility: "private", CreatedAt: "2026-11-22T23:01:36Z", Finalized: true,
	}); err != nil {
		t.Fatal(err)
	}
	bgP, err := db.GetRun(ctx, owner, "bg-promptless")
	if err != nil || !bgP.IsBackground || bgP.BackgroundKind != "" || bgP.PreviousRunID != "fg-1" {
		t.Fatalf("bg-promptless = %+v, err=%v; want IsBackground=true, BackgroundKind=\"\", PreviousRunID=fg-1", bgP, err)
	}

	// 3. Subsequent foreground prompt run chains directly to fg-1, skipping bg-promptless.
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "fg-2", OwnerEmail: owner.Email, Prompt: "Create a gemini branch, push and merge", SessionID: "sess-1",
		Visibility: "private", CreatedAt: "2026-11-22T23:01:38Z", Finalized: true,
	}); err != nil {
		t.Fatal(err)
	}
	fg2, err := db.GetRun(ctx, owner, "fg-2")
	if err != nil || fg2.IsBackground || fg2.PreviousRunID != "fg-1" {
		t.Fatalf("fg-2 = %+v, err=%v; want IsBackground=false, PreviousRunID=fg-1", fg2, err)
	}

	// 4. Promptless run receiving a human prompt via SetStepPrompt promotes to foreground,
	// whereas an explicitly background run stays background.
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "late-prompt", OwnerEmail: owner.Email, Prompt: "", SessionID: "sess-1",
		Visibility: "private", CreatedAt: "2026-11-22T23:05:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	promoted, err := db.SetStepPrompt(ctx, owner, PromptUpdate{
		RunID: "late-prompt", Prompt: "Follow-up prompt", SessionID: "sess-1",
	})
	if err != nil || promoted.IsBackground || promoted.PreviousRunID != "fg-2" {
		t.Fatalf("promoted = %+v, err=%v; want IsBackground=false, PreviousRunID=fg-2", promoted, err)
	}

	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "explicit-bg", OwnerEmail: owner.Email, IsBackground: true, SessionID: "sess-1",
		Visibility: "private", CreatedAt: "2026-11-22T23:06:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	stillBg, err := db.SetStepPrompt(ctx, owner, PromptUpdate{
		RunID: "explicit-bg", Prompt: "npm run test", SessionID: "sess-1",
	})
	if err != nil || !stillBg.IsBackground || stillBg.BackgroundKind != "background" {
		t.Fatalf("stillBg = %+v, err=%v; want IsBackground=true, BackgroundKind=background", stillBg, err)
	}

	// 5. Simulate legacy pre-migration rows (is_background=0 with empty prompt and chained fg)
	// and verify reopening/migrating repairs both is_background and the foreground chain.
	if _, err := db.sql.Exec(`
		INSERT INTO runs (id, org_id, owner_email, name, source, visibility, discoverability, share_id, screen_w, screen_h, created_at, created_unix, finalized, prompt, session_id, previous_run_id, is_background, background_kind)
		VALUES
			('leg-fg-1', ?, ?, 'First', 'otel', 'private', 'hidden', '', 0, 0, '2026-11-20T10:00:00Z', 100, 1, 'First human prompt', 'sess-leg', '', 0, ''),
			('leg-no-prompt', ?, ?, '', 'otel', 'private', 'hidden', '', 0, 0, '2026-11-20T10:01:00Z', 200, 1, '', 'sess-leg', 'leg-fg-1', 0, ''),
			('leg-fg-2', ?, ?, 'Second', 'otel', 'private', 'hidden', '', 0, 0, '2026-11-20T10:02:00Z', 300, 1, 'Second human prompt', 'sess-leg', 'leg-no-prompt', 0, ''),
			('leg-trace-prompt', ?, ?, '', 'otel', 'private', 'hidden', '', 0, 0, '2026-11-20T10:03:00Z', 400, 1, '', 'sess-leg', 'leg-fg-2', 0, '')`,
		owner.OrgID, owner.Email, owner.OrgID, owner.Email, owner.OrgID, owner.Email, owner.OrgID, owner.Email); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertTraceEvents(ctx, owner, []TraceEvent{{
		ID: "ev-leg-up", RunID: "leg-trace-prompt", Kind: "user_prompt",
		Ts: "2026-11-20T10:03:00Z", TsUnix: 400, Text: "Recovered human prompt",
	}}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	db2, err := Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	legNoPrompt, err := db2.GetRun(ctx, owner, "leg-no-prompt")
	if err != nil || !legNoPrompt.IsBackground {
		t.Fatalf("leg-no-prompt after migrate = %+v, err=%v; want IsBackground=true", legNoPrompt, err)
	}
	legFg2, err := db2.GetRun(ctx, owner, "leg-fg-2")
	if err != nil || legFg2.IsBackground || legFg2.PreviousRunID != "leg-fg-1" {
		t.Fatalf("leg-fg-2 after migrate = %+v, err=%v; want IsBackground=false, PreviousRunID=leg-fg-1", legFg2, err)
	}
	legTracePrompt, err := db2.GetRun(ctx, owner, "leg-trace-prompt")
	if err != nil || legTracePrompt.IsBackground || legTracePrompt.Prompt != "Recovered human prompt" {
		t.Fatalf("leg-trace-prompt after migrate = %+v, err=%v; want IsBackground=false, Prompt='Recovered human prompt'", legTracePrompt, err)
	}
}

func TestUIScopeRejectedAndLegacyRowsStripped(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	if owner.Has("ui") {
		t.Fatal("human session principal should not carry retired ui scope")
	}

	if _, ok := ValidKeyScopes([]string{"ui"}); ok {
		t.Fatal("ValidKeyScopes accepted retired ui scope")
	}
	if _, ok := ValidKeyScopes([]string{"runs:read ui"}); ok {
		t.Fatal("ValidKeyScopes accepted retired ui scope alongside runs:read")
	}
	if got, ok := ValidKeyScopes([]string{"runs:read runs:write", "runs:read"}); !ok || len(got) != 2 || got[0] != ScopeRead || got[1] != ScopeWrite {
		t.Fatalf("ValidKeyScopes = %v %v", got, ok)
	}
	if _, ok := ValidKeyScopes([]string{"runs:read", "bogus"}); ok {
		t.Fatal("ValidKeyScopes accepted unknown scope")
	}

	// Pre-existing DB row with only retired "ui" scope fails resolution.
	uiOnlyPlain, _, err := db.CreateKey(ctx, owner, "legacy-ui-only", []string{"ui"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveKey(ctx, uiOnlyPlain); err != ErrNotFound {
		t.Fatalf("ResolveKey on legacy ui-only key = %v, want ErrNotFound", err)
	}

	// Pre-existing DB row with "runs:read runs:write ui" keeps valid scopes and strips "ui".
	mixedPlain, mixedInfo, err := db.CreateKey(ctx, owner, "legacy-rw-ui", []string{ScopeRead, ScopeWrite, "ui"})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := db.ResolveKey(ctx, mixedPlain)
	if err != nil {
		t.Fatalf("ResolveKey on legacy rw+ui key = %v", err)
	}
	if resolved.Session || resolved.KeyID != mixedInfo.ID || !resolved.Has(ScopeRead) || !resolved.Has(ScopeWrite) || resolved.Has("ui") {
		t.Fatalf("unexpected resolved legacy mixed principal: %+v", resolved)
	}
}

func TestAPIKeysCannotMintTokens(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	if !owner.CanMintTokens() {
		t.Fatal("expected human session principal to allow minting tokens")
	}
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID: "run-tok-guard", OwnerEmail: owner.Email, Name: "guard", CreatedAt: "2026-11-24T00:00:00Z", Source: "daemon",
	}); err != nil {
		t.Fatal(err)
	}

	writePlain, writeInfo, err := db.CreateKey(ctx, owner, "writer", []string{ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	readPlain, _, err := db.CreateKey(ctx, owner, "reader", []string{ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	rwPlain, _, err := db.CreateKey(ctx, owner, "rw-scopes", []string{ScopeRead, ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	const legacyPlain = "legacy-shared-token-0123456789"
	if err := db.ImportPlainKey(ctx, owner.OrgID, "legacy", legacyPlain, []string{ScopeRead, ScopeWrite}); err != nil {
		t.Fatal(err)
	}
	upPlain, _, err := db.CreateUploadToken(ctx, owner, "run-tok-guard", time.Minute)
	if err != nil || !strings.HasPrefix(upPlain, "up_") {
		t.Fatalf("human session CreateUploadToken = %q, %v", upPlain, err)
	}

	writeP, err := db.ResolveKey(ctx, writePlain)
	if err != nil {
		t.Fatal(err)
	}
	readP, err := db.ResolveKey(ctx, readPlain)
	if err != nil {
		t.Fatal(err)
	}
	rwP, err := db.ResolveKey(ctx, rwPlain)
	if err != nil {
		t.Fatal(err)
	}
	legacyP, err := db.ResolveKey(ctx, legacyPlain)
	if err != nil {
		t.Fatal(err)
	}
	upP, err := db.ResolveUploadToken(ctx, upPlain)
	if err != nil {
		t.Fatal(err)
	}

	for name, p := range map[string]Principal{
		"write":          writeP,
		"read":           readP,
		"rw-bearer":      rwP,
		"legacy":         legacyP,
		"upload-sub-tok": upP,
	} {
		if p.CanMintTokens() {
			t.Fatalf("%s principal unexpectedly has CanMintTokens=true: %+v", name, p)
		}
		if _, _, err := db.CreateKey(ctx, p, "escalate", []string{ScopeRead}); err != ErrScope {
			t.Fatalf("%s CreateKey = %v, want ErrScope", name, err)
		}
		if err := db.RevokeKey(ctx, p, writeInfo.ID); err != ErrScope {
			t.Fatalf("%s RevokeKey = %v, want ErrScope", name, err)
		}
		if _, _, err := db.CreateUploadToken(ctx, p, "run-tok-guard", time.Minute); err != ErrScope {
			t.Fatalf("%s CreateUploadToken = %v, want ErrScope", name, err)
		}
	}
}
