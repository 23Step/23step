package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"

	"github.com/23Step/23step-client/cli/internal/client"
	"github.com/23Step/23step-client/cli/internal/contract"
	"github.com/23Step/23step-client/cli/internal/upload"
)

// ErrNoRun is returned when finalize is asked and the daemon has no open run.
var ErrNoRun = errors.New("no open run")

// runCtrl owns the daemon's current run. Finalize closes it and the next
// click or key opens a fresh run in the same session.
type runCtrl struct {
	mu               sync.Mutex
	cond             *sync.Cond
	cl               *client.Client
	opt              Options
	host             string
	w, h             int
	up               *upload.Uploader
	runID            string
	viewerURL        string
	stepURL          string
	visibility       string
	previous         string
	join             bool
	attachRunID      string
	attachedExternal bool
	finalizing       bool
	inflight         int
	nextPrompt       string
	// drainFn overrides Uploader.Drain in tests.
	drainFn func(context.Context, *upload.Uploader) error
}

func newRunCtrl(cl *client.Client, opt Options, host string, w, h int) *runCtrl {
	r := &runCtrl{
		cl:          cl,
		opt:         opt,
		host:        host,
		w:           w,
		h:           h,
		previous:    opt.PreviousStep,
		join:        opt.JoinSession,
		attachRunID: strings.TrimSpace(opt.AttachRunID),
	}
	r.cond = sync.NewCond(&r.mu)
	return r
}

type runInfo struct {
	ID         string
	ViewerURL  string
	StepURL    string
	Visibility string
}

func (r *runCtrl) info() runInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	return runInfo{ID: r.runID, ViewerURL: r.viewerURL, StepURL: r.stepURL, Visibility: r.visibility}
}

func (r *runCtrl) stats() upload.Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.up == nil {
		return upload.Stats{}
	}
	return r.up.Stats()
}

// setNextPrompt stores the prompt used the next time a run is opened.
// An empty prompt clears the previous turn's title.
func (r *runCtrl) setNextPrompt(prompt string) {
	r.mu.Lock()
	r.nextPrompt = strings.TrimSpace(prompt)
	r.mu.Unlock()
}

// abandonIfRejected drops an uploader the server has already closed so later
// clicks do not keep posting to that run.
func (r *runCtrl) abandonIfRejected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.up != nil && r.up.Rejected() {
		r.dropRejectedLocked()
	}
}

// dropRejectedLocked forgets a run the server closed under the daemon. The turn
// may still be going, so the replacement rejoins the session's open run when
// there is one, and otherwise keeps the prompt that started the closed run.
func (r *runCtrl) dropRejectedLocked() {
	if r.runID != "" {
		r.previous = r.runID
	}
	r.up = nil
	r.runID = ""
	r.attachedExternal = false
	r.opt.RunName = ""
	if r.nextPrompt != "" {
		r.opt.Prompt = r.nextPrompt
		r.nextPrompt = ""
	}
	r.join = r.opt.JoinSession
}

// open creates the run started by `23step start`. Later runs open only from
// a click or a key.
func (r *runCtrl) open(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runID != "" && r.up != nil && !r.up.Rejected() {
		return nil
	}
	return r.openLocked(ctx)
}

// begin reserves the current uploader for one frame. Timer and other
// non-action kinds do not create a run. The caller must finish.
func (r *runCtrl) begin(ctx context.Context, kind string) (up *upload.Uploader, reset bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for r.finalizing {
		r.cond.Wait()
	}
	if r.up != nil && r.up.Rejected() {
		r.dropRejectedLocked()
	}
	if r.runID == "" || r.up == nil {
		if kind != contract.TriggerClick && kind != contract.TriggerKey {
			return nil, false, nil
		}
		if err = r.openLocked(ctx); err != nil {
			return nil, false, err
		}
		reset = true
	}
	r.inflight++
	return r.up, reset, nil
}

// finish submits the frame to the uploader begin returned, then releases it.
// submit is false when the capture produced nothing.
func (r *runCtrl) finish(up *upload.Uploader, it upload.Item, submit bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if submit && up != nil && up == r.up && !up.Rejected() {
		up.Submit(it)
	}
	if r.inflight > 0 {
		r.inflight--
	}
	if r.inflight == 0 {
		r.cond.Broadcast()
	}
}

// finalize drains the current run and closes it with outcome. State is
// cleared only after FinalizeWith succeeds, so a failed drain can be retried.
// Concurrent callers wait; the loser reports that no run is open.
func (r *runCtrl) finalize(ctx context.Context, outcome string) error {
	r.mu.Lock()
	for r.finalizing {
		r.cond.Wait()
	}
	if r.up == nil || r.runID == "" || r.up.Rejected() {
		r.mu.Unlock()
		fmt.Println("no open run")
		return ErrNoRun
	}
	r.finalizing = true
	for r.inflight > 0 {
		r.cond.Wait()
	}
	up := r.up
	id := r.runID
	r.mu.Unlock()

	err := r.drain(ctx, up)
	if err != nil {
		r.finishFinalize(false, "", "")
		return err
	}
	if strings.TrimSpace(outcome) == "" {
		outcome = contract.StepStatusCompleted
	}
	fin, ferr := r.cl.FinalizeWith(ctx, id, contract.FinalizeRequest{Outcome: outcome})
	if ferr != nil {
		r.finishFinalize(false, "", "")
		return ferr
	}
	r.finishFinalize(true, id, outcome)
	fmt.Printf("finalized: run_id=%s frames=%d gaps=%d\n", id, fin.FrameCount, len(fin.Gaps))
	return nil
}

func (r *runCtrl) drain(ctx context.Context, up *upload.Uploader) error {
	if r.drainFn != nil {
		return r.drainFn(ctx, up)
	}
	return up.Drain(ctx)
}

func (r *runCtrl) isAttachedExternal() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attachedExternal
}

// detach drains pending frame uploads on an externally-owned run without
// finalizing the run on the server, so mid-turn browser stops leave the turn open.
func (r *runCtrl) detach(ctx context.Context) error {
	r.mu.Lock()
	for r.finalizing {
		r.cond.Wait()
	}
	if r.up == nil || r.runID == "" || r.up.Rejected() {
		r.mu.Unlock()
		return nil
	}
	r.finalizing = true
	for r.inflight > 0 {
		r.cond.Wait()
	}
	up := r.up
	id := r.runID
	r.mu.Unlock()

	err := r.drain(ctx, up)
	r.mu.Lock()
	if err == nil && r.runID == id {
		r.up = nil
		r.runID = ""
		r.attachedExternal = false
	}
	r.finalizing = false
	r.cond.Broadcast()
	r.mu.Unlock()
	if err != nil {
		return err
	}
	fmt.Printf("detached: run_id=%s\n", id)
	return nil
}

func (r *runCtrl) finishFinalize(ok bool, id, _ string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ok && r.runID == id {
		r.up = nil
		r.runID = ""
		r.previous = id
		r.join = false
		r.attachedExternal = false
		r.opt.RunName = ""
		r.opt.Prompt = r.nextPrompt
		r.nextPrompt = ""
	}
	r.finalizing = false
	r.cond.Broadcast()
}

func (r *runCtrl) openLocked(ctx context.Context) error {
	if r.attachRunID != "" {
		targetID := r.attachRunID
		if herr := r.cl.Heartbeat(ctx, targetID); herr == nil {
			up, err := upload.New(r.cl, targetID, filepath.Join(r.opt.StateDir, "queue", targetID))
			if err != nil {
				return err
			}
			viewerURL := strings.TrimRight(r.cl.Base, "/") + "/runs/" + targetID + "/view"
			stepURL, visibility := viewerURL, ""
			if share, serr := r.cl.Share(ctx, targetID); serr != nil {
				log.Printf("step link: %v", serr)
				stepURL = ""
			} else {
				stepURL = share.StepURL
				visibility = share.Visibility
			}
			r.up = up
			r.runID = targetID
			r.viewerURL = viewerURL
			r.stepURL = stepURL
			r.visibility = visibility
			r.attachedExternal = true
			r.attachRunID = ""
			r.join = false
			fmt.Printf("run_id: %s\n", targetID)
			printStepLink(stepURL, visibility)
			return nil
		} else {
			log.Printf("current run %s unavailable (%v); falling back to session lookup", targetID, herr)
			r.attachRunID = ""
		}
	}
	created, err := r.cl.CreateRun(ctx, contract.CreateRunRequest{
		RunID:          r.attachRunID,
		RunName:        r.opt.RunName,
		Hostname:       r.host,
		ScreenW:        r.w,
		ScreenH:        r.h,
		Scale:          r.opt.Scale,
		Prompt:         r.opt.Prompt,
		SessionID:      r.opt.SessionID,
		JoinSession:    r.join,
		PreviousStep:   r.previous,
		IsBackground:   r.opt.IsBackground,
		BackgroundKind: r.opt.BackgroundKind,
	})
	if err != nil {
		return err
	}
	up, err := upload.New(r.cl, created.RunID, filepath.Join(r.opt.StateDir, "queue", created.RunID))
	if err != nil {
		return err
	}
	stepURL, visibility := created.ViewerURL, ""
	if share, err := r.cl.Share(ctx, created.RunID); err != nil {
		log.Printf("step link: %v", err)
		stepURL = ""
	} else {
		stepURL = share.StepURL
		visibility = share.Visibility
	}
	r.up = up
	r.runID = created.RunID
	r.viewerURL = created.ViewerURL
	r.stepURL = stepURL
	r.visibility = visibility
	r.attachedExternal = false
	r.join = false
	fmt.Printf("run_id: %s\n", created.RunID)
	printStepLink(stepURL, visibility)
	return nil
}
