package reconcile_test

import (
	"context"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/23Step/23step/server/internal/api"
	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
	"github.com/23Step/23step/cli/pkg/reconcile"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	recTestToken    = "reconcile-test-shared-token-123456"
	recTestMediaKey = "reconcile-test-media-key-0123456789abcdef"
	recTestOwner    = "konradjanica@23step.com"
	recTestHost     = "macbook-pro-test"
)

func encodeProtoVarint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, b|0x80)
		} else {
			out = append(out, b)
			return out
		}
	}
}

func encodeProtoBytes(field int, payload []byte) []byte {
	if len(payload) == 0 {
		return nil
	}
	tag := encodeProtoVarint(uint64(field<<3 | 2))
	ln := encodeProtoVarint(uint64(len(payload)))
	out := make([]byte, 0, len(tag)+len(ln)+len(payload))
	out = append(out, tag...)
	out = append(out, ln...)
	out = append(out, payload...)
	return out
}

func encodeProtoStr(field int, s string) []byte {
	return encodeProtoBytes(field, []byte(s))
}

func buildTestAgyRawSummary(repoSlug, branch, wsURI, parentCID, agType, agRole string) []byte {
	var ws []byte
	ws = append(ws, encodeProtoStr(1, wsURI)...)
	if repoSlug != "" {
		ws = append(ws, encodeProtoBytes(3, encodeProtoStr(1, repoSlug))...)
	}
	ws = append(ws, encodeProtoStr(4, branch)...)

	var cfg []byte
	cfg = append(cfg, encodeProtoStr(5, parentCID)...)
	cfg = append(cfg, encodeProtoStr(7, wsURI)...)
	if agType != "" || agRole != "" {
		var sub []byte
		sub = append(sub, encodeProtoStr(1, agType)...)
		sub = append(sub, encodeProtoStr(2, agRole)...)
		cfg = append(cfg, encodeProtoBytes(8, sub)...)
	}

	var top []byte
	top = append(top, encodeProtoBytes(9, ws)...)
	top = append(top, encodeProtoBytes(17, cfg)...)
	return top
}

func createFakeGitRepo(t *testing.T, dir, remoteURL, branch string) {
	t.Helper()
	gitDir := filepath.Join(dir, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := "[remote \"origin\"]\n\turl = " + remoteURL + "\n"
	if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

func grokBlobFilename(sliceKey string) string {
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(sliceKey))
	return strings.ToLower(enc) + ".blob"
}

func TestMultiHarnessReconcilerEndToEndAndIdempotency(t *testing.T) {
	ctx := context.Background()
	localStoreDir := t.TempDir()
	srv, err := api.New(api.Config{
		Token:            recTestToken,
		MediaKey:         recTestMediaKey,
		Storage:          "local",
		LocalDir:         localStoreDir,
		OwnerEmail:       recTestOwner,
		SessionSecret:    "reconcile-session-secret-0123456789",
		StaleRunTimeout:  -1,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	accountsDB, err := tenant.Open("sqlite", filepath.Join(localStoreDir, "meta.db"))
	if err != nil {
		t.Fatalf("open tenant db: %v", err)
	}
	t.Cleanup(func() { _ = accountsDB.Close() })

	// Mint a write-only OTEL API key (runs:write only, NO runs:read) to verify reconciler works with hook keys!
	pAdmin := tenant.Principal{
		UserID:  "owner",
		OrgID:   tenant.SeedOrgID,
		Email:   recTestOwner,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}
	writeOnlyPlain, _, err := accountsDB.CreateKey(ctx, pAdmin, "otel-write-only", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	t1 := now.Add(-4 * time.Minute)
	t2 := now.Add(-3 * time.Minute)
	t3 := now.Add(-2 * time.Minute)

	// Fake workspace git repository on disk for Cursor & Claude git metadata resolution.
	fakeRepoDir := filepath.Join(t.TempDir(), "23step.com")
	createFakeGitRepo(t, fakeRepoDir, "git@github.com:KonradJanica/23step.com.git", "feat/reconciler")

	// =========================================================================
	// 1. Seed Antigravity DB + Brain Transcript (plus pre-existing open hook run!)
	// =========================================================================
	cl := client.New(ts.URL, writeOnlyPlain)
	agyConvID := "agy-main-conv-1"
	agySubConvID := "agy-sub-conv-1"

	// Simulate an open run created earlier by a live Antigravity hook before title/stop arrived,
	// with prompt + thought already recorded by the hook (so reconciler must NOT duplicate them!).
	hookCreated, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		Hostname:  recTestHost,
		ScreenW:   1280,
		ScreenH:   720,
		Scale:     1,
		Prompt:    "Audit reconciliation consistency",
		SessionID: "gemini-agent-" + agyConvID,
		Source:    "otel",
	})
	if err != nil {
		t.Fatalf("CreateRun hook seed: %v", err)
	}
	pWrite, err := accountsDB.ResolveKey(ctx, writeOnlyPlain)
	if err != nil {
		t.Fatal(err)
	}
	if err := accountsDB.InsertTraceEvents(ctx, pWrite, []tenant.TraceEvent{
		{
			ID:          otelmap.EventID(hookCreated.RunID, "hookspan1", "user_prompt", t1.Format(time.RFC3339Nano)),
			OrgID:       pWrite.OrgID,
			RunID:       hookCreated.RunID,
			Kind:        "user_prompt",
			Ts:          t1.Format(time.RFC3339Nano),
			TsUnix:      t1.UnixNano(),
			Harness:     "gemini",
			Hostname:    recTestHost,
			Text:        "Audit reconciliation consistency",
			SpanID:      "hookspan1",
		},
		{
			ID:          otelmap.EventID(hookCreated.RunID, "hookspan2", "thought", t1.Add(time.Second).Format(time.RFC3339Nano)),
			OrgID:       pWrite.OrgID,
			RunID:       hookCreated.RunID,
			Kind:        "thought",
			Ts:          t1.Add(time.Second).Format(time.RFC3339Nano),
			TsUnix:      t1.Add(time.Second).UnixNano(),
			Harness:     "gemini",
			Hostname:    recTestHost,
			Text:        "Checking SQLite WAL mode and event deduplication.",
			InputTokens: 400,
			OutputTokens: 80,
			TotalTokens: 480,
			SpanID:      "hookspan2",
		},
	}); err != nil {
		t.Fatalf("InsertTraceEvents seed: %v", err)
	}

	agyDir := t.TempDir()
	agyDBPath := filepath.Join(agyDir, "conversation_summaries.db")
	agyBrainDir := filepath.Join(agyDir, "brain")
	{
		db, err := sql.Open("sqlite", agyDBPath)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT,
			step_count INTEGER,
			last_modified_time TEXT,
			workspace_uris TEXT,
			status TEXT,
			agent_name TEXT,
			parent_conversation_id TEXT,
			nesting_depth INTEGER,
			not_fully_idle INTEGER,
			killed INTEGER,
			last_user_input_step_index INTEGER,
			raw_summary BLOB
		)`)
		if err != nil {
			t.Fatal(err)
		}
		mainRaw := buildTestAgyRawSummary("KonradJanica/23step.com", "feat/agy-db", "file://"+fakeRepoDir, "", "self", "Coordinator")
		_, err = db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			agyConvID, "Consistent Session Reconciliation", 4, t2.Format(time.RFC3339Nano),
			`["file://`+fakeRepoDir+`"]`, "CASCADE_RUN_STATUS_IDLE", "self", "", 0, 0, 0, 1, mainRaw)
		if err != nil {
			t.Fatal(err)
		}
		subRaw := buildTestAgyRawSummary("KonradJanica/23step.com", "feat/agy-db", "file://"+fakeRepoDir, agyConvID, "research", "DB Schema Researcher")
		_, err = db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			agySubConvID, "", 2, t2.Add(10*time.Second).Format(time.RFC3339Nano),
			`["file://`+fakeRepoDir+`"]`, "CASCADE_RUN_STATUS_IDLE", "research", agyConvID, 1, 0, 0, 1, subRaw)
		if err != nil {
			t.Fatal(err)
		}
		_ = db.Close()

		// Write Antigravity JSONL transcripts (including a Stripe secret to verify redaction!).
		mainLogDir := filepath.Join(agyBrainDir, agyConvID, ".system_generated", "logs")
		if err := os.MkdirAll(mainLogDir, 0o755); err != nil {
			t.Fatal(err)
		}
		fakeStripe := strings.Join([]string{"sk", "live", "ABCDEF1234567890"}, "_")
		mainJSONL := strings.Join([]string{
			`{"step_index":1,"type":"USER_INPUT","status":"DONE","created_at":"` + t1.Format(time.RFC3339Nano) + `","content":"<USER_REQUEST>\nAudit reconciliation consistency\n</USER_REQUEST>"}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + t1.Add(2*time.Second).Format(time.RFC3339Nano) + `","thinking":"Checking SQLite WAL mode and event deduplication.","tool_calls":[{"id":"tc_agy_1","name":"read_file","args":{"Path":"internal/reconcile/reconcile.go"}}]}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + t2.Format(time.RFC3339Nano) + `","content":"Verified! Secret ` + fakeStripe + ` must be redacted."}`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(mainLogDir, "transcript.jsonl"), []byte(mainJSONL), 0o644); err != nil {
			t.Fatal(err)
		}

		subLogDir := filepath.Join(agyBrainDir, agySubConvID, ".system_generated", "logs")
		if err := os.MkdirAll(subLogDir, 0o755); err != nil {
			t.Fatal(err)
		}
		subJSONL := strings.Join([]string{
			`{"step_index":1,"type":"USER_INPUT","status":"DONE","created_at":"` + t1.Add(5*time.Second).Format(time.RFC3339Nano) + `","content":"Inspect Cursor state.vscdb tables"}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + t2.Add(10*time.Second).Format(time.RFC3339Nano) + `","content":"Found composerHeaders and cursorDiskKV."}`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(subLogDir, "transcript.jsonl"), []byte(subJSONL), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// =========================================================================
	// 2. Seed Cursor `state.vscdb` + `conversation-search.db` + `workspace.json`
	// =========================================================================
	cursorRoot := t.TempDir()
	cursorGlobal := filepath.Join(cursorRoot, "User", "globalStorage")
	cursorWS := filepath.Join(cursorRoot, "User", "workspaceStorage", "ws-cursor-1")
	if err := os.MkdirAll(cursorGlobal, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cursorWS, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cursorWS, "workspace.json"), []byte(`{"folder":"file://`+fakeRepoDir+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cursorStateDB := filepath.Join(cursorGlobal, "state.vscdb")
	cursorSearchDB := filepath.Join(cursorGlobal, "conversation-search.db")
	cursorCompID := "cursor-comp-aborted-1"
	cursorCloudID := "bc-cloud-agent-99"
	{
		sdb, err := sql.Open("sqlite", cursorStateDB)
		if err != nil {
			t.Fatal(err)
		}
		_, err = sdb.Exec(`
			CREATE TABLE composerHeaders (
				composerId TEXT PRIMARY KEY,
				workspaceId TEXT,
				createdAt INTEGER,
				lastUpdatedAt INTEGER,
				isArchived INTEGER,
				isSubagent INTEGER,
				recency INTEGER,
				checkpointAt INTEGER,
				value TEXT,
				subagentTypeName TEXT
			);
			CREATE TABLE remoteAgentHeaders (
				sessionId TEXT PRIMARY KEY,
				hostKey TEXT,
				updatedAtMs INTEGER,
				value TEXT
			);
			CREATE TABLE cursorDiskKV (
				key TEXT UNIQUE,
				value BLOB
			);
		`)
		if err != nil {
			t.Fatal(err)
		}
		_, err = sdb.Exec(`INSERT INTO composerHeaders VALUES (?, ?, ?, ?, 0, 0, 0, 0, ?, '')`,
			cursorCompID, "ws-cursor-1", t1.UnixMilli(), t2.UnixMilli(), `{"name":"Refactor Cursor Bubble Reader"}`)
		if err != nil {
			t.Fatal(err)
		}
		compData := map[string]any{
			"composerId":          cursorCompID,
			"name":                "Refactor Cursor Bubble Reader",
			"status":              "aborted",
			"generatingBubbleIds": []string{},
			"lastUpdatedAt":       t2.UnixMilli(),
			"modelConfig":         map[string]any{"modelName": "claude-4.5-sonnet"},
		}
		compRaw, _ := json.Marshal(compData)
		convHdrs := []map[string]any{
			{"bubbleId": "b1", "type": 1, "createdAt": t1.Format(time.RFC3339Nano)},
			{"bubbleId": "b2", "type": 2, "createdAt": t1.Add(3 * time.Second).Format(time.RFC3339Nano), "startedAtMs": t1.Add(3 * time.Second).UnixMilli(), "completedAtMs": t1.Add(4 * time.Second).UnixMilli(), "grouping": map[string]any{"thinkingDurationMs": 850}},
		}
		hdrsRaw, _ := json.Marshal(convHdrs)
		b1Raw, _ := json.Marshal(map[string]any{
			"bubbleId":  "b1",
			"type":      1,
			"text":      "Scan cursorDiskKV with indexed key range",
			"createdAt": t1.Format(time.RFC3339Nano),
		})
		b2Raw, _ := json.Marshal(map[string]any{
			"bubbleId":  "b2",
			"type":      2,
			"thinking":  map[string]any{"text": "Using key >= prefix: and key < prefix; avoids full table scan."},
			"text":      "Implemented B-tree range scan before user stopped.",
			"createdAt": t1.Add(3 * time.Second).Format(time.RFC3339Nano),
			"tokenCount": map[string]any{
				"inputTokens":  1200,
				"outputTokens": 300,
			},
			"toolFormerData": map[string]any{
				"name":   "read_file",
				"status": "completed",
				"params": map[string]any{"path": "cursor.go"},
				"result": "package reconcile",
			},
		})
		for _, kv := range []struct {
			k string
			v []byte
		}{
			{"composerData:" + cursorCompID, compRaw},
			{"composerConvHeaders:" + cursorCompID, hdrsRaw},
			{"bubbleId:" + cursorCompID + ":b1", b1Raw},
			{"bubbleId:" + cursorCompID + ":b2", b2Raw},
		} {
			if _, err := sdb.Exec(`INSERT INTO cursorDiskKV (key, value) VALUES (?, ?)`, kv.k, kv.v); err != nil {
				t.Fatal(err)
			}
		}
		_ = sdb.Close()

		srDB, err := sql.Open("sqlite", cursorSearchDB)
		if err != nil {
			t.Fatal(err)
		}
		_, err = srDB.Exec(`CREATE TABLE conversations (
			fts_rowid INTEGER PRIMARY KEY,
			source TEXT,
			scope TEXT,
			id TEXT,
			title TEXT,
			branches TEXT,
			updated_at INTEGER,
			is_archived INTEGER
		)`)
		if err != nil {
			t.Fatal(err)
		}
		_, err = srDB.Exec(`INSERT INTO conversations VALUES (1, 'local', '', ?, 'Refactor Cursor Bubble Reader', '["feat/cursor-range"]', ?, 0)`,
			cursorCompID, t2.UnixMilli())
		if err != nil {
			t.Fatal(err)
		}
		// Pre-seed a Cloud Agent run on the server with missing title & branch to verify conversation-search.db enriches & finalizes it!
		cloudSeed, cerr := cl.CreateRun(ctx, contract.CreateRunRequest{
			Hostname:  recTestHost,
			ScreenW:   1280,
			ScreenH:   720,
			Scale:     1,
			Prompt:    "Background PR lint fix",
			SessionID: "cursor-agent-" + cursorCloudID,
			Source:    "otel",
		})
		if cerr != nil {
			t.Fatal(cerr)
		}
		// Backdate cloudSeed to t1 (4m ago) to simulate an orphaned open cloud agent run.
		rawMetaDB, derr := sql.Open("sqlite", filepath.Join(localStoreDir, "meta.db"))
		if derr != nil {
			t.Fatal(derr)
		}
		_, _ = rawMetaDB.Exec(`UPDATE runs SET created_at = ?, created_unix = ? WHERE id = ?`, t1.Format(time.RFC3339Nano), t1.UnixNano(), cloudSeed.RunID)
		_ = rawMetaDB.Close()
		_, err = srDB.Exec(`INSERT INTO conversations VALUES (2, 'cloud-cache', '', ?, 'Cloud Agent: Fix Lint Warnings', '["cloud/lint-fix"]', ?, 0)`,
			cursorCloudID, t2.UnixMilli())
		if err != nil {
			t.Fatal(err)
		}
		_ = srDB.Close()
	}

	// =========================================================================
	// 3. Seed Claude Code `~/.claude/projects/<proj>/<session>.jsonl`
	// =========================================================================
	claudeRoot := t.TempDir()
	claudeProj := filepath.Join(claudeRoot, "-Users-test-23step")
	if err := os.MkdirAll(claudeProj, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeSessionID := "claude-sess-42"
	claudeJSONL := strings.Join([]string{
		`{"type":"summary","sessionId":"` + claudeSessionID + `","summary":"Claude Reconciler Verification"}`,
		`{"type":"user","sessionId":"` + claudeSessionID + `","uuid":"u1","timestamp":"` + t1.Format(time.RFC3339Nano) + `","cwd":"` + fakeRepoDir + `","gitBranch":"feat/claude-sync","message":{"role":"user","content":"Verify Claude JSONL deduplication"}}`,
		// Streaming partial assistant line 1 (thinking) and line 2 (tool_use) sharing message.id = msg_cl_1:
		`{"type":"assistant","sessionId":"` + claudeSessionID + `","uuid":"a1","timestamp":"` + t1.Add(2*time.Second).Format(time.RFC3339Nano) + `","cwd":"` + fakeRepoDir + `","gitBranch":"feat/claude-sync","message":{"id":"msg_cl_1","role":"assistant","model":"claude-opus-4-6","stop_reason":"tool_use","usage":{"input_tokens":500,"cache_read_input_tokens":1000,"output_tokens":120},"content":[{"type":"thinking","thinking":"Inspecting JSONL lines."},{"type":"tool_use","id":"toolu_01","name":"Bash","input":{"command":"go test ./..."}}]}}`,
		`{"type":"user","sessionId":"` + claudeSessionID + `","uuid":"u2","timestamp":"` + t1.Add(4*time.Second).Format(time.RFC3339Nano) + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01","content":"PASS","is_error":false}]}}`,
		`{"type":"assistant","sessionId":"` + claudeSessionID + `","uuid":"a2","timestamp":"` + t2.Format(time.RFC3339Nano) + `","message":{"id":"msg_cl_2","role":"assistant","model":"claude-opus-4-6","stop_reason":"end_turn","usage":{"input_tokens":600,"cache_read_input_tokens":1100,"output_tokens":90},"content":[{"type":"text","text":"All Claude tests passed cleanly."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(claudeProj, claudeSessionID+".jsonl"), []byte(claudeJSONL), 0o644); err != nil {
		t.Fatal(err)
	}

	// =========================================================================
	// 4. Seed Grok Bot `sand-client-persistence/*.blob` (Base32 filenames)
	// =========================================================================
	grokDir := filepath.Join(t.TempDir(), "sand-client-persistence")
	if err := os.MkdirAll(grokDir, 0o755); err != nil {
		t.Fatal(err)
	}
	grokConvID := "grok-conv-77"
	grokSpawnedBC := "bc-grok-spawned-1"
	{
		rosterBlob := map[string]any{
			"schemaVersion": 1,
			"value": map[string]any{
				"rows": []map[string]any{
					{
						"id":          grokConvID,
						"title":       "Grok Bot Multi-Agent Sync",
						"name":        "Grok Architect",
						"description": "System Architect",
						"updatedAt":   t3.UnixMilli(),
					},
				},
			},
		}
		rRaw, _ := json.Marshal(rosterBlob)
		if err := os.WriteFile(filepath.Join(grokDir, grokBlobFilename("sand.client.slice.account.acct1.roster.last-roster")), rRaw, 0o644); err != nil {
			t.Fatal(err)
		}

		// Real Grok Bot transcript schema: human prompt (`kind=message, role=user`),
		// cache echo (`fromAgent` with same requestId), cloud-agent card, and bot send-message reply.
		transcriptBlob := map[string]any{
			"schemaVersion": 1,
			"value": map[string]any{
				"entries": []map[string]any{
					{
						"id":          "t0u",
						"kind":        "message",
						"role":        "user",
						"seq":         1,
						"timestampMs": t2.UnixMilli(),
						"clientNonce": "nonce-grok-1",
						"requestId":   "req-grok-1",
						"content":     "Spawn cloud agent and summarize status",
					},
					{
						"id":          "ge2",
						"kind":        "message",
						"seq":         2,
						"timestampMs": t2.UnixMilli() + 5,
						"requestId":   "req-grok-1",
						"role":        "user",
						"fromAgent":   map[string]any{"id": "5dfa042f-49f9-41ae-bd52-fe69287bfd3c", "name": "Systems Engineer"},
						"content":     "Spawn cloud agent and summarize status",
					},
					{
						"id":          "t0s0",
						"kind":        "send-message",
						"seq":         3,
						"timestampMs": t2.Add(2 * time.Second).UnixMilli(),
						"requestId":   "req-grok-1",
						"message":     map[string]any{"type": "cursor-agent", "bcId": grokSpawnedBC, "title": "Fix flaky test"},
					},
					{
						"id":          "t0s1",
						"kind":        "send-message",
						"seq":         4,
						"timestampMs": t3.UnixMilli(),
						"requestId":   "req-grok-1b",
						"message":     map[string]any{"type": "text", "content": "Cloud agent finished and status is green."},
					},
				},
			},
		}
		tRaw, _ := json.Marshal(transcriptBlob)
		if err := os.WriteFile(filepath.Join(grokDir, grokBlobFilename("sand.client.slice.account.acct1.transcript.replicas."+grokConvID)), tRaw, 0o644); err != nil {
			t.Fatal(err)
		}

		cloudBlob := map[string]any{
			"schemaVersion": 1,
			"value": map[string]any{
				"entries": []map[string]any{
					{
						"bcId": grokSpawnedBC,
						"info": map[string]any{
							"bcId":        grokSpawnedBC,
							"status":      "finished",
							"name":        "Fix flaky test",
							"prompt":      "Investigate and fix flaky test in CI",
							"branchName":  "grok/fix-flake",
							"updatedAtMs": t3.UnixMilli(),
						},
					},
				},
			},
		}
		cRaw, _ := json.Marshal(cloudBlob)
		if err := os.WriteFile(filepath.Join(grokDir, grokBlobFilename("sand.client.slice.account.acct1.cloud-agents.infos")), cRaw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// =========================================================================
	// Execute Pass 1 of reconcile.RunOnce
	// =========================================================================
	recStateDir := t.TempDir()
	opt := reconcile.Options{
		API:              ts.URL,
		Token:            writeOnlyPlain,
		Hostname:         recTestHost,
		StateDir:         recStateDir,
		Lookback:         30 * time.Minute,
		Hermetic:         true,
		AgySummaryDB:     agyDBPath,
		AgyBrainDir:      agyBrainDir,
		CursorStateDB:    cursorStateDB,
		CursorSearchDB:   cursorSearchDB,
		ClaudeProjectsDir: claudeRoot,
		GrokBotDir:       grokDir,
	}

	stats1, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("RunOnce pass 1 failed: %v", err)
	}
	if stats1.SessionsInspected < 6 {
		t.Fatalf("expected >= 6 sessions inspected across 4 harnesses, got %+v", stats1)
	}
	if stats1.RunsFinalized < 2 {
		t.Fatalf("expected stuck Antigravity + Cursor cloud seed runs to be finalized, got %+v", stats1)
	}

	// Verify 1: Antigravity main run was finalized, enriched with title/repo/branch/role,
	// missing steps backfilled WITHOUT duplicating hook's user_prompt or thought, and secret redacted!
	agyRun, err := accountsDB.GetRun(ctx, pAdmin, hookCreated.RunID)
	if err != nil {
		t.Fatalf("GetRun agy: %v", err)
	}
	if !agyRun.Finalized {
		t.Fatalf("expected Antigravity stuck run %s to be finalized", agyRun.ID)
	}
	if agyRun.SessionTitle != "Consistent Session Reconciliation" || agyRun.GitRepo != "KonradJanica/23step.com" || agyRun.GitBranch != "feat/agy-db" || agyRun.AgentRole != "Coordinator" {
		t.Fatalf("unexpected Antigravity metadata: %+v", agyRun)
	}
	agyTraces, err := accountsDB.ListTraceEvents(ctx, pAdmin.OrgID, agyRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(agyTraces) != 4 {
		t.Fatalf("expected exactly 4 deduplicated trace events (prompt, thought, tool_call, assistant_response), got %d: %+v", len(agyTraces), agyTraces)
	}
	lastResp := agyTraces[len(agyTraces)-1]
	if strings.Contains(lastResp.Text, strings.Join([]string{"sk", "live", "ABCDEF1234567890"}, "_")) || !lastResp.Redacted {
		t.Fatalf("expected Stripe secret in reconciled assistant_response to be redacted, got %q (redacted=%v)", lastResp.Text, lastResp.Redacted)
	}

	// Verify Antigravity subagent run was created as background and linked via PreviousRunID to agyRun.ID!
	agySubRuns, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, "gemini-agent-"+agySubConvID, agySubConvID)
	if err != nil || len(agySubRuns) != 1 {
		t.Fatalf("expected 1 Antigravity subagent run, got %v (err=%v)", agySubRuns, err)
	}
	if !agySubRuns[0].IsBackground || agySubRuns[0].PreviousRunID != agyRun.ID || agySubRuns[0].AgentRole != "DB Schema Researcher" || !agySubRuns[0].Finalized {
		t.Fatalf("unexpected Antigravity subagent run: %+v (want PreviousRunID=%s)", agySubRuns[0], agyRun.ID)
	}

	// Verify 2: Cursor aborted composer run + Cloud Agent run (`bc-...`)
	cursorRuns, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, "cursor-agent-"+cursorCompID, cursorCompID)
	if err != nil || len(cursorRuns) != 1 {
		t.Fatalf("expected 1 Cursor composer run, got %v (err=%v)", cursorRuns, err)
	}
	if !cursorRuns[0].Finalized || !cursorRuns[0].Killed || cursorRuns[0].SessionTitle != "Refactor Cursor Bubble Reader" || cursorRuns[0].GitRepo != "KonradJanica/23step.com" {
		t.Fatalf("unexpected Cursor composer run: %+v", cursorRuns[0])
	}
	cursorTraces, _ := accountsDB.ListTraceEvents(ctx, pAdmin.OrgID, cursorRuns[0].ID)
	if len(cursorTraces) != 5 { // user_prompt, thought, tool_call, tool_result, assistant_response
		t.Fatalf("expected 5 steps from Cursor bubbles, got %d: %+v", len(cursorTraces), cursorTraces)
	}

	cloudRuns, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, "cursor-agent-"+cursorCloudID, cursorCloudID)
	if err != nil || len(cloudRuns) != 1 {
		t.Fatalf("expected 1 Cursor cloud agent run, got %v (err=%v)", cloudRuns, err)
	}
	if !cloudRuns[0].Finalized || cloudRuns[0].SessionTitle != "Cloud Agent: Fix Lint Warnings" || cloudRuns[0].GitBranch != "cloud/lint-fix" {
		t.Fatalf("unexpected Cursor cloud agent run: %+v", cloudRuns[0])
	}

	// Verify 3: Claude Code run, steps, title, gitBranch, and 1x deduplicated tokens!
	claudeRuns, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, "claude-agent-"+claudeSessionID, claudeSessionID)
	if err != nil || len(claudeRuns) != 1 {
		t.Fatalf("expected 1 Claude run, got %v (err=%v)", claudeRuns, err)
	}
	if !claudeRuns[0].Finalized || claudeRuns[0].SessionTitle != "Claude Reconciler Verification" || claudeRuns[0].GitBranch != "feat/claude-sync" || claudeRuns[0].GitRepo != "KonradJanica/23step.com" {
		t.Fatalf("unexpected Claude run: %+v", claudeRuns[0])
	}
	// msg_cl_1 (500 + 1000 + 120 = 1620) + msg_cl_2 (600 + 1100 + 90 = 1790) = 3410 total tokens
	if claudeRuns[0].TotalTokens != 3410 {
		t.Fatalf("expected exact 1x Claude token sum 3410, got %d (%+v)", claudeRuns[0].TotalTokens, claudeRuns[0])
	}

	// Verify 4: Grok Bot foreground run (deduplicated user prompt!) + linked Cloud Agent!
	grokRuns, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, "grok-agent-"+grokConvID, grokConvID)
	if err != nil || len(grokRuns) != 1 {
		t.Fatalf("expected 1 deduplicated Grok Bot run, got %d (%+v, err=%v)", len(grokRuns), grokRuns, err)
	}
	if !grokRuns[0].Finalized || grokRuns[0].SessionTitle != "Grok Bot Multi-Agent Sync" || grokRuns[0].AgentRole != "System Architect" {
		t.Fatalf("unexpected Grok Bot run: %+v", grokRuns[0])
	}
	grokCloudRuns, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, "grok-cloud-"+grokSpawnedBC, grokSpawnedBC)
	if err != nil || len(grokCloudRuns) != 1 {
		t.Fatalf("expected 1 Grok-spawned cloud agent run, got %v (err=%v)", grokCloudRuns, err)
	}
	if !grokCloudRuns[0].IsBackground || grokCloudRuns[0].PreviousRunID != grokRuns[0].ID || grokCloudRuns[0].GitBranch != "grok/fix-flake" {
		t.Fatalf("expected Grok cloud agent linked to %s, got %+v", grokRuns[0].ID, grokCloudRuns[0])
	}

	// =========================================================================
	// Verify 5: Strict Idempotency (Pass 2 with state cache + Pass 3 with fresh state dir!)
	// =========================================================================
	stats2, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("RunOnce pass 2 failed: %v", err)
	}
	if stats2.SessionsSent != 0 || stats2.RunsCreated != 0 || stats2.StepsInserted != 0 {
		t.Fatalf("expected steady-state Pass 2 to send 0 unchanged sessions, got %+v", stats2)
	}

	// Wipe local reconciler state cache and force full re-submission to POST /runs/reconcile:
	// server must perform ZERO duplicate run creations, ZERO duplicate step insertions, and ZERO spurious DB updates!
	optFresh := opt
	optFresh.StateDir = t.TempDir()
	stats3, err := reconcile.RunOnce(ctx, optFresh)
	if err != nil {
		t.Fatalf("RunOnce pass 3 (fresh state) failed: %v", err)
	}
	if stats3.RunsCreated != 0 || stats3.StepsInserted != 0 || stats3.RunsFinalized != 0 || stats3.SessionsUpdated != 0 {
		t.Fatalf("expected server reconciliation to be 100%% idempotent on re-post, got %+v", stats3)
	}
}

func buildTestAgyWorkflowChildSummary(repoSlug, branch, wsURI, parentCID, agType, wfRole string) []byte {
	var ws []byte
	ws = append(ws, encodeProtoStr(1, wsURI)...)
	if repoSlug != "" {
		ws = append(ws, encodeProtoBytes(3, encodeProtoStr(1, repoSlug))...)
	}
	ws = append(ws, encodeProtoStr(4, branch)...)

	wfTC := append(encodeProtoStr(1, "toolu_wf_test"), encodeProtoStr(2, "run_workflow")...)
	var wfOrigin []byte
	wfOrigin = append(wfOrigin, encodeProtoStr(1, parentCID)...)
	wfOrigin = append(wfOrigin, append(encodeProtoVarint(2<<3|0), encodeProtoVarint(28)...)...)
	wfOrigin = append(wfOrigin, encodeProtoBytes(3, wfTC)...)
	wfOrigin = append(wfOrigin, encodeProtoStr(4, wfRole)...)
	wfMsg := append(encodeProtoBytes(1, wfOrigin), append(encodeProtoVarint(3<<3|0), encodeProtoVarint(1)...)...)

	var cfg []byte
	if agType != "" {
		cfg = append(cfg, encodeProtoBytes(4, encodeProtoStr(1, agType))...)
	}
	cfg = append(cfg, encodeProtoStr(6, parentCID)...)
	cfg = append(cfg, encodeProtoStr(7, wsURI)...)
	cfg = append(cfg, encodeProtoBytes(12, wfMsg)...)

	var top []byte
	top = append(top, encodeProtoBytes(9, ws)...)
	top = append(top, encodeProtoBytes(17, cfg)...)
	top = append(top, append(encodeProtoVarint(28<<3|0), encodeProtoVarint(8)...)...)
	return top
}

func TestReconcileBackfillsSplitWorkflowSessionsIntoParentSession(t *testing.T) {
	ctx := context.Background()
	srvDir := t.TempDir()
	srv, err := api.New(api.Config{
		Token:           recTestToken,
		MediaKey:        recTestMediaKey,
		Storage:         "local",
		LocalDir:        srvDir,
		OwnerEmail:      recTestOwner,
		SessionSecret:   "reconcile-session-secret-0123456789",
		StaleRunTimeout: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	accountsDB, err := tenant.Open("sqlite", filepath.Join(srvDir, "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accountsDB.Close() })

	pAdmin := tenant.Principal{
		UserID:  "owner",
		OrgID:   tenant.SeedOrgID,
		Email:   recTestOwner,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}
	writeKey, _, err := accountsDB.CreateKey(ctx, pAdmin, "wf-reconciler", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	cl := client.New(ts.URL, writeKey)
	t0 := time.Now().UTC().Add(-45 * time.Minute).Truncate(time.Second)

	parentConv := "e8269d8c-ff4e-4ec4-b5fe-014f46e07fbe"
	childConvs := []struct {
		cid    string
		role   string
		prompt string
	}{
		{cid: "6aa2a487-c871-451e-a540-e1a11f39f4be", role: "Review stride plugin", prompt: "You are reviewing Stride plugin of 23step."},
		{cid: "99865b04-b280-4560-9e92-442ca4c94f05", role: "Review lastlook plugin", prompt: "You are reviewing LastLook plugin of 23step."},
	}

	// Seed parent foreground run + 2 split foreground runs (is_background=false, previous_step="")
	// matching the legacy unlinked state created before workflow child linkage existed.
	parentCreated, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		Hostname:     recTestHost,
		ScreenW:      1280,
		ScreenH:      720,
		Scale:        1,
		Prompt:       "Go through all plugins and rate how useful they are",
		SessionID:    "gemini-agent-" + parentConv,
		SessionTitle: "Plugin Utility And Improvement Review",
		Source:       "otel",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Finalize(ctx, parentCreated.RunID); err != nil {
		t.Fatal(err)
	}

	var splitChildRunIDs []string
	for _, ch := range childConvs {
		cr, cerr := cl.CreateRun(ctx, contract.CreateRunRequest{
			Hostname:  recTestHost,
			ScreenW:   1280,
			ScreenH:   720,
			Scale:     1,
			Prompt:    ch.prompt,
			SessionID: "gemini-agent-" + ch.cid,
			AgentName: "research",
			Source:    "otel",
		})
		if cerr != nil {
			t.Fatal(cerr)
		}
		if _, ferr := cl.Finalize(ctx, cr.RunID); ferr != nil {
			t.Fatal(ferr)
		}
		splitChildRunIDs = append(splitChildRunIDs, cr.RunID)
	}

	// Before reconciliation, GroupRunsIntoSessions sees 3 separate sessions!
	beforeRuns, err := accountsDB.ListSteps(ctx, pAdmin, tenant.StepFilter{Kind: "all", IncludeEmpty: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(tenant.GroupRunsIntoSessions(beforeRuns)); got != 3 {
		t.Fatalf("expected 3 split sessions before reconciliation, got %d", got)
	}

	fakeRepoDir := filepath.Join(t.TempDir(), "23Step.com")
	createFakeGitRepo(t, fakeRepoDir, "git@github.com:23Step/23Step.com.git", "main")

	agyDir := t.TempDir()
	agyDBPath := filepath.Join(agyDir, "conversation_summaries.db")
	agyBrainDir := filepath.Join(agyDir, "brain")
	{
		db, err := sql.Open("sqlite", agyDBPath)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT,
			step_count INTEGER,
			last_modified_time TEXT,
			workspace_uris TEXT,
			status TEXT,
			agent_name TEXT,
			parent_conversation_id TEXT,
			nesting_depth INTEGER,
			not_fully_idle INTEGER,
			killed INTEGER,
			last_user_input_step_index INTEGER,
			raw_summary BLOB
		)`)
		if err != nil {
			t.Fatal(err)
		}
		parentRaw := buildTestAgyRawSummary("23Step/23Step.com", "main", "file://"+fakeRepoDir, "", "", "")
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, 12, ?, ?, 'CASCADE_RUN_STATUS_IDLE', '', '', 0, 0, 0, 0, ?)`,
			parentConv, "Plugin Utility And Improvement Review", t0.Add(5*time.Minute).Format(time.RFC3339Nano), `["file://`+fakeRepoDir+`"]`, parentRaw); err != nil {
			t.Fatal(err)
		}
		for idx, ch := range childConvs {
			chRaw := buildTestAgyWorkflowChildSummary("23Step/23Step.com", "main", "file://"+fakeRepoDir, parentConv, "research", ch.role)
			// Note parent_conversation_id='' and nesting_depth=0 in SQLite columns, matching Antigravity run_workflow!
			if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, '', 8, ?, ?, 'CASCADE_RUN_STATUS_IDLE', 'research', '', 0, 0, 0, -1, ?)`,
				ch.cid, t0.Add(time.Duration(idx+1)*time.Minute).Format(time.RFC3339Nano), `["file://`+fakeRepoDir+`"]`, chRaw); err != nil {
				t.Fatal(err)
			}
			chLogDir := filepath.Join(agyBrainDir, ch.cid, ".system_generated", "logs")
			if err := os.MkdirAll(chLogDir, 0o755); err != nil {
				t.Fatal(err)
			}
			chJSONL := strings.Join([]string{
				`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"` + t0.Add(time.Duration(idx+1)*time.Minute).Format(time.RFC3339Nano) + `","content":"<USER_REQUEST>\n` + ch.prompt + `\n</USER_REQUEST>"}`,
				`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + t0.Add(time.Duration(idx+2)*time.Minute).Format(time.RFC3339Nano) + `","content":"Plugin review complete."}`,
			}, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(chLogDir, "transcript.jsonl"), []byte(chJSONL), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		_ = db.Close()
	}

	// Seed a pre-v2 persisted state watermark from 1 minute ago (so sessions from 45m ago would have been
	// skipped without stateSchemaVersion=2 upgrade lookback!).
	recStateDir := t.TempDir()
	epStateFiles, _ := filepath.Glob(filepath.Join(recStateDir, "*"))
	_ = epStateFiles
	// Run an initial empty pass to write a v2 file, then downgrade schema_version to 1 with a recent LastSweepAt.
	opt := reconcile.Options{
		API:          ts.URL,
		Token:        writeKey,
		Hostname:     recTestHost,
		StateDir:     recStateDir,
		Hermetic:     true,
		AgySummaryDB: agyDBPath,
		AgyBrainDir:  agyBrainDir,
	}
	emptyOpt := opt
	emptyOpt.AgySummaryDB = "none"
	emptyOpt.AgyBrainDir = "none"
	if _, err := reconcile.RunOnce(ctx, emptyOpt); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(recStateDir, "state-*.json"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 state file, got %v", matches)
	}
	legacyState := `{"schema_version":1,"last_sweep_at":"` + time.Now().UTC().Add(-1*time.Minute).Format(time.RFC3339Nano) + `","session_digests":{"gemini-agent-` + childConvs[0].cid + `":"stale"}}`
	if err := os.WriteFile(matches[0], []byte(legacyState), 0o600); err != nil {
		t.Fatal(err)
	}

	stats, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatalf("RunOnce upgrade backfill failed: %v", err)
	}
	if stats.RunsCreated != 0 {
		t.Fatalf("expected 0 duplicate runs created during backfill, got %+v", stats)
	}

	// After reconciliation, all 3 runs must collapse into ONE SessionGroup!
	afterRuns, err := accountsDB.ListSteps(ctx, pAdmin, tenant.StepFilter{Kind: "all", IncludeEmpty: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	grouped := tenant.GroupRunsIntoSessions(afterRuns)
	if len(grouped) != 1 {
		t.Fatalf("expected 1 grouped session after workflow backfill, got %d: %+v", len(grouped), grouped)
	}
	if grouped[0].SessionID != "gemini-agent-"+parentConv || grouped[0].ForegroundCount != 1 || grouped[0].BackgroundCount != 2 || grouped[0].RunCount != 3 {
		t.Fatalf("unexpected grouped session counts: %+v", grouped[0])
	}
	for idx, rid := range splitChildRunIDs {
		gotRun, gerr := accountsDB.GetRun(ctx, pAdmin, rid)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if !gotRun.IsBackground || gotRun.BackgroundKind != "subagent" || gotRun.PreviousRunID != parentCreated.RunID {
			t.Fatalf("child[%d] not backfilled to parent %s: %+v", idx, parentCreated.RunID, gotRun)
		}
		if gotRun.SessionTitle != "Plugin Utility And Improvement Review" || gotRun.AgentRole != childConvs[idx].role {
			t.Fatalf("child[%d] missing inherited title or workflow role: %+v", idx, gotRun)
		}
	}

	// Second pass must send 0 unchanged sessions; fresh-state re-post must be 100% idempotent.
	stats2, err := reconcile.RunOnce(ctx, opt)
	if err != nil {
		t.Fatal(err)
	}
	if stats2.SessionsSent != 0 || stats2.RunsUpdated != 0 {
		t.Fatalf("expected steady-state pass 2 to send 0 sessions, got %+v", stats2)
	}
	optFresh := opt
	optFresh.StateDir = t.TempDir()
	optFresh.Lookback = 2 * time.Hour
	stats3, err := reconcile.RunOnce(ctx, optFresh)
	if err != nil {
		t.Fatal(err)
	}
	if stats3.RunsCreated != 0 || stats3.RunsUpdated != 0 || stats3.SessionsUpdated != 0 {
		t.Fatalf("expected fresh re-post to be 100%% idempotent, got %+v", stats3)
	}
}

func TestReconcilePreservesActiveLocalHookAndLiveCursorJSONLTurn(t *testing.T) {
	ctx := context.Background()
	srvDir := t.TempDir()
	srv, err := api.New(api.Config{
		Token:           recTestToken,
		MediaKey:        recTestMediaKey,
		Storage:         "local",
		LocalDir:        srvDir,
		OwnerEmail:      recTestOwner,
		SessionSecret:   "reconcile-session-secret-0123456789",
		StaleRunTimeout: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	accountsDB, err := tenant.Open("sqlite", filepath.Join(srvDir, "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accountsDB.Close() })

	pAdmin := tenant.Principal{
		UserID:  "owner",
		OrgID:   tenant.SeedOrgID,
		Email:   recTestOwner,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}
	writeKey, _, err := accountsDB.CreateKey(ctx, pAdmin, "live-cursor-otel", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	cl := client.New(ts.URL, writeKey)

	cid := "cursor-live-cli-conv-1"
	sessID := "cursor-agent-" + cid
	created, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		Hostname:  recTestHost,
		ScreenW:   1280,
		ScreenH:   720,
		Scale:     1,
		Prompt:    "Launch headless chrome and capture screenshot",
		SessionID: sessID,
		Source:    "otel",
	})
	if err != nil {
		t.Fatal(err)
	}

	projectsDir := t.TempDir()
	tpDir := filepath.Join(projectsDir, "proj-1", "agent-transcripts", cid)
	if err := os.MkdirAll(tpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tpPath := filepath.Join(tpDir, cid+".jsonl")
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	jsonl := strings.Join([]string{
		`{"role":"user","timestamp":"` + nowStr + `","message":{"content":[{"type":"text","text":"<user_query>\nLaunch headless chrome and capture screenshot\n</user_query>"}]}}`,
		`{"role":"assistant","timestamp":"` + nowStr + `","message":{"content":[{"type":"tool_use","id":"tu_1","name":"Shell","input":{"command":"echo onboarded-turn-verified"}}]}}`,
		`{"role":"user","timestamp":"` + nowStr + `","message":{"content":[{"type":"tool_result","tool_use_id":"tu_1","content":"onboarded-turn-verified\n"}]}}`,
		`{"role":"assistant","timestamp":"` + nowStr + `","message":{"content":[{"type":"text","text":"Screenshot captured and verified."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tpPath, []byte(jsonl), 0o644); err != nil {
		t.Fatal(err)
	}

	hookTmp := t.TempDir()
	convFile := filepath.Join(hookTmp, "s23-"+strings.TrimSpace(jsonNumberString(os.Getuid()))+"-conv-live1.json")
	finFalse := false
	convDoc, _ := json.Marshal(map[string]any{
		"run_id":          created.RunID,
		"session_id":      sessID,
		"conversation_id": cid,
		"finalized":       finFalse,
		"harness_pid":     os.Getpid(),
	})
	if err := os.WriteFile(convFile, convDoc, 0o600); err != nil {
		t.Fatal(err)
	}

	recState := t.TempDir()
	stats, err := reconcile.RunOnce(ctx, reconcile.Options{
		API:                  ts.URL,
		Token:                writeKey,
		Hostname:             recTestHost,
		StateDir:             recState,
		Lookback:             15 * time.Minute,
		Hermetic:             true,
		CursorTranscriptsDir: projectsDir,
		HookTempDir:          hookTmp,
	})
	if err != nil {
		t.Fatalf("RunOnce during live turn failed: %v", err)
	}
	if stats.RunsFinalized != 0 || stats.RunsCreated != 0 {
		t.Fatalf("expected 0 finalized/created runs while local hook PID is alive, got %+v", stats)
	}
	gotOpen, err := accountsDB.GetRun(ctx, pAdmin, created.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if gotOpen.Finalized {
		t.Fatalf("expected live run %s to remain open so PostFrame succeeds, got Finalized=true", created.RunID)
	}

	// Simulate turn completion (`turn_ended` written to Cursor JSONL + stop hook finalizing run):
	// subsequent reconcile MUST NOT reopen the finalized run and MUST NOT split tool_result into a 2nd run!
	if err := os.WriteFile(tpPath, []byte(jsonl+`{"type":"turn_ended","status":"success"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Finalize(ctx, created.RunID); err != nil {
		t.Fatal(err)
	}
	finTrue := true
	convDone, _ := json.Marshal(map[string]any{
		"run_id":          created.RunID,
		"session_id":      sessID,
		"conversation_id": cid,
		"finalized":       finTrue,
		"harness_pid":     os.Getpid(),
	})
	if err := os.WriteFile(convFile, convDone, 0o600); err != nil {
		t.Fatal(err)
	}

	statsAfter, err := reconcile.RunOnce(ctx, reconcile.Options{
		API:                  ts.URL,
		Token:                writeKey,
		Hostname:             recTestHost,
		StateDir:             t.TempDir(),
		Lookback:             15 * time.Minute,
		Hermetic:             true,
		CursorTranscriptsDir: projectsDir,
		HookTempDir:          hookTmp,
	})
	if err != nil {
		t.Fatalf("RunOnce after stop failed: %v", err)
	}
	if statsAfter.RunsCreated != 0 {
		t.Fatalf("expected 0 extra runs from tool_result JSONL lines, got %+v", statsAfter)
	}
	gotDone, err := accountsDB.GetRun(ctx, pAdmin, created.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotDone.Finalized {
		t.Fatalf("expected finalized run %s NOT to be reopened by post-stop reconcile", created.RunID)
	}
	sessRuns, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, sessID, cid)
	if err != nil || len(sessRuns) != 1 {
		t.Fatalf("expected exactly 1 run for session %s, got %d (err=%v)", sessID, len(sessRuns), err)
	}
}

func TestReconcileCursorJSONLMidTurnRetryResumeDoesNotSplitRun(t *testing.T) {
	ctx := context.Background()
	srvDir := t.TempDir()
	srv, err := api.New(api.Config{
		Token:           recTestToken,
		MediaKey:        recTestMediaKey,
		Storage:         "local",
		LocalDir:        srvDir,
		OwnerEmail:      recTestOwner,
		SessionSecret:   "reconcile-session-secret-0123456789",
		StaleRunTimeout: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	accountsDB, err := tenant.Open("sqlite", filepath.Join(srvDir, "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accountsDB.Close() })

	pAdmin := tenant.Principal{
		UserID:  "owner",
		OrgID:   tenant.SeedOrgID,
		Email:   recTestOwner,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}
	writeKey, _, err := accountsDB.CreateKey(ctx, pAdmin, "cursor-resume-reconcile", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	cl := client.New(ts.URL, writeKey)

	cid := "cursor-retry-resume-conv-1"
	sessID := "cursor-agent-" + cid
	// Simulate a live Cursor CLI turn whose first hook fired before the JSONL existed (empty initial Prompt).
	created, err := cl.CreateRun(ctx, contract.CreateRunRequest{
		Hostname:  recTestHost,
		ScreenW:   1280,
		ScreenH:   720,
		Scale:     1,
		Prompt:    "",
		SessionID: sessID,
		Source:    "otel",
	})
	if err != nil {
		t.Fatal(err)
	}

	projectsDir := t.TempDir()
	tpDir := filepath.Join(projectsDir, "proj-1", "agent-transcripts", cid)
	if err := os.MkdirAll(tpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tpPath := filepath.Join(tpDir, cid+".jsonl")
	turn1JSONL := strings.Join([]string{
		`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\nRun echo multi-turn-step-1 and write step1 into notes.txt\n</user_query>"}]}}`,
		`{"role":"assistant","message":{"content":[{"type":"tool_use","id":"tu_1","name":"Shell","input":{"command":"echo multi-turn-step-1"}}]}}`,
		`{"role":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_1","content":"multi-turn-step-1\n"}]}}`,
		// Synthetic bare role:"user" reconnect-resume message injected by Cursor backend mid-turn (no <user_query>, no turn_ended).
		`{"role":"user","message":{"content":[{"type":"text","text":"Your previous response was interrupted. Please continue from where you left off."}]}}`,
		`{"role":"assistant","message":{"content":[{"type":"text","text":"Wrote step1 into notes.txt."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tpPath, []byte(turn1JSONL), 0o644); err != nil {
		t.Fatal(err)
	}

	hookTmp := t.TempDir()
	convFile := filepath.Join(hookTmp, "s23-"+strings.TrimSpace(jsonNumberString(os.Getuid()))+"-conv-resume1.json")
	finFalse := false
	convDoc, _ := json.Marshal(map[string]any{
		"run_id":          created.RunID,
		"session_id":      sessID,
		"conversation_id": cid,
		"finalized":       finFalse,
		"harness_pid":     os.Getpid(),
	})
	if err := os.WriteFile(convFile, convDoc, 0o600); err != nil {
		t.Fatal(err)
	}

	stats, err := reconcile.RunOnce(ctx, reconcile.Options{
		API:                  ts.URL,
		Token:                writeKey,
		Hostname:             recTestHost,
		StateDir:             t.TempDir(),
		Lookback:             15 * time.Minute,
		Hermetic:             true,
		CursorTranscriptsDir: projectsDir,
		HookTempDir:          hookTmp,
	})
	if err != nil {
		t.Fatalf("RunOnce during mid-turn retry/resume failed: %v", err)
	}
	if stats.RunsCreated != 0 || stats.RunsFinalized != 0 {
		t.Fatalf("mid-turn Cursor retry/resume must NOT split into duplicate or finalized run, got %+v", stats)
	}
	sessRuns, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, sessID, cid)
	if err != nil || len(sessRuns) != 1 {
		t.Fatalf("expected exactly 1 run after mid-turn retry/resume reconcile, got %d (err=%v): %+v", len(sessRuns), err, sessRuns)
	}
	if !strings.Contains(sessRuns[0].Prompt, "Run echo multi-turn-step-1") {
		t.Fatalf("expected live run prompt to be backfilled with original <user_query>, got %q", sessRuns[0].Prompt)
	}

	// Now finish Turn 1 and append a real Turn 2 (<user_query> after turn_ended) and confirm Turn 2 creates run #2.
	turn2JSONL := turn1JSONL + strings.Join([]string{
		`{"type":"turn_ended","status":"success"}`,
		`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\nNow append step2 to notes.txt\n</user_query>"}]}}`,
		`{"role":"assistant","message":{"content":[{"type":"text","text":"Appended step2."}]}}`,
		`{"type":"turn_ended","status":"success"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tpPath, []byte(turn2JSONL), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Finalize(ctx, created.RunID); err != nil {
		t.Fatal(err)
	}
	finTrue := true
	convDone, _ := json.Marshal(map[string]any{
		"run_id":          created.RunID,
		"session_id":      sessID,
		"conversation_id": cid,
		"finalized":       finTrue,
		"harness_pid":     os.Getpid(),
	})
	if err := os.WriteFile(convFile, convDone, 0o600); err != nil {
		t.Fatal(err)
	}
	stats2, err := reconcile.RunOnce(ctx, reconcile.Options{
		API:                  ts.URL,
		Token:                writeKey,
		Hostname:             recTestHost,
		StateDir:             t.TempDir(),
		Lookback:             15 * time.Minute,
		Hermetic:             true,
		CursorTranscriptsDir: projectsDir,
		HookTempDir:          hookTmp,
	})
	if err != nil {
		t.Fatalf("RunOnce after Turn 2 failed: %v", err)
	}
	if stats2.RunsCreated != 1 {
		t.Fatalf("expected Turn 2 to backfill 1 new run, got %+v", stats2)
	}
	sessRuns2, err := accountsDB.RunsForSessionOrConv(ctx, pAdmin.OrgID, recTestOwner, sessID, cid)
	if err != nil || len(sessRuns2) != 2 {
		t.Fatalf("expected exactly 2 runs after 2-turn Cursor session, got %d (err=%v): %+v", len(sessRuns2), err, sessRuns2)
	}
}

func jsonNumberString(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
