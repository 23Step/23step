package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/23Step/23step-client/cli/internal/client"
	"github.com/23Step/23step-client/cli/internal/contract"
	"github.com/23Step/23step-client/cli/internal/upload"
)

func TestFinalizeStartsFreshRunInSameSession(t *testing.T) {
	var mu sync.Mutex
	var creates []contract.CreateRunRequest
	var finals []contract.FinalizeRequest
	var n int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/runs":
			var in contract.CreateRunRequest
			if err := json.Unmarshal(body, &in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			creates = append(creates, in)
			n++
			id := "run-1"
			if n > 1 {
				id = "run-2"
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(contract.CreateRunResponse{RunID: id, ViewerURL: "http://view/" + id})
		case r.Method == http.MethodPost && len(r.URL.Path) > 6 && r.URL.Path[len(r.URL.Path)-6:] == "/share":
			_ = json.NewEncoder(w).Encode(contract.ShareResponse{StepURL: "http://step", Visibility: "private"})
		case r.Method == http.MethodPost && len(r.URL.Path) > 9 && r.URL.Path[len(r.URL.Path)-9:] == "/finalize":
			var in contract.FinalizeRequest
			_ = json.Unmarshal(body, &in)
			mu.Lock()
			finals = append(finals, in)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(contract.FinalizeResponse{OK: true})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	dir := t.TempDir()
	ctrl := newRunCtrl(client.New(ts.URL, "token"), Options{
		API: ts.URL, Token: "token", StateDir: dir, Scale: 1,
		SessionID: "grok-agent-conv1", Prompt: "Send the notes to myself",
	}, "box", 1920, 1200)
	ctx := context.Background()
	if err := ctrl.open(ctx); err != nil {
		t.Fatal(err)
	}
	first := ctrl.info().ID
	if first != "run-1" {
		t.Fatalf("first run %s", first)
	}
	timerUp, _, err := ctrl.begin(ctx, contract.TriggerTimer)
	if err != nil || timerUp == nil || ctrl.info().ID != "run-1" {
		t.Fatalf("timer must not open a second run: %v id=%s", err, ctrl.info().ID)
	}
	ctrl.finish(timerUp, upload.Item{}, false)
	ctrl.setNextPrompt("second turn")
	if err := ctrl.finalize(ctx, contract.StepStatusCompleted); err != nil {
		t.Fatal(err)
	}
	if id := ctrl.info().ID; id != "" {
		t.Fatalf("run still open %s", id)
	}
	if up, reset, err := ctrl.begin(ctx, contract.TriggerTimer); err != nil || reset || up != nil {
		t.Fatalf("idle timer opened a run: up=%v reset=%v err=%v", up != nil, reset, err)
	}
	up, reset, err := ctrl.begin(ctx, contract.TriggerClick)
	if err != nil || !reset || up == nil {
		t.Fatalf("click begin reset=%v up=%v err=%v", reset, up != nil, err)
	}
	ctrl.finish(up, upload.Item{}, false)
	if ctrl.info().ID != "run-2" {
		t.Fatalf("second run %s", ctrl.info().ID)
	}
	_ = ctrl.finalize(ctx, contract.StepStatusCompleted)

	mu.Lock()
	defer mu.Unlock()
	if len(creates) != 2 || len(finals) < 1 {
		t.Fatalf("creates=%d finals=%d", len(creates), len(finals))
	}
	if creates[0].SessionID != "grok-agent-conv1" || creates[1].SessionID != "grok-agent-conv1" {
		t.Fatalf("sessions %+v %+v", creates[0].SessionID, creates[1].SessionID)
	}
	if creates[1].PreviousStep != "run-1" {
		t.Fatalf("previous = %q", creates[1].PreviousStep)
	}
	if creates[1].RunName != "" || creates[1].Prompt != "second turn" {
		t.Fatalf("turn 2 title: name=%q prompt=%q", creates[1].RunName, creates[1].Prompt)
	}
	if finals[0].Outcome != contract.StepStatusCompleted {
		t.Fatalf("finalize outcome %q", finals[0].Outcome)
	}
}

func TestFinalizeSocketInvokesHandler(t *testing.T) {
	dir := t.TempDir()
	ln, err := ListenNotes(dir, NewNoteQueue(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var n int
	var gotPrompt string
	ln.SetFinalize(func(prompt string) error {
		n++
		gotPrompt = prompt
		return nil
	})
	idle, err := RequestFinalize(dir, "next turn")
	if err != nil || idle {
		t.Fatalf("finalize idle=%v err=%v", idle, err)
	}
	if gotPrompt != "next turn" {
		t.Fatalf("prompt %q", gotPrompt)
	}
	if n != 1 {
		t.Fatalf("handler calls %d", n)
	}
}

func newFinalizeServer(t *testing.T, finals *[]contract.FinalizeRequest) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	n := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/runs":
			n++
			id := "run-1"
			if n > 1 {
				id = "run-2"
			}
			_ = json.NewEncoder(w).Encode(contract.CreateRunResponse{RunID: id, ViewerURL: "http://view/" + id})
		case r.Method == http.MethodPost && stringsHasSuffix(r.URL.Path, "/share"):
			_ = json.NewEncoder(w).Encode(contract.ShareResponse{StepURL: "http://step", Visibility: "private"})
		case r.Method == http.MethodPost && stringsHasSuffix(r.URL.Path, "/finalize"):
			var in contract.FinalizeRequest
			_ = json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			*finals = append(*finals, in)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(contract.FinalizeResponse{OK: true})
		default:
			http.NotFound(w, r)
		}
	}))
}

func stringsHasSuffix(s, suf string) bool {
	return len(s) >= len(suf) && s[len(s)-len(suf):] == suf
}

func TestFinalizeKeepsTheRunWhenDrainFails(t *testing.T) {
	var finals []contract.FinalizeRequest
	ts := newFinalizeServer(t, &finals)
	t.Cleanup(ts.Close)
	ctrl := newRunCtrl(client.New(ts.URL, "token"), Options{
		API: ts.URL, Token: "token", StateDir: t.TempDir(), Scale: 1,
	}, "box", 100, 100)
	ctx := context.Background()
	var drains int
	ctrl.drainFn = func(context.Context, *upload.Uploader) error {
		drains++
		if drains == 1 {
			return errors.New("disk full")
		}
		return nil
	}
	if err := ctrl.open(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.finalize(ctx, contract.StepStatusCompleted); err == nil || ctrl.info().ID == "" {
		t.Fatalf("failed drain closed the run: err=%v id=%s", err, ctrl.info().ID)
	}
	if len(finals) != 0 {
		t.Fatalf("FinalizeWith ran on a failed drain: %+v", finals)
	}
	if err := ctrl.finalize(ctx, contract.StepStatusCompleted); err != nil {
		t.Fatal(err)
	}
	if ctrl.info().ID != "" || len(finals) != 1 {
		t.Fatalf("retry id=%s finals=%d", ctrl.info().ID, len(finals))
	}
}

func TestConcurrentFinalizeClosesOnce(t *testing.T) {
	var finals []contract.FinalizeRequest
	ts := newFinalizeServer(t, &finals)
	t.Cleanup(ts.Close)
	ctrl := newRunCtrl(client.New(ts.URL, "token"), Options{
		API: ts.URL, Token: "token", StateDir: t.TempDir(), Scale: 1,
	}, "box", 100, 100)
	ctx := context.Background()
	started := make(chan struct{})
	ctrl.drainFn = func(context.Context, *upload.Uploader) error {
		select {
		case <-started:
		default:
			close(started)
		}
		time.Sleep(40 * time.Millisecond)
		return nil
	}
	if err := ctrl.open(ctx); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = ctrl.finalize(ctx, contract.StepStatusCompleted)
		}(i)
	}
	wg.Wait()
	var closed, idle int
	for _, err := range errs {
		switch {
		case err == nil:
			closed++
		case errors.Is(err, ErrNoRun):
			idle++
		default:
			t.Fatalf("unexpected %v", err)
		}
	}
	if closed != 1 || idle != 1 || len(finals) != 1 {
		t.Fatalf("closed=%d idle=%d finals=%d errs=%v", closed, idle, len(finals), errs)
	}
}

func TestFinalizeErrorOutcome(t *testing.T) {
	var finals []contract.FinalizeRequest
	ts := newFinalizeServer(t, &finals)
	t.Cleanup(ts.Close)
	ctrl := newRunCtrl(client.New(ts.URL, "token"), Options{
		API: ts.URL, Token: "token", StateDir: t.TempDir(), Scale: 1,
	}, "box", 100, 100)
	if err := ctrl.open(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.finalize(context.Background(), contract.StepStatusError); err != nil {
		t.Fatal(err)
	}
	if len(finals) != 1 || finals[0].Outcome != contract.StepStatusError {
		t.Fatalf("outcome %+v", finals)
	}
}

// A server that closes the run mid-turn must not leave the rest of the turn in
// a run with no prompt.
func TestRejectedRunKeepsPromptAndRejoins(t *testing.T) {
	for _, path := range []string{"begin", "heartbeat"} {
		t.Run(path, func(t *testing.T) {
			var mu sync.Mutex
			var creates []contract.CreateRunRequest
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/runs":
					var in contract.CreateRunRequest
					_ = json.NewDecoder(r.Body).Decode(&in)
					mu.Lock()
					creates = append(creates, in)
					id := "run-" + string(rune('0'+len(creates)))
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(contract.CreateRunResponse{RunID: id, ViewerURL: "http://view/" + id})
				case strings.HasSuffix(r.URL.Path, "/share"):
					_ = json.NewEncoder(w).Encode(contract.ShareResponse{StepURL: "http://step", Visibility: "private"})
				case strings.HasSuffix(r.URL.Path, "/frames"):
					http.Error(w, `{"error":"run is finalized"}`, http.StatusConflict)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(ts.Close)
			ctrl := newRunCtrl(client.New(ts.URL, "token"), Options{
				API: ts.URL, Token: "token", StateDir: t.TempDir(), Scale: 1,
				SessionID: "claude-agent-1", Prompt: "Yes, fix redaction", JoinSession: true,
			}, "box", 1280, 800)
			ctx := context.Background()
			if err := ctrl.open(ctx); err != nil {
				t.Fatal(err)
			}
			up, _, err := ctrl.begin(ctx, contract.TriggerTimer)
			if err != nil {
				t.Fatal(err)
			}
			ctrl.finish(up, upload.Item{PNG: []byte("png"), Frame: contract.Frame{Seq: 1, Trigger: contract.TriggerTimer}}, true)
			for deadline := time.Now().Add(5 * time.Second); !up.Rejected(); {
				if time.Now().After(deadline) {
					t.Fatal("upload was not rejected")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if path == "heartbeat" {
				ctrl.abandonIfRejected()
			}
			again, reset, err := ctrl.begin(ctx, contract.TriggerClick)
			if err != nil || !reset || again == nil {
				t.Fatalf("reopen reset=%v err=%v", reset, err)
			}
			ctrl.finish(again, upload.Item{}, false)
			mu.Lock()
			defer mu.Unlock()
			if len(creates) != 2 {
				t.Fatalf("creates %d", len(creates))
			}
			if c := creates[1]; c.Prompt != "Yes, fix redaction" || !c.JoinSession || c.PreviousStep != "run-1" {
				t.Fatalf("replacement prompt=%q join=%v previous=%q", c.Prompt, c.JoinSession, c.PreviousStep)
			}
		})
	}
}

func TestResolveCurrentRunAndAttachDetachWithoutFinalizing(t *testing.T) {
	const openRunID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	var (
		mu         sync.Mutex
		creates    int
		heartbeats int
		finals     int
		frames     []int
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/runs":
			mu.Lock()
			creates++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(contract.CreateRunResponse{RunID: "ffffffff-ffff-4fff-8fff-ffffffffffff", ViewerURL: "http://view/new"})
		case r.Method == http.MethodPost && r.URL.Path == "/runs/"+openRunID+"/heartbeat":
			mu.Lock()
			heartbeats++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/runs/"+openRunID+"/share":
			_ = json.NewEncoder(w).Encode(contract.ShareResponse{StepURL: "http://step/open", Visibility: "private"})
		case r.Method == http.MethodPost && r.URL.Path == "/runs/"+openRunID+"/frames":
			var f contract.Frame
			_ = json.NewDecoder(r.Body).Decode(&f)
			mu.Lock()
			frames = append(frames, f.Seq)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(contract.FrameUpload{Seq: f.Seq, Deduplicated: true})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/finalize"):
			mu.Lock()
			finals++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(contract.FinalizeResponse{OK: true})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	dir := t.TempDir()
	curBytes, _ := json.Marshal(CurrentRun{
		SessionID: "grokbot-bot-2026-11-24-1",
		RunID:     openRunID,
		Open:      true,
		API:       ts.URL,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err := writeTestFile(dir+"/current.json", curBytes); err != nil {
		t.Fatal(err)
	}

	// Unrelated coding-agent session must not pick up Grok Bot's current.json.
	if _, ok := ResolveCurrentRun(dir, "gemini-agent-other", ts.URL); ok {
		t.Fatal("expected mismatched explicit session to ignore current.json")
	}
	cur, ok := ResolveCurrentRun(dir, "", "")
	if !ok || cur.RunID != openRunID || cur.EffectiveAPI() != ts.URL {
		t.Fatalf("ResolveCurrentRun got (%+v, %v)", cur, ok)
	}

	ctx := context.Background()
	for pass := 1; pass <= 2; pass++ {
		ctrl := newRunCtrl(client.New(ts.URL, "token"), Options{
			API: ts.URL, Token: "token", StateDir: dir, Scale: 1,
			SessionID: cur.SessionID, JoinSession: true,
			AttachRunID: cur.RunID, DetachOnStop: true,
		}, "grok-vm", 1280, 720)
		if err := ctrl.open(ctx); err != nil {
			t.Fatalf("pass %d open: %v", pass, err)
		}
		if ctrl.info().ID != openRunID || !ctrl.isAttachedExternal() {
			t.Fatalf("pass %d attached id=%s external=%v", pass, ctrl.info().ID, ctrl.isAttachedExternal())
		}
		seq := readSavedSeq(dir, openRunID) + 1
		up, _, err := ctrl.begin(ctx, contract.TriggerTimer)
		if err != nil || up == nil {
			t.Fatalf("pass %d begin: %v", pass, err)
		}
		ctrl.finish(up, upload.Item{
			Frame: contract.Frame{Seq: seq, Trigger: contract.TriggerTimer, Ts: time.Now().UTC().Format(time.RFC3339Nano), App: "Chrome", WindowTitle: "Tab"},
		}, true)
		writeSavedSeq(dir, openRunID, seq)
		if err := ctrl.detach(ctx); err != nil {
			t.Fatalf("pass %d detach: %v", pass, err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if creates != 0 {
		t.Fatalf("expected 0 POST /runs creates when attaching via current.json, got %d", creates)
	}
	if finals != 0 {
		t.Fatalf("expected 0 POST /finalize calls on mid-turn detach, got %d", finals)
	}
	if heartbeats != 2 {
		t.Fatalf("expected 2 heartbeats, got %d", heartbeats)
	}
	if len(frames) != 2 || frames[0] != 1 || frames[1] != 2 {
		t.Fatalf("expected sequential frame seq [1 2] across two mid-turn attaches, got %v", frames)
	}
}

func writeTestFile(path string, data []byte) error {
	return uploadWriteTest(path, data)
}

func uploadWriteTest(path string, data []byte) error {
	f, err := http.Dir("/").Open("/")
	if err == nil {
		_ = f.Close()
	}
	return writeSavedBytes(path, data)
}
