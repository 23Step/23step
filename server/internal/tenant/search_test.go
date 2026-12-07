package tenant

import (
	"context"
	"strings"
	"testing"
)

func TestStepSearchSQLite(t *testing.T) {
	db := newTestDB(t)
	exerciseStepSearch(t, db, "konrad@23step.com", "bea@23step.com")
	// A database from before FTS existed is rebuilt from its rows.
	ctx := context.Background()
	for _, s := range searchSources {
		for _, stmt := range []string{
			`DROP TRIGGER ` + s.fts + `_ai`, `DROP TRIGGER ` + s.fts + `_ad`, `DROP TRIGGER ` + s.fts + `_au`, `DROP TABLE ` + s.fts,
		} {
			if _, err := db.sql.ExecContext(ctx, stmt); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	bea, err := db.PrincipalForEmail(ctx, "bea@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	found, err := db.ListSteps(ctx, bea, StepFilter{Query: "flaky", Limit: 50})
	if err != nil || len(found) != 1 || found[0].ID != "s-trace" {
		t.Fatalf("after rebuild %v %v", runIDs(found), err)
	}
}

func TestPostgresStepSearch(t *testing.T) {
	db := openRuntime(t, "step23_search")
	exerciseStepSearch(t, db, "ada@example.com", "bea@example.com")
}

func TestSearchTerms(t *testing.T) {
	got := SearchTerms("  Fix  fix the ++ login-page  'x' \"y\" -excluded has:errors ")
	want := []string{"Fix", "the", "login-page", "'x'", "y"}
	if len(got) != len(want) {
		t.Fatalf("terms %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("terms %q", got)
		}
	}
	if q := pgTSQuery([]string{`it's`, `server.go`, `zürich`}); q != `('it' <-> 's':*) & ('server' <-> 'go':*) & 'zürich':*` {
		t.Fatalf("tsquery %s", q)
	}
	if q := pgTSQueryTerm(`checkout tax`, false); q != `('checkout' <-> 'tax')` {
		t.Fatalf("exact tsquery %s", q)
	}
	if q := pgTSQueryTerm(`tax`, false); q != `'tax'` {
		t.Fatalf("exact single tsquery %s", q)
	}
	if q := ftsQuery([]string{`say "hi"`}); q != `"say ""hi"""*` {
		t.Fatalf("fts %s", q)
	}
	if q := ftsExactPhraseExpr(`checkout tax`); q != `"checkout tax"` {
		t.Fatalf("fts exact %s", q)
	}
}

func TestSearchQuerySyntaxSQLiteAndPostgresCompile(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "ada@23step.com", []string{"bea@23step.com"}); err != nil {
		t.Fatal(err)
	}
	ada, err := db.PrincipalForEmail(ctx, "ada@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	bea, err := db.PrincipalForEmail(ctx, "bea@23step.com")
	if err != nil {
		t.Fatal(err)
	}
	tm, err := db.CreateTeam(ctx, ada, "Core")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.AddTeamMember(ctx, ada, tm.ID, ada.Email)
	_ = db.AddTeamMember(ctx, ada, tm.ID, bea.Email)

	mustInsert := func(p Principal, r RunMeta, team bool) {
		t.Helper()
		if err := db.InsertRun(ctx, p, r); err != nil {
			t.Fatal(err)
		}
		if team {
			if err := db.SetDiscoverability(ctx, p, r.ID, DiscTeam); err != nil {
				t.Fatal(err)
			}
		}
	}

	mustInsert(ada, RunMeta{
		ID: "q-exact", OwnerEmail: ada.Email, Name: "Exact tax run",
		Prompt: "Fix the checkout tax calculation for HTTPServer", Visibility: "team",
		SessionID: "sess-alpha", ConversationID: "conv-alpha", SessionTitle: "Checkout Tax Overhaul",
		GitRepo: "KonradJanica/23step.com", GitBranch: "feat/tax-exact", Hostname: "mac-m4.local",
		CreatedAt: "2026-07-01T00:00:00Z", Finalized: true,
	}, true)
	mustInsert(ada, RunMeta{
		ID: "q-prefix", OwnerEmail: ada.Email, Name: "Taxation hyphen run",
		Prompt: "Refactor checkout-fee and checkout taxation rules for httpserver", Visibility: "team",
		SessionID: "sess-beta", ConversationID: "conv-beta", SessionTitle: "Taxation Cleanup",
		GitRepo: "KonradJanica/payments", GitBranch: "main", Hostname: "linux-01.internal",
		CreatedAt: "2026-07-02T00:00:00Z", Finalized: true, Killed: true,
	}, true)
	mustInsert(bea, RunMeta{
		ID: "q-cmd", OwnerEmail: bea.Email, Name: "Deploy payments",
		Prompt: "Run syntax check and restart payments", Visibility: "team",
		SessionID: "sess-gamma", ConversationID: "conv-gamma", SessionTitle: "Ops Rollout",
		AgentName: "deployer", AgentRole: "Release Ops",
		GitRepo: "KonradJanica/infra", GitBranch: "release/v2", Hostname: "ops-box.internal",
		IsBackground: true, BackgroundKind: "subagent",
		CreatedAt: "2026-07-03T00:00:00Z", Finalized: false,
	}, true)

	if err := db.InsertTraceEvents(ctx, ada, []TraceEvent{
		{ID: "qte-1", RunID: "q-exact", Kind: "assistant_response", Ts: "2026-07-01T00:00:01Z", TsUnix: 1, Harness: "claude-code", Model: "claude-sonnet-4-5", Text: "Updated tax_rounding.go with exit_code: 1 guard"},
		{ID: "qte-2", RunID: "q-exact", Kind: "tool_call", Ts: "2026-07-01T00:00:02Z", TsUnix: 2, Harness: "claude-code", Model: "claude-sonnet-4-5", ToolName: "read_file", Args: `{"path":"internal/api/server.go"}`, Result: "ok"},
		{ID: "qte-3", RunID: "q-prefix", Kind: "thought", Ts: "2026-07-02T00:00:01Z", TsUnix: 3, Harness: "codex", Model: "gpt-5", Text: "Checking checkout_spec.rb and exit_code: 10"},
		{ID: "qte-4", RunID: "q-prefix", Kind: "tool_call", Ts: "2026-07-02T00:00:02Z", TsUnix: 4, Harness: "codex", Model: "gpt-5", ToolName: "bash", Args: `{"cmd":"go test ./..."}`, Status: "error"},
	}); err != nil {
		t.Fatal(err)
	}
	exitOne := 1
	if _, err := db.RecordCommand(ctx, bea, CommandInput{
		RunID: "q-cmd", Command: "kubectl rollout restart deploy/payments --port=9222",
		Cwd: "/srv/payments", Shell: "zsh", ExitCode: &exitOne,
		StartedAt: "2026-07-03T00:00:01Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, bea, "q-cmd", 1, "Chrome", "https://grafana.example.com/d/latency", "Latency dashboard", "alert panel", "daemon", ""); err != nil {
		t.Fatal(err)
	}

	list := func(q string, promptsOnly bool) []string {
		t.Helper()
		runs, err := db.ListSteps(ctx, ada, StepFilter{Query: q, PromptsOnly: promptsOnly, Limit: 50, IncludeEmpty: true})
		if err != nil {
			t.Fatalf("ListSteps(%q): %v", q, err)
		}
		return runIDs(runs)
	}
	expect := func(label, q string, promptsOnly bool, want ...string) {
		t.Helper()
		got := list(q, promptsOnly)
		if len(got) != len(want) {
			t.Fatalf("%s (%q): got %v want %v", label, q, got, want)
		}
		for _, w := range want {
			if !hasID(got, w) {
				t.Fatalf("%s (%q): got %v want %v", label, q, got, want)
			}
		}
	}

	// 1. Exact phrase matching with quotes vs unquoted prefix matching.
	expect("unquoted prefix matches tax + taxation", `tax`, false, "q-exact", "q-prefix")
	expect("exact quoted word rejects taxation & syntax", `"tax"`, false, "q-exact")
	expect("exact quoted phrase matches space-separated only", `"checkout tax"`, false, "q-exact")
	expect("exact quoted hyphenated phrase", `"checkout-fee"`, false, "q-prefix")
	expect("exact quoted space does not match hyphen", `"checkout fee"`, false)
	expect("exact quoted punctuation boundary exit_code: 1 vs 10", `"exit_code: 1"`, false, "q-exact")
	expect("exact quoted flag with double-dash", `"--port=9222"`, false, "q-cmd")
	expect("unquoted double-dash flag is not negation", `--port=9222`, false, "q-cmd")
	expect("exact quoted path", `"internal/api/server.go"`, false, "q-exact")
	expect("exact quoted wrong word order fails", `"tax checkout"`, false)
	expect("exact quoted cross-column does not match", `"Exact tax run Fix"`, false)

	// 2. Case-sensitive exact match.
	expect("case-sensitive uppercase", `case:"HTTPServer"`, false, "q-exact")
	expect("case-sensitive lowercase", `case:"httpserver"`, false, "q-prefix")
	expect("case-sensitive mismatch", `case:"HttpServer"`, false)

	// 3. Boolean OR, AND, NOT, unary -, and grouping (...).
	expect("OR operator", `"checkout tax" OR rollout`, false, "q-exact", "q-cmd")
	expect("negation excludes matching run", `checkout -taxation`, false, "q-exact")
	expect("negated quoted phrase", `checkout -"checkout tax"`, false, "q-prefix")
	expect("NOT keyword", `checkout NOT "checkout-fee"`, false, "q-exact")
	expect("parenthesized OR with AND", `(taxation OR rollout) -killed`, false, "q-prefix", "q-cmd")
	expect("parenthesized OR with negated field", `(taxation OR rollout) -is:killed`, false, "q-cmd")
	expect("cross-event AND inside one run", `prompt:calculation tool:read_file`, false, "q-exact")
	expect("standalone negation", `-checkout`, false, "q-cmd")

	// 4. Wildcards.
	expect("trailing wildcard", `tax*`, false, "q-exact", "q-prefix")
	expect("leading wildcard", `*_spec.rb`, false, "q-prefix")
	expect("interior wildcard", `deploy/*payments`, false, "q-cmd")
	expect("interior wildcard with prefix", `checkout*rb`, false, "q-prefix")

	// 5. Field qualifiers.
	expect("prompt field", `prompt:"checkout tax"`, false, "q-exact")
	expect("response field", `response:tax_rounding`, false, "q-exact")
	expect("thought field", `thought:checkout_spec`, false, "q-prefix")
	expect("tool field", `tool:read_file`, false, "q-exact")
	expect("grouped tool field", `tool:(read_file OR bash)`, false, "q-exact", "q-prefix")
	expect("negated tool field", `checkout -tool:bash`, false, "q-exact")
	expect("args field", `args:"server.go"`, false, "q-exact")
	expect("cmd field", `cmd:kubectl`, false, "q-cmd")
	expect("cwd field", `cwd:/srv/payments`, false, "q-cmd")
	expect("url field", `url:grafana`, false, "q-cmd")
	expect("window field", `window:"Latency dashboard"`, false, "q-cmd")
	expect("note field", `note:"alert panel"`, false, "q-cmd")
	expect("session field by ID", `session:sess-alpha`, false, "q-exact")
	expect("direct session ID without prefix", `sess-alpha`, false, "q-exact")
	expect("conv field", `conv:conv-beta`, false, "q-prefix")
	expect("repo field", `repo:payments`, false, "q-prefix")
	expect("branch field", `branch:"feat/tax-exact"`, false, "q-exact")
	expect("host field", `host:mac-m4`, false, "q-exact")
	expect("author field", `author:bea@23step.com`, false, "q-cmd")
	expect("harness field", `harness:codex`, false, "q-prefix")
	expect("model field", `model:claude-sonnet-4-5`, false, "q-exact")
	expect("agent field", `agent:deployer`, false, "q-cmd")
	expect("has:errors", `has:errors`, false, "q-prefix", "q-cmd")
	expect("has:screenshots", `has:screenshots`, false, "q-cmd")
	expect("is:running", `is:running`, false, "q-cmd")
	expect("is:killed", `is:killed`, false, "q-prefix")
	expect("is:background", `is:background`, false, "q-cmd")
	expect("in:prompts modifier", `in:prompts checkout`, false, "q-exact", "q-prefix")
	expect("in:prompts skips response", `in:prompts tax_rounding`, false)

	// 6. Malformed / tricky syntax never errors or panics.
	for _, tricky := range []string{
		`"unclosed quote`,
		`((checkout OR`,
		`checkout OR`,
		`OR checkout`,
		`-`,
		`""`,
		`foo(42)`,
		`https://grafana.example.com/d/latency`,
		`unknownfield:foo`,
		`NOT`,
		`AND OR NOT`,
		`***`,
	} {
		if _, err := db.ListSteps(ctx, ada, StepFilter{Query: tricky, Limit: 20, IncludeEmpty: true}); err != nil {
			t.Fatalf("tricky query %q returned error: %v", tricky, err)
		}
	}

	// 7. SearchHits respects field qualifiers, exact quotes, and excludes negated terms.
	runsExact, _ := db.ListSteps(ctx, ada, StepFilter{Query: `tool:read_file`, Limit: 20, IncludeEmpty: true})
	toolHits, err := db.SearchHits(ctx, ada, runsExact, `tool:read_file`, false)
	if err != nil {
		t.Fatal(err)
	}
	if h := toolHits["q-exact"]; h.Kind != "tool_call" || h.Field != "tool_name" || h.Text != "read_file" {
		t.Fatalf("expected tool_call/tool_name hit for tool:read_file, got %+v", h)
	}
	repoRuns, _ := db.ListSteps(ctx, ada, StepFilter{Query: `repo:payments`, Limit: 20, IncludeEmpty: true})
	repoHits, err := db.SearchHits(ctx, ada, repoRuns, `repo:payments`, false)
	if err != nil {
		t.Fatal(err)
	}
	if h := repoHits["q-prefix"]; h.Kind != "session" || h.Field != "git_repo" {
		t.Fatalf("expected session/git_repo hit for repo:payments, got %+v", h)
	}
	// Verify Postgres SQL compiler output uses GIN search_tsv, exact tsquery without :*, and strpos for case:.
	pgDB := &DB{postgres: true}
	sqExact, ok := parseStepQuery(`"checkout tax" -flaky case:"HTTPServer" tool:read_file`)
	if !ok {
		t.Fatal("expected parseStepQuery ok")
	}
	pgSQL, pgArgs := pgDB.stepMatch(sqExact, false)
	if !strings.Contains(pgSQL, `search_tsv @@ to_tsquery('simple', ?)`) || !strings.Contains(pgSQL, `NOT (`) || !strings.Contains(pgSQL, `strpos(`) {
		t.Fatalf("unexpected postgres SQL: %s", pgSQL)
	}
	foundExactTSQ := false
	for _, a := range pgArgs {
		if s, ok := a.(string); ok && s == `('checkout' <-> 'tax')` {
			foundExactTSQ = true
			break
		}
	}
	if !foundExactTSQ {
		t.Fatalf("expected exact pg tsquery ('checkout' <-> 'tax') in args %v", pgArgs)
	}
}

func exerciseStepSearch(t *testing.T, db *DB, owner, mate string) {
	t.Helper()
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, owner, []string{mate}); err != nil {
		t.Fatal(err)
	}
	ada, err := db.PrincipalForEmail(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	bea, err := db.PrincipalForEmail(ctx, mate)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUserOrg(ctx, "cy@elsewhere.example")
	if err != nil {
		t.Fatal(err)
	}
	tm, err := db.CreateTeam(ctx, ada, "Core")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddTeamMember(ctx, ada, tm.ID, ada.Email); err != nil {
		t.Fatal(err)
	}
	if err := db.AddTeamMember(ctx, ada, tm.ID, bea.Email); err != nil {
		t.Fatal(err)
	}
	insert := func(p Principal, id, name, prompt, vis string, team bool, created string) {
		t.Helper()
		if err := db.InsertRun(ctx, p, RunMeta{ID: id, OwnerEmail: p.Email, Name: name, Prompt: prompt, Visibility: vis, CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
		if team {
			if err := db.SetDiscoverability(ctx, p, id, DiscTeam); err != nil {
				t.Fatal(err)
			}
		}
	}
	insert(ada, "s-prompt", "", "Refactor the billing webhook handler", "team", true, "2026-06-01T00:00:00Z")
	insert(ada, "s-trace", "Checkout work", "", "team", true, "2026-06-02T00:00:00Z")
	insert(ada, "s-hidden", "", "billing secret plan", "private", false, "2026-06-03T00:00:00Z")
	insert(bea, "s-cmd", "", "", "private", false, "2026-06-04T00:00:00Z")
	insert(other, "s-other", "", "billing for another org", "team", true, "2026-06-05T00:00:00Z")
	if err := db.InsertTraceEvents(ctx, ada, []TraceEvent{
		{ID: "te-1", RunID: "s-trace", Kind: "user_prompt", Ts: "2026-06-02T00:00:01Z", TsUnix: 1, Text: "Find the flaky checkout test"},
		{ID: "te-2", RunID: "s-trace", Kind: "assistant_response", Ts: "2026-06-02T00:00:02Z", TsUnix: 2, Text: "I fixed checkout_spec.rb by waiting for the spinner"},
		{ID: "te-3", RunID: "s-trace", Kind: "tool_call", Ts: "2026-06-02T00:00:03Z", TsUnix: 3, ToolName: "read_file", Args: `{"path":"internal/api/server.go"}`},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordCommand(ctx, bea, CommandInput{RunID: "s-cmd", Command: "kubectl rollout restart deploy/payments", Cwd: "/srv", StartedAt: "2026-06-04T00:00:01Z"}); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, bea, "s-cmd", 1, "Google-chrome", "https://grafana.example.com/d/latency", "Latency dashboard", "", "daemon", ""); err != nil {
		t.Fatal(err)
	}

	list := func(p Principal, f StepFilter) []string {
		t.Helper()
		f.Limit = 50
		f.IncludeEmpty = true
		runs, err := db.ListSteps(ctx, p, f)
		if err != nil {
			t.Fatalf("%+v: %v", f, err)
		}
		return runIDs(runs)
	}
	expect := func(label string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v want %v", label, got, want)
		}
		for _, w := range want {
			if !hasID(got, w) {
				t.Fatalf("%s: got %v want %v", label, got, want)
			}
		}
	}
	expect("prompt", list(bea, StepFilter{Query: "billing"}), "s-prompt")
	expect("owner sees own private", list(ada, StepFilter{Query: "billing"}), "s-prompt", "s-hidden")
	expect("prefix words", list(bea, StepFilter{Query: "bill WEBHOOK"}), "s-prompt")
	expect("every word must match", list(bea, StepFilter{Query: "billing flaky"}))
	expect("user prompt event", list(bea, StepFilter{Query: "flaky"}), "s-trace")
	expect("assistant response", list(bea, StepFilter{Query: "checkout_spec"}), "s-trace")
	expect("tool args", list(bea, StepFilter{Query: "server.go"}), "s-trace")
	expect("command", list(bea, StepFilter{Query: "rollout payments", Mine: true}), "s-cmd")
	expect("frame url", list(bea, StepFilter{Query: "grafana.example.com"}), "s-cmd")
	expect("team view", list(bea, StepFilter{Query: "rollout", Team: true}))
	expect("team by author", list(bea, StepFilter{Query: "billing", Team: true, Author: owner}), "s-prompt")
	expect("prompts only", list(bea, StepFilter{Query: "checkout", PromptsOnly: true}), "s-trace")
	expect("prompts only skips responses", list(bea, StepFilter{Query: "spinner", PromptsOnly: true}))
	expect("responses in everything", list(bea, StepFilter{Query: "spinner"}), "s-trace")
	expect("other org", list(other, StepFilter{Query: "flaky"}))
	expect("punctuation", list(bea, StepFilter{Query: "++"}))

	if _, err := db.SetStepPrompt(ctx, ada, PromptUpdate{RunID: "s-prompt", Prompt: "Rename the invoices job"}); err != nil {
		t.Fatal(err)
	}
	expect("old prompt after update", list(bea, StepFilter{Query: "webhook"}))
	expect("new prompt after update", list(bea, StepFilter{Query: "invoices"}), "s-prompt")

	found, err := db.SearchRuns(ctx, bea, "latency", "chrome", "grafana", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	expect("search runs filters", runIDs(found), "s-cmd")
	found, err = db.SearchRuns(ctx, bea, "", "chrome", "", "nope", 50)
	if err != nil {
		t.Fatal(err)
	}
	expect("search runs same frame", runIDs(found))

	runs, err := db.ListSteps(ctx, bea, StepFilter{Query: "server.go", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := db.SearchHits(ctx, bea, runs, "server.go", false)
	if err != nil {
		t.Fatal(err)
	}
	if h := hits["s-trace"]; h.Kind != "tool_call" || h.Field != "args" {
		t.Fatalf("tool hit %+v", h)
	}
	runs, _ = db.ListSteps(ctx, bea, StepFilter{Query: "checkout", Limit: 50})
	hits, err = db.SearchHits(ctx, bea, runs, "checkout", false)
	if err != nil {
		t.Fatal(err)
	}
	if h := hits["s-trace"]; h.Kind != "user_prompt" || h.Text != "Find the flaky checkout test" {
		t.Fatalf("prompt hit ranks first %+v", h)
	}
	runs, _ = db.ListSteps(ctx, bea, StepFilter{Query: "rollout", Limit: 50})
	hits, err = db.SearchHits(ctx, bea, runs, "rollout", false)
	if err != nil {
		t.Fatal(err)
	}
	if h := hits["s-cmd"]; h.Kind != "command" {
		t.Fatalf("command hit %+v", h)
	}
	runs, _ = db.ListSteps(ctx, bea, StepFilter{Query: "invoices", Limit: 50})
	hits, _ = db.SearchHits(ctx, bea, runs, "invoices", false)
	if h := hits["s-prompt"]; h.Kind != "prompt" {
		t.Fatalf("run prompt hit %+v", h)
	}

	authors, err := db.StepAuthors(ctx, bea, true)
	if err != nil || len(authors) != 1 || authors[0] != owner {
		t.Fatalf("team authors %v %v", authors, err)
	}
	authors, err = db.StepAuthors(ctx, bea, false)
	if err != nil || len(authors) != 2 {
		t.Fatalf("authors %v %v", authors, err)
	}

	run, err := db.GetRun(ctx, bea, "s-cmd")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteRun(ctx, bea, run); err != nil {
		t.Fatal(err)
	}
	expect("deleted", list(bea, StepFilter{Query: "rollout"}))
}

func TestHostnameStorageBackfillAndSearch(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if err := db.EnsureSeed(ctx, "konrad@23step.com", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := db.PrincipalForEmail(ctx, "konrad@23step.com")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Direct run hostname + non-clobbering SetRunHostname.
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID:         "h-run",
		OwnerEmail: owner.Email,
		Name:       "Direct host run",
		Prompt:     "Deploy preview",
		Hostname:   "macbook-m4.local",
		Visibility: "private",
		CreatedAt:  "2026-06-10T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if updated, err := db.SetRunHostname(ctx, owner, "h-run", "other-host.local"); err != nil || updated {
		t.Fatalf("SetRunHostname overwrote existing hostname: updated=%v err=%v", updated, err)
	}
	gotRun, err := db.GetRun(ctx, owner, "h-run")
	if err != nil || gotRun.Hostname != "macbook-m4.local" {
		t.Fatalf("GetRun hostname = %q, err = %v", gotRun.Hostname, err)
	}

	// 2. Backfill empty run hostname from trace, command, and frame_meta.
	if err := db.InsertRun(ctx, owner, RunMeta{
		ID:         "h-trace",
		OwnerEmail: owner.Email,
		Prompt:     "Trace backfill",
		Visibility: "private",
		CreatedAt:  "2026-06-10T00:01:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertTraceEvents(ctx, owner, []TraceEvent{{
		ID:       "hte-1",
		RunID:    "h-trace",
		Kind:     "tool_call",
		Ts:       "2026-06-10T00:01:01Z",
		TsUnix:   10,
		ToolName: "bash",
		Hostname: "trace-worker-01.internal",
	}}); err != nil {
		t.Fatal(err)
	}
	gotTraceRun, err := db.GetRun(ctx, owner, "h-trace")
	if err != nil || gotTraceRun.Hostname != "trace-worker-01.internal" {
		t.Fatalf("trace backfilled hostname = %q, err = %v", gotTraceRun.Hostname, err)
	}

	if err := db.InsertRun(ctx, owner, RunMeta{
		ID:         "h-cmd",
		OwnerEmail: owner.Email,
		Prompt:     "Command backfill",
		Visibility: "private",
		CreatedAt:  "2026-06-10T00:02:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordCommand(ctx, owner, CommandInput{
		RunID:     "h-cmd",
		Command:   "uname -n",
		Hostname:  "cmd-runner-02.internal",
		StartedAt: "2026-06-10T00:02:01Z",
	}); err != nil {
		t.Fatal(err)
	}
	cmds, err := db.ListCommands(ctx, owner.OrgID, "h-cmd")
	if err != nil || len(cmds) != 1 || cmds[0].Hostname != "cmd-runner-02.internal" {
		t.Fatalf("ListCommands hostname = %+v, err = %v", cmds, err)
	}

	if err := db.InsertRun(ctx, owner, RunMeta{
		ID:         "h-frame",
		OwnerEmail: owner.Email,
		Prompt:     "Frame hostname search",
		Visibility: "private",
		CreatedAt:  "2026-06-10T00:03:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.IndexFrame(ctx, owner, "h-frame", 1, "Chrome", "https://example.com", "Example", "", "extension", "", "browser-kiosk-03.internal"); err != nil {
		t.Fatal(err)
	}

	// 3. Simulate an older SQLite FTS5 table missing `hostname` and verify migrate() rebuilds it cleanly.
	for _, stmt := range []string{
		`DROP TRIGGER ` + searchRuns.fts + `_ai`,
		`DROP TRIGGER ` + searchRuns.fts + `_ad`,
		`DROP TRIGGER ` + searchRuns.fts + `_au`,
		`DROP TABLE ` + searchRuns.fts,
		`CREATE VIRTUAL TABLE ` + searchRuns.fts + ` USING fts5(run_id UNINDEXED, name, prompt, description)`,
	} {
		if _, err := db.sql.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatalf("migrate rebuild stale FTS: %v", err)
	}

	// 4. Full-text search + SearchHits across all 4 hostname sources.
	for _, tc := range []struct {
		query   string
		wantID  string
		wantHit string
	}{
		{query: "macbook-m4.local", wantID: "h-run", wantHit: "hostname"},
		{query: "trace-worker-01", wantID: "h-trace", wantHit: "hostname"},
		{query: "cmd-runner-02", wantID: "h-cmd", wantHit: "hostname"},
		{query: "browser-kiosk-03", wantID: "h-frame", wantHit: "frame"},
	} {
		found, err := db.ListSteps(ctx, owner, StepFilter{Query: tc.query, Limit: 20, IncludeEmpty: true})
		if err != nil {
			t.Fatalf("ListSteps(%q): %v", tc.query, err)
		}
		if len(found) != 1 || found[0].ID != tc.wantID {
			t.Fatalf("ListSteps(%q) = %v, want [%s]", tc.query, runIDs(found), tc.wantID)
		}
		if found[0].Hostname == "" {
			t.Fatalf("ListSteps(%q) hydrated empty Hostname on %+v", tc.query, found[0])
		}
		hits, err := db.SearchHits(ctx, owner, found, tc.query, false)
		if err != nil {
			t.Fatalf("SearchHits(%q): %v", tc.query, err)
		}
		hit, ok := hits[tc.wantID]
		if !ok || (hit.Kind != tc.wantHit && hit.Field != "hostname") {
			t.Fatalf("SearchHits(%q) = %+v, want %s/hostname", tc.query, hit, tc.wantHit)
		}
	}
}
