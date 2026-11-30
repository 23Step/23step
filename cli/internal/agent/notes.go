package agent

import (
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step-client/cli/internal/contract"
)

// NoteQueue holds agent notes until the next captured frame, or attaches them
// to the latest frame when that frame does not arrive within wait.
type NoteQueue struct {
	wait   time.Duration
	attach func(seq int, text string)

	mu      sync.Mutex
	pending []*queuedNote
	latest  int
}

type queuedNote struct {
	text     string
	deadline time.Time
}

func NewNoteQueue(wait time.Duration) *NoteQueue {
	if wait <= 0 {
		wait = 2 * time.Second
	}
	return &NoteQueue{wait: wait}
}

// Attach is called when a note misses the next frame and a frame already exists.
func (q *NoteQueue) Attach(fn func(seq int, text string)) {
	q.mu.Lock()
	q.attach = fn
	q.mu.Unlock()
}

// Add queues a note. Empty notes after cleaning are ignored.
func (q *NoteQueue) Add(text string) bool {
	text = contract.CleanAgentNotePII(text, false)
	if text == "" {
		return false
	}
	item := &queuedNote{text: text, deadline: time.Now().Add(q.wait)}
	q.mu.Lock()
	q.pending = append(q.pending, item)
	q.mu.Unlock()
	time.AfterFunc(q.wait, func() { q.expire(item) })
	return true
}

// Take returns notes that should ride on the frame about to be stored.
func (q *NoteQueue) Take() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) == 0 {
		return ""
	}
	parts := make([]string, len(q.pending))
	for i, item := range q.pending {
		parts[i] = item.text
	}
	q.pending = nil
	return contract.CleanAgentNotePII(strings.Join(parts, "\n"), false)
}

// Seen records the newest captured seq.
func (q *NoteQueue) Seen(seq int) {
	q.mu.Lock()
	if seq > q.latest {
		q.latest = seq
	}
	q.mu.Unlock()
}

func (q *NoteQueue) expire(item *queuedNote) {
	q.mu.Lock()
	idx := -1
	for i, p := range q.pending {
		if p == item {
			idx = i
			break
		}
	}
	if idx < 0 || q.latest < 1 || time.Now().Before(item.deadline.Add(-time.Millisecond)) {
		q.mu.Unlock()
		return
	}
	var due []string
	keep := q.pending[:0]
	now := time.Now()
	for _, p := range q.pending {
		if !now.Before(p.deadline) {
			due = append(due, p.text)
			continue
		}
		keep = append(keep, p)
	}
	q.pending = keep
	seq := q.latest
	fn := q.attach
	q.mu.Unlock()
	if len(due) == 0 || fn == nil {
		return
	}
	fn(seq, contract.CleanAgentNotePII(strings.Join(due, "\n"), false))
}
