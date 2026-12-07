package api

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestCursorSummaryDBMetadataAutoStopAndAborted(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	cursorScript := filepath.Clean("../../../.cursor/hooks/step23_otel.py")
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})

	stateRoot := t.TempDir()
	cursorRoot := t.TempDir()
	globalDir := filepath.Join(cursorRoot, "User", "globalStorage")
	wsDir := filepath.Join(cursorRoot, "User", "workspaceStorage", "ws-1")
	fakeRepo := filepath.Join(t.TempDir(), "cursor-repo")
	if err := os.MkdirAll(globalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fakeRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(fakeRepo, ".git", "HEAD"), []byte("ref: refs/heads/feat/cursor-live-db\n"), 0o644)
	_ = os.WriteFile(filepath.Join(fakeRepo, ".git", "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/KonradJanica/23step.com.git\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wsDir, "workspace.json"), []byte(`{"folder":"file://`+fakeRepo+`"}`), 0o644)

	stateDBPath := filepath.Join(globalDir, "state.vscdb")
	searchDBPath := filepath.Join(globalDir, "conversation-search.db")

	sdb, err := sql.Open("sqlite", stateDBPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer sdb.Close()
	if _, err := sdb.Exec(`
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
	`); err != nil {
		t.Fatal(err)
	}

	srdb, err := sql.Open("sqlite", searchDBPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer srdb.Close()
	if _, err := srdb.Exec(`
		CREATE TABLE conversations (
			fts_rowid INTEGER PRIMARY KEY,
			source TEXT,
			scope TEXT,
			id TEXT,
			title TEXT,
			branches TEXT,
			updated_at INTEGER,
			is_archived INTEGER
		);
	`); err != nil {
		t.Fatal(err)
	}

	upsertCursorConv := func(cid, title, status string, generating []string, lastBubbleType int, unfinishedRunAt int64) {
		nowMs := time.Now().UnixMilli()
		hdrVal, _ := json.Marshal(map[string]any{"name": title})
		if _, err := sdb.Exec(`INSERT OR REPLACE INTO composerHeaders VALUES (?, 'ws-1', ?, ?, 0, 0, 0, 0, ?, '')`,
			cid, nowMs, nowMs, string(hdrVal)); err != nil {
			t.Fatal(err)
		}
		comp := map[string]any{
			"composerId":          cid,
			"name":                title,
			"status":              status,
			"generatingBubbleIds": generating,
			"lastUpdatedAt":       nowMs,
			"modelConfig":         map[string]any{"modelName": "claude-4.5-sonnet"},
			"fullConversationHeadersOnly": []map[string]any{
				{"bubbleId": "b-last", "type": lastBubbleType},
			},
		}
		if unfinishedRunAt > 0 {
			comp["unfinishedRunAt"] = unfinishedRunAt
		}
		compVal, _ := json.Marshal(comp)
		if _, err := sdb.Exec(`INSERT OR REPLACE INTO cursorDiskKV (key, value) VALUES (?, ?)`, "composerData:"+cid, compVal); err != nil {
			t.Fatal(err)
		}
		if _, err := srdb.Exec(`DELETE FROM conversations WHERE id = ?`, cid); err != nil {
			t.Fatal(err)
		}
		if _, err := srdb.Exec(`INSERT INTO conversations (source, scope, id, title, branches, updated_at, is_archived) VALUES ('local', '', ?, ?, '["feat/cursor-live-db"]', ?, 0)`,
			cid, title, nowMs); err != nil {
			t.Fatal(err)
		}
	}

	runCursorHook := func(stdin string) {
		t.Helper()
		cmd := exec.Command("python3", cursorScript)
		cmd.Stdin = strings.NewReader(stdin)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"STEP23_STATE_ROOT=" + stateRoot,
			"STEP23_CURSOR_STATE_DB=" + stateDBPath,
			"STEP23_CURSOR_SEARCH_DB=" + searchDBPath,
			"STEP23_CURSOR_WORKSPACE_STORAGE_DIR=" + filepath.Join(cursorRoot, "User", "workspaceStorage"),
			"STEP23_OTEL_KEY=" + testToken,
			"STEP23_OTEL_ENDPOINT=" + ts.URL,
			"STEP23_DAEMON=0",
			"STEP23_DISABLE_RECONCILER=1",
			"STEP23_DISABLE_TURN_WATCHER=0",
			"STEP23_TURN_POLL_SECONDS=0.1",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cursor hook failed: %v\n%s", err, out)
		}
	}

	stateDirFor := func(cid string) string {
		sum := sha256.Sum256([]byte("cursor-agent-" + cid))
		return filepath.Join(stateRoot, "s23-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])[:12])
	}

	readDoc := func(runID string) contract.StepDocument {
		t.Helper()
		shareRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
		var shared contract.ShareResponse
		if err := decodeJSON(t, shareRes, &shared); err != nil {
			t.Fatal(err)
		}
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
		var doc contract.StepDocument
		if err := decodeJSON(t, res, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}

	// Case 1: Live Cursor turn reads title/repo/branch/workspace from state.vscdb + conversation-search.db,
	// stays running while generatingBubbleIds is non-empty, and auto-finalizes via --watch-turn when completed!
	convDone := "cur-live-done-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	upsertCursorConv(convDone, "Cursor Live DB Watcher Test", "running", []string{"b-gen-1"}, 2, 0)
	runCursorHook(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"` + convDone + `","prompt":"Wire Cursor state.vscdb into watcher"}`)
	runCursorHook(`{"hook_event_name":"afterAgentThought","conversation_id":"` + convDone + `","text":"Reading composerData and conversation-search.db.","duration_ms":350}`)

	rid1Bytes, err := os.ReadFile(filepath.Join(stateDirFor(convDone), "last_run_id"))
	if err != nil {
		t.Fatalf("read last_run_id: %v", err)
	}
	rid1 := strings.TrimSpace(string(rid1Bytes))
	docLive := readDoc(rid1)
	if docLive.Finalized {
		t.Fatal("expected Cursor run to remain open while generatingBubbleIds is non-empty")
	}
	if docLive.SessionTitle != "Cursor Live DB Watcher Test" || docLive.GitRepo != "KonradJanica/23step.com" || docLive.GitBranch != "feat/cursor-live-db" || docLive.Workspace != fakeRepo {
		t.Fatalf("unexpected live Cursor metadata: title=%q repo=%q branch=%q ws=%q", docLive.SessionTitle, docLive.GitRepo, docLive.GitBranch, docLive.Workspace)
	}

	// Mark completed in Cursor state.vscdb without sending a Stop hook!
	upsertCursorConv(convDone, "Cursor Live DB Watcher Test", "completed", []string{}, 2, 0)
	deadline := time.Now().Add(6 * time.Second)
	var docDone contract.StepDocument
	for time.Now().Before(deadline) {
		docDone = readDoc(rid1)
		if docDone.Finalized {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !docDone.Finalized {
		t.Fatalf("expected --watch-turn to auto-finalize Cursor run when state.vscdb became completed, still running: %+v", docDone)
	}

	// Case 2: User aborts in Cursor (`status = "aborted"` in state.vscdb) -> finalizes with Killed=true!
	convAbort := "cur-live-abort-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	upsertCursorConv(convAbort, "Aborted Cursor Composer", "running", []string{"b-gen-2"}, 2, 0)
	runCursorHook(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"` + convAbort + `","prompt":"Long running refactor"}`)
	rid2Bytes, err := os.ReadFile(filepath.Join(stateDirFor(convAbort), "last_run_id"))
	if err != nil {
		t.Fatalf("read aborted last_run_id: %v", err)
	}
	rid2 := strings.TrimSpace(string(rid2Bytes))

	upsertCursorConv(convAbort, "Aborted Cursor Composer", "aborted", []string{}, 2, 0)
	deadline = time.Now().Add(6 * time.Second)
	var docAbort contract.StepDocument
	for time.Now().Before(deadline) {
		docAbort = readDoc(rid2)
		if docAbort.Finalized {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !docAbort.Finalized || !docAbort.Killed || docAbort.StepStatusLabel != "Killed" {
		t.Fatalf("expected aborted Cursor run to finalize with Killed=true and label=Killed, got finalized=%v killed=%v label=%q", docAbort.Finalized, docAbort.Killed, docAbort.StepStatusLabel)
	}

	// Case 3: NAL in-progress composers store status=aborted with unfinishedRunAt set.
	// That is a live turn, not a user kill. Clearing unfinishedRunAt and setting
	// status=completed finalizes it without the Killed label.
	convNAL := "cur-live-nal-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	upsertCursorConv(convNAL, "Live NAL turn", "aborted", []string{}, 2, time.Now().UnixMilli())
	runCursorHook(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"` + convNAL + `","prompt":"Open the homepage"}`)
	rid3Bytes, err := os.ReadFile(filepath.Join(stateDirFor(convNAL), "last_run_id"))
	if err != nil {
		t.Fatalf("read nal last_run_id: %v", err)
	}
	rid3 := strings.TrimSpace(string(rid3Bytes))
	time.Sleep(1200 * time.Millisecond)
	docNAL := readDoc(rid3)
	if docNAL.Finalized || docNAL.Killed {
		t.Fatalf("expected in-progress NAL aborted composer to stay open, got finalized=%v killed=%v label=%q", docNAL.Finalized, docNAL.Killed, docNAL.StepStatusLabel)
	}

	upsertCursorConv(convNAL, "Live NAL turn", "completed", []string{}, 2, 0)
	deadline = time.Now().Add(6 * time.Second)
	var docNALDone contract.StepDocument
	for time.Now().Before(deadline) {
		docNALDone = readDoc(rid3)
		if docNALDone.Finalized {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !docNALDone.Finalized || docNALDone.Killed || docNALDone.StepStatusLabel == "Killed" {
		t.Fatalf("expected completed NAL turn to finalize without Killed, got finalized=%v killed=%v label=%q", docNALDone.Finalized, docNALDone.Killed, docNALDone.StepStatusLabel)
	}
}
