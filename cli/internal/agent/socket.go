package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	wtinternal "github.com/23Step/23step/cli/internal/watchtower"
	"github.com/23Step/23step/cli/pkg/contract"
	wt "github.com/23Step/23step/cli/pkg/watchtower"
)

// SocketPath is the daemon's note socket. The directory is 0700 and the socket is 0600.
// When stateDir exceeds Unix domain socket sun_path limits (104 bytes on macOS),
// fall back to a deterministic temp socket scoped to the current user.
func SocketPath(stateDir string) string {
	p := filepath.Join(stateDir, "23step.sock")
	if len(p) <= 100 {
		return p
	}
	sum := sha256.Sum256([]byte(filepath.Clean(stateDir)))
	return filepath.Join(socketFallbackDir(), fmt.Sprintf("s23-%s-%s.sock", socketUserTag(), hex.EncodeToString(sum[:])[:12]))
}

// NoteListener accepts one JSON line per connection for notes, live feedback, or Watchtower IPC.
type NoteListener struct {
	ln         *net.UnixListener
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.RWMutex
	fb         *FeedbackTracker
	wt         *wtinternal.Manager
	onFinalize func(prompt string) error
	onStop     func()
}

// SetWatchtower attaches a Watchtower manager to the socket listener.
func (l *NoteListener) SetWatchtower(m *wtinternal.Manager) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.wt = m
	l.mu.Unlock()
}

func (l *NoteListener) watchtower() *wtinternal.Manager {
	if l == nil {
		return nil
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.wt
}

// SetFeedback attaches a live feedback tracker to the socket listener.
func (l *NoteListener) SetFeedback(fb *FeedbackTracker) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.fb = fb
	l.mu.Unlock()
}

// SetFinalize registers the handler for a `23step finalize` request.
// It closes the current run; the next capture starts a fresh one.
func (l *NoteListener) SetFinalize(fn func(prompt string) error) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.onFinalize = fn
	l.mu.Unlock()
}

// SetStop registers the handler for a graceful `23step stop` control request
// (used on platforms like Windows that lack POSIX SIGTERM).
func (l *NoteListener) SetStop(fn func()) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.onStop = fn
	l.mu.Unlock()
}

func (l *NoteListener) stopFn() func() {
	if l == nil {
		return nil
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.onStop
}

func (l *NoteListener) finalize() func(prompt string) error {
	if l == nil {
		return nil
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.onFinalize
}

func (l *NoteListener) feedback() *FeedbackTracker {
	if l == nil {
		return nil
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.fb
}

// ListenNotes replaces a stale socket and listens. The caller must Close it.
func ListenNotes(stateDir string, q *NoteQueue) (*NoteListener, error) {
	path := SocketPath(stateDir)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(stateDir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	ln, err := listenUnixPrivate(path)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &NoteListener{ln: ln, ctx: ctx, cancel: cancel}
	go l.loop(q)
	return l, nil
}

func (l *NoteListener) Close() error {
	if l == nil || l.ln == nil {
		return nil
	}
	if l.cancel != nil {
		l.cancel()
	}
	path := l.ln.Addr().String()
	err := l.ln.Close()
	_ = os.Remove(path)
	return err
}

func (l *NoteListener) loop(q *NoteQueue) {
	for {
		conn, err := l.ln.AcceptUnix()
		if err != nil {
			return
		}
		go l.serveConn(conn, q)
	}
}

func (l *NoteListener) serveConn(conn *net.UnixConn, q *NoteQueue) {
	defer conn.Close()
	if !sameUser(conn) {
		writeNoteResult(conn, false, "forbidden")
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var req struct {
		Action      string                   `json:"action"`
		Text        string                   `json:"text"`
		Prompt      string                   `json:"prompt"`
		Consume     *bool                    `json:"consume"`
		Input       wt.EvalInput             `json:"input"`
		Wait        *bool                    `json:"wait"`
		CreateAlert *bool                    `json:"create_alert"`
		Items       []wt.InventoryReportItem `json:"items"`
	}
	if err := json.NewDecoder(bufio.NewReaderSize(io.LimitReader(conn, 2<<20), 16*1024)).Decode(&req); err != nil {
		writeNoteResult(conn, false, "invalid json")
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	switch req.Action {
	case "watchtower_eval":
		mgr := l.watchtower()
		if mgr == nil {
			writeNoteResult(conn, false, "watchtower unavailable")
			return
		}
		wait := true
		if req.Wait != nil {
			wait = *req.Wait
		}
		createAlert := true
		if req.CreateAlert != nil {
			createAlert = *req.CreateAlert
		}
		baseCtx := l.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		timeout := 10 * time.Second
		if wait {
			timeout = 10*time.Minute + 5*time.Second
		}
		ectx, cancel := context.WithTimeout(baseCtx, timeout)
		defer cancel()
		outcome := mgr.EvaluateAndEnforce(ectx, req.Input, wait, createAlert)
		_ = json.NewEncoder(conn).Encode(struct {
			OK       bool         `json:"ok"`
			Decision string       `json:"decision"`
			Status   string       `json:"status,omitempty"`
			Match    wt.EvalMatch `json:"match"`
			AlertID  string       `json:"alert_id,omitempty"`
			StepURL  string       `json:"step_url,omitempty"`
			Message  string       `json:"message,omitempty"`
			Warning  string       `json:"warning,omitempty"`
		}{
			OK:       true,
			Decision: outcome.Decision,
			Status:   outcome.Status,
			Match:    outcome.Match,
			AlertID:  outcome.AlertID,
			StepURL:  outcome.StepURL,
			Message:  outcome.Message,
			Warning:  outcome.Warning,
		})
		return
	case "watchtower_sync":
		mgr := l.watchtower()
		if mgr == nil {
			writeNoteResult(conn, false, "watchtower unavailable")
			return
		}
		baseCtx := l.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		sctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
		defer cancel()
		b, changed, err := mgr.Sync(sctx)
		if err != nil {
			writeNoteResult(conn, false, err.Error())
			return
		}
		_ = json.NewEncoder(conn).Encode(WatchtowerSyncResponse{
			OK:            true,
			Version:       b.Version,
			ETag:          b.ETag,
			PolicyPreset:  b.PolicyPreset,
			NetworkPreset: b.NetworkPreset,
			Changed:       changed,
		})
		return
	case "watchtower_status":
		mgr := l.watchtower()
		if mgr == nil {
			writeNoteResult(conn, false, "watchtower unavailable")
			return
		}
		_ = json.NewEncoder(conn).Encode(struct {
			OK bool `json:"ok"`
			wtinternal.ManagerStatus
		}{
			OK:            true,
			ManagerStatus: mgr.Status(),
		})
		return
	case "watchtower_inventory":
		mgr := l.watchtower()
		if mgr == nil {
			writeNoteResult(conn, false, "watchtower unavailable")
			return
		}
		baseCtx := l.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		ictx, cancel := context.WithTimeout(baseCtx, 10*time.Second)
		defer cancel()
		if err := mgr.ReportInventory(ictx, req.Items); err != nil {
			writeNoteResult(conn, false, err.Error())
			return
		}
		_ = json.NewEncoder(conn).Encode(map[string]any{"ok": true, "count": len(req.Items)})
		return
	}
	if req.Action == "stop" {
		fn := l.stopFn()
		if fn == nil {
			writeNoteResult(conn, false, "stop unavailable")
			return
		}
		writeNoteResult(conn, true, "")
		go fn()
		return
	}
	if req.Action == "finalize" {
		fn := l.finalize()
		if fn == nil {
			writeNoteResult(conn, false, "finalize unavailable")
			return
		}
		if err := fn(req.Prompt); err != nil {
			if errors.Is(err, ErrNoRun) {
				_ = json.NewEncoder(conn).Encode(map[string]any{"ok": true, "idle": true})
				return
			}
			writeNoteResult(conn, false, err.Error())
			return
		}
		writeNoteResult(conn, true, "")
		return
	}
	if req.Action == "feedback" {
		consume := true
		if req.Consume != nil {
			consume = *req.Consume
		}
		fb := l.feedback()
		if fb == nil {
			_ = json.NewEncoder(conn).Encode(map[string]any{
				"ok":    true,
				"items": []contract.FeedbackItem{},
			})
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		runID, stepURL, items, _ := fb.Collect(ctx, consume)
		payload := map[string]any{
			"ok":       true,
			"run_id":   runID,
			"step_url": stepURL,
			"items":    items,
		}
		if ps, psState := fb.PRSync(); ps != nil {
			payload["pr_sync"] = ps
			if psState != "" {
				payload["pr_sync_state"] = psState
			}
		} else if psState != "" {
			payload["pr_sync_state"] = psState
		}
		_ = json.NewEncoder(conn).Encode(payload)
		return
	}
	if !q.Add(req.Text) {
		writeNoteResult(conn, false, "note is empty")
		return
	}
	writeNoteResult(conn, true, "")
}

func writeNoteResult(conn net.Conn, ok bool, msg string) {
	_ = json.NewEncoder(conn).Encode(map[string]any{"ok": ok, "error": msg})
}

// FetchFeedback queries the running daemon over its Unix socket for unseen live
// step feedback (text-frame pins, image-frame pins, and comments).
func FetchFeedback(stateDir string, consume bool) (contract.FeedbackResponse, error) {
	var out contract.FeedbackResponse
	conn, err := net.DialTimeout("unix", SocketPath(stateDir), 1500*time.Millisecond)
	if err != nil {
		return out, fmt.Errorf("23step is not running (%s)", SocketPath(stateDir))
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := json.NewEncoder(conn).Encode(map[string]any{"action": "feedback", "consume": consume}); err != nil {
		return out, err
	}
	var resp struct {
		OK      bool                    `json:"ok"`
		Error   string                  `json:"error"`
		RunID   string                  `json:"run_id"`
		StepURL string                  `json:"step_url"`
		Items   []contract.FeedbackItem `json:"items"`
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return out, err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "rejected"
		}
		return out, errors.New(resp.Error)
	}
	out.RunID = resp.RunID
	out.StepURL = resp.StepURL
	out.Items = resp.Items
	if out.Items == nil {
		out.Items = []contract.FeedbackItem{}
	}
	return out, nil
}

// RequestFinalize asks the running daemon to close its current run.
// prompt is stored on the next run. idle is true when nothing was open.
func RequestFinalize(stateDir, prompt string) (idle bool, err error) {
	conn, err := net.DialTimeout("unix", SocketPath(stateDir), 1500*time.Millisecond)
	if err != nil {
		return false, fmt.Errorf("23step is not running (%s)", SocketPath(stateDir))
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(conn).Encode(map[string]string{"action": "finalize", "prompt": prompt}); err != nil {
		return false, err
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Idle  bool   `json:"idle"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return false, err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "rejected"
		}
		return false, errors.New(resp.Error)
	}
	return resp.Idle, nil
}

func requestStop(stateDir string) error {
	conn, err := net.DialTimeout("unix", SocketPath(stateDir), 1500*time.Millisecond)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := json.NewEncoder(conn).Encode(map[string]string{"action": "stop"}); err != nil {
		return err
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "rejected"
		}
		return errors.New(resp.Error)
	}
	return nil
}

// SendNote dials the daemon socket and queues text. It does not talk to the API.
func SendNote(stateDir, text string) error {
	conn, err := net.Dial("unix", SocketPath(stateDir))
	if err != nil {
		return fmt.Errorf("23step is not running (%s)", SocketPath(stateDir))
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(map[string]string{"text": text}); err != nil {
		return err
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return err
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "rejected"
		}
		return errors.New(resp.Error)
	}
	return nil
}
