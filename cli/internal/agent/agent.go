// Package agent runs the capture daemon: X events, screenshots, uploads, status.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/23Step/23step-client/cli/internal/capture"
	"github.com/23Step/23step-client/cli/internal/cdpinput"
	"github.com/23Step/23step-client/cli/internal/client"
	"github.com/23Step/23step-client/cli/internal/contract"
	"github.com/23Step/23step-client/cli/internal/reconcile"
	"github.com/23Step/23step-client/cli/internal/upload"
	"github.com/23Step/23step-client/cli/internal/urlprobe"
	"github.com/23Step/23step-client/cli/internal/x11"
)

// Options for `23step start`.
type Options struct {
	API            string
	Token          string
	TokenSource    client.TokenSource
	RunName        string
	Hostname       string
	Prompt         string
	SessionID      string
	JoinSession    bool
	AttachRunID    string
	DetachOnStop   bool
	PreviousStep   string
	IsBackground   bool
	BackgroundKind string
	StateDir       string
	Debounce       time.Duration
	Settle         time.Duration
	MaxDuration    time.Duration
	Scale          float64
	CDP            string
	Headless       bool
	NoURLs         bool
	NoCDPInput     bool
}

// Status is the file `23step status` prints.
type Status struct {
	State      string `json:"state"`
	PID        int    `json:"pid"`
	RunID      string `json:"run_id,omitempty"`
	Hostname   string `json:"hostname,omitempty"`
	API        string `json:"api,omitempty"`
	ViewerURL  string `json:"viewer_url,omitempty"`
	StepURL    string `json:"step_url,omitempty"`
	Visibility string `json:"visibility,omitempty"`
	Captured   int    `json:"captured"`
	Uploaded   int    `json:"uploaded"`
	Failed     int    `json:"failed"`
	StartedAt  string `json:"started_at,omitempty"`
	UpdatedAt  string `json:"updated_at"`
}

// Start blocks until SIGINT/SIGTERM, then drains uploads and finalizes the run.
func Start(opt Options) error {
	return StartContext(context.Background(), opt)
}

// StartContext blocks until parent is cancelled or SIGINT/SIGTERM arrives, then
// drains uploads and finalizes the run.
func StartContext(parent context.Context, opt Options) error {
	if parent == nil {
		parent = context.Background()
	}
	if opt.Scale == 0 {
		opt.Scale = 1
	}
	if opt.Headless && opt.NoCDPInput {
		return fmt.Errorf("headless mode cannot combine with --no-cdp-input")
	}
	probe := &urlprobe.Probe{Override: opt.CDP}
	var validatedCDP string
	if strings.TrimSpace(opt.CDP) != "" {
		base, ok := probe.DevToolsBase()
		if !ok {
			return fmt.Errorf("cdp url must be 127.0.0.1 or localhost")
		}
		validatedCDP = base
	}
	if err := os.MkdirAll(opt.StateDir, 0o700); err != nil {
		return err
	}
	lock, err := lockState(opt.StateDir)
	if err != nil {
		if opt.JoinSession && validatedCDP != "" && strings.TrimSpace(opt.AttachRunID) != "" {
			if st, serr := ReadStatus(opt.StateDir); serr == nil && st.State == "running" && st.RunID == strings.TrimSpace(opt.AttachRunID) && st.PID > 0 && !processGone(st.PID) {
				return handoffCDPToRunningDaemon(parent, opt, validatedCDP)
			}
		}
		return err
	}
	defer lock.Close()

	scope := newCDPScope(probe, opt.StateDir, opt.SessionID)

	var disp *x11.Display
	if !opt.Headless {
		d, xerr := x11.Open("")
		if xerr == nil {
			disp = d
			defer disp.Close()
		} else {
			if opt.NoCDPInput {
				return xerr
			}
			if strings.TrimSpace(opt.CDP) == "" {
				if base, ok := scope.resolveBase(); !ok || !scope.allowBase(base) {
					return xerr
				}
			}
			log.Printf("x11 unavailable (%v); capturing via cdp", xerr)
		}
	}
	if !opt.NoURLs {
		urlprobe.Default.Override = opt.CDP
	}
	w, h := 1280, 720
	if disp != nil {
		w, h = disp.Size()
	} else if base, ok := scope.resolveBase(); ok && scope.allowBase(base) {
		if cw, ch, vok := cdpinput.ViewportSize(parent, &urlprobe.Probe{Override: base}); vok {
			w, h = cw, ch
		}
	}

	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if opt.MaxDuration > 0 {
		ctx, cancel = context.WithTimeout(parent, opt.MaxDuration)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	defer cancel()
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-sig:
			log.Printf("stopping")
			cancel()
		}
		select {
		case <-ctx.Done():
		case <-sig:
			os.Exit(1)
		}
	}()

	host := ResolveHostname(opt.Hostname)
	var cl *client.Client
	if opt.TokenSource != nil {
		cl = client.NewWithSource(opt.API, opt.TokenSource)
	} else {
		cl = client.New(opt.API, opt.Token)
	}
	if !reconcilerDisabled() {
		go func() {
			_ = reconcile.RunLoop(ctx, reconcile.Options{
				API:         opt.API,
				Token:       opt.Token,
				TokenSource: opt.TokenSource,
				Hostname:    host,
				Interval:    reconcile.DefaultInterval,
			})
		}()
	}
	ctrl := newRunCtrl(cl, opt, host, w, h)
	if err := ctrl.open(ctx); err != nil {
		return err
	}
	info := ctrl.info()
	_ = os.Stdout.Sync()

	st := &Status{
		State:      "running",
		PID:        os.Getpid(),
		RunID:      info.ID,
		Hostname:   host,
		API:        opt.API,
		ViewerURL:  info.ViewerURL,
		StepURL:    info.StepURL,
		Visibility: info.Visibility,
		StartedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	var mu sync.Mutex
	write := func() {
		mu.Lock()
		defer mu.Unlock()
		stats := ctrl.stats()
		st.Uploaded = stats.Uploaded
		st.Failed = stats.Failed
		st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_ = writeStatus(opt.StateDir, st)
	}
	write()
	notes := NewNoteQueue(2 * time.Second)
	notes.Attach(func(seq int, text string) {
		id := ctrl.info().ID
		if id == "" {
			log.Printf("note dropped: no open run")
			return
		}
		nctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := cl.PostNote(nctx, id, seq, text, "daemon"); err != nil {
			log.Printf("note seq=%d: %v", seq, err)
		} else {
			log.Printf("note attached seq=%d", seq)
		}
	})
	noteLn, err := ListenNotes(opt.StateDir, notes)
	if err != nil {
		return err
	}
	defer noteLn.Close()
	fbTracker := NewFeedbackTracker(cl, opt.StateDir, info.ID, info.StepURL, strings.TrimSpace(opt.SessionID) != "")
	noteLn.SetFeedback(fbTracker)
	flushCh := make(chan chan struct{})
	noteLn.SetFinalize(func(prompt string) error {
		ack := make(chan struct{})
		select {
		case flushCh <- ack:
			<-ack
		case <-time.After(5 * time.Second):
			log.Printf("finalize: capture flush timed out")
		}
		ctrl.setNextPrompt(prompt)
		fctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		ferr := ctrl.finalize(fctx, contract.StepStatusCompleted)
		if errors.Is(ferr, ErrNoRun) {
			return ferr
		}
		if ferr != nil {
			return ferr
		}
		fbTracker.Retarget("", "")
		mu.Lock()
		st.State = "idle"
		st.RunID = ""
		mu.Unlock()
		write()
		return nil
	})
	go fbTracker.Run(ctx, 1500*time.Millisecond)
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		var beats int
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				write()
				beats++
				if beats%15 != 0 {
					continue
				}
				id := ctrl.info().ID
				if id == "" {
					continue
				}
				hctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				herr := cl.Heartbeat(hctx, id)
				cancel()
				if errors.Is(herr, client.ErrFinalized) {
					log.Printf("run %s already finalized; stopping uploads", id)
					ctrl.abandonIfRejected()
				}
			}
		}
	}()

	xev := make(chan x11.Event, 256)
	recErr := make(chan error, 1)
	if disp != nil {
		go func() {
			recErr <- disp.Record(ctx, xev)
		}()
	} else {
		close(xev)
	}

	shotCtx, shotCancel := context.WithCancel(context.Background())
	defer shotCancel()
	cdpL := &cdpinput.Listener{
		Probe:       probe,
		Headless:    disp == nil,
		ResolveBase: scope.resolveBase,
		AllowBase:   scope.allowBase,
	}
	cdpDone := make(chan struct{})

	var (
		seq     = readSavedSeq(opt.StateDir, info.ID)
		dedupe  contract.FrameDedupe
		capDone = make(chan struct{})
	)
	go func() {
		defer close(capDone)
		local := make(chan capture.Event, 256)
		gate := &capture.Gate{Window: 50 * time.Millisecond}
		var feed sync.WaitGroup
		feed.Add(1)
		go func() {
			defer feed.Done()
			for ev := range xev {
				ce := capture.Event{
					Kind:        ev.Kind,
					Button:      ev.Button,
					KeyCategory: ev.KeyCategory,
					X:           ev.X,
					Y:           ev.Y,
					At:          ev.When,
				}
				if gate.Allow(ce) {
					local <- ce
				}
			}
		}()
		if !opt.NoCDPInput {
			feed.Add(1)
			go func() {
				defer close(cdpDone)
				cdpL.Run(shotCtx, func(ev capture.Event) {
					if ctx.Err() != nil || !gate.Allow(ev) {
						return
					}
					select {
					case local <- ev:
					case <-ctx.Done():
					default:
					}
				})
			}()
			go func() {
				defer feed.Done()
				select {
				case <-ctx.Done():
				case <-cdpDone:
				}
			}()
		} else {
			close(cdpDone)
		}
		go func() {
			feed.Wait()
			close(local)
		}()
		capture.RunFlush(local, flushCh, opt.Debounce, opt.Settle, func(kind string, ev capture.Event) {
			upl, reset, prepErr := ctrl.begin(shotCtx, kind)
			if prepErr != nil {
				log.Printf("run: %v", prepErr)
				return
			}
			if upl == nil {
				return
			}
			var (
				item   upload.Item
				submit bool
			)
			defer func() { ctrl.finish(upl, item, submit) }()
			if reset {
				inf := ctrl.info()
				seq = readSavedSeq(opt.StateDir, inf.ID)
				dedupe.Reset()
				mu.Lock()
				st.RunID = inf.ID
				st.ViewerURL = inf.ViewerURL
				st.StepURL = inf.StepURL
				st.Visibility = inf.Visibility
				st.State = "running"
				st.Captured = seq
				mu.Unlock()
				fbTracker.Retarget(inf.ID, inf.StepURL)
				write()
			}
			shotStart := time.Now()
			var (
				png                    []byte
				sw, sh                 int
				x, y                   int
				shotInsetX, shotInsetY int
				title                  string
				app                    string
				mon                    contract.Monitor
			)
			pageURL := ev.URL
			if opt.NoURLs {
				pageURL = ""
			}
			if disp == nil || ev.Headless {
				cshot, err := cdpL.Capture(shotCtx, ev)
				if err != nil {
					log.Printf("screenshot: %v", err)
					return
				}
				png, sw, sh = cshot.PNG, cshot.W, cshot.H
				x, y = cshot.X, cshot.Y
				mon = contract.Monitor{Name: "CDP", Index: 0, X: 0, Y: 0, W: sw, H: sh}
				title = ev.Title
				if title == "" {
					title = cshot.Title
				}
				if !opt.NoURLs && pageURL == "" {
					pageURL = cshot.URL
				}
				app = "Chrome"
			} else {
				var pid int
				title, app, pid = disp.ActiveWindow()
				urlCh := make(chan string, 1)
				wantURL := !opt.NoURLs && pageURL == "" && (urlprobe.IsChrome(app) || ev.Element != nil)
				if wantURL {
					go func() {
						defer func() { _ = recover() }()
						pctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
						defer cancel()
						u, _, ok := urlprobe.Lookup(pctx, pid, app)
						if !ok {
							u = urlprobe.Cached(app)
						}
						urlCh <- u
					}()
				}
				rx, ry := ev.X, ev.Y
				if ev.Screen {
					if px, py, ok := disp.PrimaryOrigin(); ok {
						rx, ry = x11.RootFromScreen(ev.X, ev.Y, px, py)
					}
				}
				var shot x11.Shot
				var err error
				switch {
				case kind == contract.TriggerClick || (kind == contract.TriggerKey && ev.Focus):
					shot, err = disp.Capture(true, rx, ry)
				case kind == contract.TriggerKey:
					shot, err = disp.CapturePointer(rx, ry)
				default:
					shot, err = disp.Capture(false, rx, ry)
				}
				if err != nil {
					log.Printf("screenshot: %v", err)
					return
				}
				png, sw, sh = shot.PNG, shot.W, shot.H
				x, y = shot.X, shot.Y
				shotInsetX, shotInsetY = shot.InsetX, shot.InsetY
				mon = contract.Monitor{
					Name: shot.Monitor.Name, Index: shot.Monitor.Index,
					X: shot.Monitor.X, Y: shot.Monitor.Y, W: shot.Monitor.W, H: shot.Monitor.H,
				}
				if ev.Title != "" {
					title = ev.Title
				}
				if app == "" && (ev.URL != "" || ev.Element != nil) {
					app = "Chrome"
				}
				if pageURL == "" && wantURL {
					wait := 100*time.Millisecond - time.Since(shotStart)
					if wait < 0 {
						wait = 0
					}
					timer := time.NewTimer(wait)
					select {
					case pageURL = <-urlCh:
						if !timer.Stop() {
							select {
							case <-timer.C:
							default:
							}
						}
					case <-timer.C:
						pageURL = urlprobe.Cached(app)
					}
				}
			}
			captureMS := time.Since(shotStart).Milliseconds()
			if kind != contract.TriggerClick && kind != contract.TriggerKey {
				x, y = 0, 0
			}
			seq++
			frame := contract.Frame{
				Seq:         seq,
				Trigger:     kind,
				Ts:          shotStart.UTC().Format(time.RFC3339Nano),
				X:           x,
				Y:           y,
				WindowTitle: title,
				App:         app,
				URL:         pageURL,
				Hostname:    host,
				Monitor:     &mon,
				Width:       sw,
				Height:      sh,
				DOMSnapshot: ev.DOMSnapshot,
			}
			uploadPNG := png
			var uploadThumb []byte
			if sig, ident, thumb, fpErr := dedupe.Consider(kind, png, seq); fpErr == nil {
				frame.SHA256 = sig.SHA256
				frame.PHash = sig.PHash
				if sig.Width > 0 && sig.Height > 0 {
					frame.Width = sig.Width
					frame.Height = sig.Height
				}
				if ident > 0 {
					frame.IdenticalToSeq = ident
					uploadPNG = nil
				} else {
					uploadThumb = thumb
				}
			}
			if kind == contract.TriggerClick && ev.Button > 0 {
				b := ev.Button
				frame.Button = &b
			}
			if kind == contract.TriggerKey {
				frame.KeyCategory = ev.KeyCategory
			}
			if ev.Element != nil {
				el := *ev.Element
				frame.Element = &el
				if el.Rect != nil {
					cp := *el.Rect
					frame.Element.Rect = &cp
				}
			}
			if disp == nil || ev.Headless {
				if frame.Element != nil && frame.Element.Rect != nil {
					frame.Element.Rect.Space = contract.RectSpaceViewport
				}
			} else if ev.CSSBox != nil && sw > 0 && sh > 0 {
				px, py, hasPrimary := disp.PrimaryOrigin()
				if !hasPrimary {
					px, py = 0, 0
				}
				rect, ok := cdpinput.PlaceElementRect(*ev.CSSBox, ev.Screen, px, py, mon.X, mon.Y, shotInsetX, shotInsetY, sw, sh)
				if ok {
					rect.Space = contract.RectSpaceScreen
					if frame.Element == nil {
						frame.Element = &contract.Element{}
					}
					frame.Element.Rect = &rect
				} else if frame.Element != nil {
					frame.Element.Rect = nil
				}
			} else if frame.Element != nil {
				frame.Element.Rect = nil
			}
			if text := notes.Take(); text != "" {
				frame.Description = text
				frame.NoteOrigin = "daemon"
			}
			notes.Seen(seq)
			var err error
			if frame, err = contract.ValidateFramePII(frame, false); err != nil {
				log.Printf("frame seq=%d: %v", seq, err)
				return
			}
			item = upload.Item{Frame: frame, PNG: uploadPNG, Thumb: uploadThumb}
			submit = true
			writeSavedSeq(opt.StateDir, ctrl.info().ID, seq)
			mu.Lock()
			st.Captured = seq
			mu.Unlock()
			log.Printf("capture seq=%d trigger=%s event_age_ms=%d capture_ms=%d x=%d y=%d key_category=%s url_set=%t screen=%dx%d monitor=%s@%d,%d",
				seq, kind, shotStart.Sub(ev.At).Milliseconds(), captureMS, x, y, ev.KeyCategory, pageURL != "", sw, sh,
				mon.Name, mon.X, mon.Y)
		})
	}()

	userStop := false
	var runErr error
	select {
	case <-ctx.Done():
		userStop = true
		if disp != nil {
			runErr = <-recErr
		}
	case runErr = <-recErr:
		cancel()
	}
	<-capDone
	shotCancel()
	<-cdpDone
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer drainCancel()
	outcome := contract.StepStatusCompleted
	if !userStop && runErr != nil {
		outcome = contract.StepStatusError
	}
	if opt.DetachOnStop && ctrl.isAttachedExternal() {
		err = ctrl.detach(drainCtx)
	} else {
		err = ctrl.finalize(drainCtx, outcome)
		if errors.Is(err, ErrNoRun) {
			err = nil
		}
	}
	mu.Lock()
	st.State = "stopped"
	if inf := ctrl.info(); inf.ID == "" {
		st.RunID = ""
	}
	mu.Unlock()
	write()
	if err != nil {
		return fmt.Errorf("finalize: %w", err)
	}
	if !userStop && runErr != nil {
		return runErr
	}
	return nil
}

func lockState(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "23step.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("already running (lock %s)", filepath.Join(dir, "23step.lock"))
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	fmt.Fprintf(f, "%d\n", os.Getpid())
	_ = f.Sync()
	return f, nil
}

func writeStatus(dir string, st *Status) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "status.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadStatus loads status.json.
func ReadStatus(dir string) (Status, error) {
	var st Status
	b, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(b, &st)
	return st, err
}

// Stop signals the running daemon and waits until it has exited.
// A zombie counts as exited: the process has finished, and only its parent
// has not reaped it yet. Kill(pid, 0) still succeeds for a zombie, which is
// why a clean finalize used to be reported as "did not exit".
func Stop(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "23step.lock"))
	if err != nil {
		return fmt.Errorf("no running 23step (no lock file)")
	}
	var pid int
	if _, err := fmt.Sscanf(string(b), "%d", &pid); err != nil || pid <= 0 {
		return fmt.Errorf("lock file has no pid")
	}
	if processGone(pid) || lockReleased(dir) {
		fmt.Println("stopped")
		printSavedStep(dir)
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if processGone(pid) || lockReleased(dir) {
			fmt.Println("stopped")
			printSavedStep(dir)
			return nil
		}
		return fmt.Errorf("signal %d: %w", pid, err)
	}
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if processGone(pid) || lockReleased(dir) {
			fmt.Println("stopped")
			printSavedStep(dir)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("pid %d did not exit", pid)
}

func printSavedStep(dir string) {
	st, err := ReadStatus(dir)
	if err != nil {
		return
	}
	printStepLink(st.StepURL, st.Visibility)
}

func printStepLink(stepURL, visibility string) {
	fmt.Print(stepLinkText(stepURL, visibility))
}

func stepLinkText(stepURL, visibility string) string {
	if stepURL == "" {
		return ""
	}
	out := "step_url: " + stepURL + "\n"
	if visibility != contract.VisPublic {
		out += "sign in to view\n"
	}
	return out
}

func lockReleased(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, "23step.lock"), os.O_RDWR, 0)
	if err != nil {
		return true
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return true
}

func processGone(pid int) bool {
	if pid <= 0 {
		return true
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 || i+2 >= len(s) {
		return false
	}
	fields := strings.Fields(s[i+2:])
	return len(fields) > 0 && fields[0] == "Z"
}

func reconcilerDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_DISABLE_RECONCILER"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// ResolveHostname returns the cleaned machine hostname from override,
// STEP23_HOSTNAME, or os.Hostname().
func ResolveHostname(override string) string {
	if h := contract.CleanHostname(override); h != "" {
		return h
	}
	if h := contract.CleanHostname(os.Getenv("STEP23_HOSTNAME")); h != "" {
		return h
	}
	raw, err := os.Hostname()
	if err != nil {
		return ""
	}
	return contract.CleanHostname(raw)
}

// DefaultStateDir is $XDG_DATA_HOME/23step or ~/.local/share/23step.
func DefaultStateDir() (string, error) {
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "23step"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "23step"), nil
}
