package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
)

func TestNoteQueueNextFrameOrLatest(t *testing.T) {
	q := NewNoteQueue(40 * time.Millisecond)
	if !q.Add("next\x00 frame") {
		t.Fatal("empty")
	}
	if got := q.Take(); got != "next frame" {
		t.Fatalf("take %q", got)
	}
	if q.Add("   ") {
		t.Fatal("blank note was queued")
	}
	var (
		mu   sync.Mutex
		seq  int
		text string
	)
	q.Attach(func(s int, note string) {
		mu.Lock()
		seq = s
		text = note
		mu.Unlock()
	})
	q.Add("early")
	time.Sleep(70 * time.Millisecond)
	mu.Lock()
	gotEarly := text
	mu.Unlock()
	if gotEarly != "" || q.Take() != "early" {
		t.Fatalf("note without a frame was attached or dropped: %q", gotEarly)
	}
	q.Seen(3)
	q.Add("late")
	deadline := time.Now().Add(2 * time.Second)
	var gotSeq int
	var gotText string
	for time.Now().Before(deadline) {
		mu.Lock()
		gotSeq, gotText = seq, text
		mu.Unlock()
		if gotSeq == 3 && gotText == "late" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if gotSeq != 3 || gotText != "late" {
		t.Fatalf("latest seq=%d text=%q", gotSeq, gotText)
	}
}

func TestNoteSocketIsPrivate(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	q := NewNoteQueue(time.Second)
	ln, err := ListenNotes(dir, q)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fi, err := os.Stat(SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("socket mode %o", fi.Mode().Perm())
		}
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("state dir mode %o", dirInfo.Mode().Perm())
		}
	}
	if err := SendNote(dir, "from cli"); err != nil {
		t.Fatal(err)
	}
	if got := q.Take(); got != "from cli" {
		t.Fatalf("queued %q", got)
	}
	if err := SendNote(dir, " \n "); err == nil {
		t.Fatal("empty note accepted")
	}
	ln.Close()
	if err := SendNote(dir, "later"); err == nil {
		t.Fatal("dial succeeded after close")
	}
}

func TestFeedbackTrackerAndDaemonSocket(t *testing.T) {
	var stage atomic.Int32
	stage.Store(1)

	xPos, yPos := 0.25, 0.75
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items := []contract.FeedbackItem{
			{
				ID:           "fb_text_1",
				Kind:         "text_pin",
				RunID:        "11111111-1111-1111-1111-111111111111",
				FrameKind:    "command",
				Seq:          1,
				TimelineSeq:  1,
				SelectedText: "go test ./...",
				Comment:      "Filter to ./internal/api",
				Field:        "command",
			},
		}
		if stage.Load() >= 2 {
			items = append(items, contract.FeedbackItem{
				ID:          "fb_img_2",
				Kind:        "image_pin",
				RunID:       "11111111-1111-1111-1111-111111111111",
				FrameKind:   "frame",
				Seq:         2,
				TimelineSeq: 2,
				X:           &xPos,
				Y:           &yPos,
				Region:      "bottom-left",
				Comment:     "Fix button padding",
			})
		}
		_ = json.NewEncoder(w).Encode(contract.FeedbackResponse{
			RunID:   "11111111-1111-1111-1111-111111111111",
			StepURL: "http://example.test/s/abcdef0123456789abcdef0123456789",
			Items:   items,
		})
	}))
	defer ts.Close()

	stateDir, err := os.MkdirTemp(socketFallbackDir(), "s23fb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	cl := client.New(ts.URL, "tok")
	q := NewNoteQueue(time.Second)
	ln, err := ListenNotes(stateDir, q)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	ft := NewFeedbackTracker(cl, stateDir, "11111111-1111-1111-1111-111111111111", "", true)
	ln.SetFeedback(ft)

	// Peek returns the item without marking it seen.
	peeked, err := FetchFeedback(stateDir, false)
	if err != nil || len(peeked.Items) != 1 || peeked.Items[0].SelectedText != "go test ./..." {
		t.Fatalf("peek: %+v %v", peeked, err)
	}

	// Consume returns it once, then deduplicates.
	consumed, err := FetchFeedback(stateDir, true)
	if err != nil || len(consumed.Items) != 1 {
		t.Fatalf("consume 1: %+v %v", consumed, err)
	}
	again, err := FetchFeedback(stateDir, true)
	if err != nil || len(again.Items) != 0 {
		t.Fatalf("expected empty after consume, got %+v %v", again, err)
	}

	// Simulate daemon restart on same stateDir + newly added image pin.
	stage.Store(2)
	ftRestarted := NewFeedbackTracker(cl, stateDir, "11111111-1111-1111-1111-111111111111", "", true)
	ln.SetFeedback(ftRestarted)

	delta, err := FetchFeedback(stateDir, true)
	if err != nil || len(delta.Items) != 1 || delta.Items[0].ID != "fb_img_2" {
		t.Fatalf("expected only new image_pin after restart, got %+v %v", delta, err)
	}

	// Note queueing still works on the same socket.
	if err := SendNote(stateDir, "agent note works"); err != nil {
		t.Fatalf("SendNote: %v", err)
	}
	if got := q.Take(); got != "agent note works" {
		t.Fatalf("note queue: %q", got)
	}
}
