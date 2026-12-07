package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// rolloutStateObject holds the gradual prod rollout in the dist bucket. The
// rollout scripts write it (write_rollout_state in deploy/lib.sh). It is not an
// environment variable because a Cloud Run revision's environment is fixed when
// the revision is created: the base revision would never learn of a rollout, and
// the target would never see it advance or end. It is not in distAllowlist, so
// /dist/ does not serve it.
const rolloutStateObject = "rollout-state.json"

const (
	// rolloutStateTTL bounds how long an instance acts on a superseded state.
	rolloutStateTTL = 10 * time.Second
	// rolloutStateRefreshAhead triggers an asynchronous refresh before the TTL
	// expires under active traffic so user requests do not block on GCS reads.
	rolloutStateRefreshAhead = 6 * time.Second
	// rolloutStateMaxAge is how long a state survives failed reads. After it the
	// server acts as if no rollout is active and serves every user itself.
	rolloutStateMaxAge      = 5 * time.Minute
	rolloutStateReadTimeout = time.Second
	// rolloutStateFresh is the age up to which a state may be relied on to say
	// there is no rollout. deploy-env.sh waits longer than this between
	// publishing a rollout and splitting traffic.
	rolloutStateFresh   = rolloutStateTTL + rolloutStateReadTimeout
	maxRolloutStateSize = 64 << 10
)

// rolloutState is the gradual rollout in progress. The zero value is none.
type rolloutState struct {
	published          bool // read from the object, not assumed from its absence
	base, target       string
	pct                int
	baseURL, targetURL *url.URL
}

// inProgress reports whether traffic may be split between base and target. It
// holds at 0% (about to start, or rolling back) and at 100% (completing) too:
// the scripts clear the state only once traffic has moved.
func (st rolloutState) inProgress() bool {
	return st.base != "" && st.target != "" && !strings.EqualFold(st.base, st.target)
}

// revisionURL returns the URL of one of the two revisions in the rollout. The
// base revision needs it: its own STEP23_REVISIONS predates the target.
func (st rolloutState) revisionURL(rev string) *url.URL {
	switch {
	case rev == "":
		return nil
	case strings.EqualFold(rev, st.target):
		return st.targetURL
	case strings.EqualFold(rev, st.base):
		return st.baseURL
	}
	return nil
}

func parseRolloutState(raw []byte) (rolloutState, error) {
	var in struct {
		Base      string `json:"base"`
		Target    string `json:"target"`
		Pct       int    `json:"pct"`
		BaseURL   string `json:"base_url"`
		TargetURL string `json:"target_url"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return rolloutState{}, err
	}
	if in.Pct < 0 || in.Pct > 100 {
		return rolloutState{}, fmt.Errorf("rollout pct %d is out of range", in.Pct)
	}
	st := rolloutState{published: true, base: strings.TrimSpace(in.Base), target: strings.TrimSpace(in.Target), pct: in.Pct}
	var err error
	if st.baseURL, err = parseRolloutURL(in.BaseURL); err != nil {
		return rolloutState{}, err
	}
	if st.targetURL, err = parseRolloutURL(in.TargetURL); err != nil {
		return rolloutState{}, err
	}
	return st, nil
}

// parseRolloutURL accepts only a tagged Cloud Run URL, because requests carrying
// a user's session cookie are proxied to it.
func parseRolloutURL(raw string) (*url.URL, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" || !strings.HasSuffix(u.Host, ".run.app") || u.User != nil {
		return nil, fmt.Errorf("rollout URL %q is not a Cloud Run URL", raw)
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// rolloutCache is refreshed by requests rather than a goroutine: Cloud Run
// gives an instance no CPU between requests.
type rolloutCache struct {
	refresh sync.Mutex // held while reading

	mu      sync.Mutex
	state   rolloutState
	okAt    time.Time // last successful read
	triedAt time.Time // last read
}

type rolloutSnapshot struct {
	state       rolloutState
	usable      bool // recent enough to route by
	fresh       bool // recent enough to prove there is no rollout
	due         bool // time to read again
	refreshSoon bool // approaching TTL; eligible for non-blocking background refresh
}

func (c *rolloutCache) get(now time.Time) rolloutSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	age := time.Duration(0)
	if !c.triedAt.IsZero() {
		age = now.Sub(c.triedAt)
	}
	snap := rolloutSnapshot{
		due:         c.triedAt.IsZero() || age >= rolloutStateTTL,
		refreshSoon: !c.triedAt.IsZero() && age >= rolloutStateRefreshAhead && age < rolloutStateTTL,
	}
	if c.okAt.IsZero() || now.Sub(c.okAt) >= rolloutStateMaxAge {
		return snap
	}
	snap.state, snap.usable = c.state, true
	snap.fresh = now.Sub(c.okAt) <= rolloutStateFresh
	return snap
}

// reset makes the next request read again (used in tests).
func (c *rolloutCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state, c.okAt, c.triedAt = rolloutState{}, time.Time{}, time.Time{}
}

// put records a read that began at now.
func (c *rolloutCache) put(st rolloutState, err error, now time.Time) (changed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.triedAt = now
	if err != nil {
		return false
	}
	changed = c.state.base != st.base || c.state.target != st.target || c.state.pct != st.pct
	c.state, c.okAt = st, now
	return changed
}

// rolloutDisabled reports whether this server runs in a single-service / unified
// pre-prod environment (e.g., dev or staging) where gradual multi-revision
// traffic splitting is never used and rollout-state.json does not need to be read.
func (s *Server) rolloutDisabled() bool {
	if s == nil {
		return true
	}
	if s.serveApp && s.serveMCP {
		return true
	}
	env := s.envName()
	return env == "dev" || env == "staging"
}

// currentRollout returns the gradual rollout in progress, or the zero value.
func (s *Server) currentRollout(ctx context.Context) rolloutState {
	return s.rolloutForRequest(ctx, false).state
}

// rolloutForRequest returns rollout state for live HTTP requests without blocking
// user requests on GCS refreshes whenever a cached state is already usable or
// refresh-ahead can update it in the background before the TTL expires.
func (s *Server) rolloutForRequest(ctx context.Context, requireFresh bool) rolloutSnapshot {
	if s.revisionTag == "" {
		return rolloutSnapshot{}
	}
	if s.rolloutDisabled() {
		return rolloutSnapshot{state: rolloutState{published: true}, usable: true, fresh: true}
	}
	now := time.Now()
	snap := s.rollout.get(now)
	if !snap.due {
		if snap.refreshSoon {
			s.startRolloutRefreshAsync()
		}
		return snap
	}
	if snap.usable && !requireFresh {
		s.startRolloutRefreshAsync()
		return snap
	}
	return s.rolloutAt(ctx, now)
}

func (s *Server) startRolloutRefreshAsync() {
	c := s.rollout
	if c == nil || !c.refresh.TryLock() {
		return
	}
	run := func() {
		defer c.refresh.Unlock()
		now := time.Now()
		if snap := c.get(now); !snap.due && !snap.refreshSoon {
			return
		}
		readCtx, cancel := context.WithTimeout(context.Background(), rolloutStateReadTimeout)
		defer cancel()
		next, err := s.readRolloutState(readCtx)
		if err != nil {
			log.Printf("rollout state: %v", err)
		}
		if c.put(next, err, now) {
			log.Printf("rollout state: base=%q target=%q pct=%d", next.base, next.target, next.pct)
		}
	}
	if s.runCache != nil {
		s.runCache.mu.Lock()
		if s.runCache.closed {
			s.runCache.mu.Unlock()
			c.refresh.Unlock()
			return
		}
		s.runCache.bgWG.Add(1)
		s.runCache.mu.Unlock()
		go func() {
			defer s.runCache.bgWG.Done()
			run()
		}()
		return
	}
	go run()
}

// rolloutAt reads the object at most once per TTL. The request that reads waits
// for it, and so do others when there is no usable state yet.
func (s *Server) rolloutAt(ctx context.Context, now time.Time) rolloutSnapshot {
	if s.revisionTag == "" {
		return rolloutSnapshot{} // not a deployed revision
	}
	if s.rolloutDisabled() {
		return rolloutSnapshot{state: rolloutState{published: true}, usable: true, fresh: true}
	}
	c := s.rollout
	snap := c.get(now)
	if !snap.due {
		return snap
	}
	if snap.usable {
		// One request refreshes. The rest use the state they have.
		if !c.refresh.TryLock() {
			return snap
		}
	} else {
		c.refresh.Lock()
	}
	defer c.refresh.Unlock()
	if snap = c.get(now); !snap.due {
		return snap
	}
	// The result is shared, so it must not depend on one client staying connected.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rolloutStateReadTimeout)
	defer cancel()
	next, err := s.readRolloutState(readCtx)
	if err != nil {
		log.Printf("rollout state: %v", err)
	}
	if c.put(next, err, now) {
		log.Printf("rollout state: base=%q target=%q pct=%d", next.base, next.target, next.pct)
	}
	return c.get(now)
}

// readRolloutState reads the object. A missing one is unpublished: nothing to
// route by, but no proof that traffic is not split either.
func (s *Server) readRolloutState(ctx context.Context) (rolloutState, error) {
	rc, err := s.openRolloutState(ctx)
	if errors.Is(err, errNotFound) {
		return rolloutState{}, nil
	}
	if err != nil {
		return rolloutState{}, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, maxRolloutStateSize))
	if err != nil {
		return rolloutState{}, err
	}
	return parseRolloutState(raw)
}

func (s *Server) openRolloutState(ctx context.Context) (io.ReadCloser, error) {
	if s.distDir != "" {
		f, err := os.Open(filepath.Join(s.distDir, rolloutStateObject))
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNotFound
		}
		return f, err
	}
	if opener, ok := s.store.(interface {
		OpenDist(context.Context, string) (io.ReadCloser, error)
	}); ok {
		return opener.OpenDist(ctx, rolloutStateObject)
	}
	return nil, errNotFound
}

// cohortTarget returns the revision that must serve email when it is not this
// one. A revision outside the rollout, such as an emergency deploy made during
// it, keeps its users.
func (s *Server) cohortTarget(ctx context.Context, email string) (*url.URL, bool) {
	if !s.serveApp {
		// The URLs in the rollout state are step23-app's.
		return nil, false
	}
	st := s.currentRollout(ctx)
	if !st.inProgress() || (!s.matchesSelfRevision(st.base) && !s.matchesSelfRevision(st.target)) {
		return nil, false
	}
	desired := cohortRevision(email, st.target, st.base, st.pct)
	if s.matchesSelfRevision(desired) {
		return nil, false
	}
	if u := st.revisionURL(desired); u != nil {
		return u, true
	}
	return s.lookupRevisionURL(desired)
}

// recordedRevisionURL resolves a revision recorded for a member. During a
// rollout the base revision learns the target's URL only from the state.
func (s *Server) recordedRevisionURL(ctx context.Context, keys ...string) (*url.URL, bool) {
	if u, ok := s.lookupRevisionURL(keys...); ok {
		return u, true
	}
	if !s.serveApp {
		return nil, false
	}
	st := s.currentRollout(ctx)
	for _, k := range keys {
		if u := st.revisionURL(strings.TrimSpace(k)); u != nil {
			return u, true
		}
	}
	return nil, false
}
