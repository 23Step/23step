package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/preview"
	"github.com/23Step/23step/server/internal/tenant"
)

const (
	maxCachedManifests   = 2048
	maxCachedStoredRuns  = 4096
	maxCachedShares      = 4096
	maxCachedFrameReady  = 16384
	maxCachedAnnotations = 1024
	maxCachedRunOwners   = 4096
	maxCachedChainViews  = 512
	liveManifestTTL      = 10 * time.Second
	liveSnapshotTTL      = 2 * time.Second
	livePluginsTTL       = 2 * time.Second
	liveUserQuestionsTTL = 10 * time.Second
	orgCacheTTL          = 10 * time.Second
	orgPluginSubsTTL     = 10 * time.Second
	runAnnotationsTTL    = 15 * time.Second
	runOwnerStateTTL     = 1500 * time.Millisecond
	chainViewTTL         = 2 * time.Second
	monthlyRunsTTL       = 15 * time.Second
	notifPrefsTTL        = 15 * time.Second
	gcSweepMinInterval   = 45 * time.Second
	manifestFetchPar     = 8
)

type cachedRunManifest struct {
	Finalized      bool
	FinalizedAt    string
	Outcome        string
	OutcomeDetail  string
	Killed         bool
	Hostname       string
	ScreenW        int
	ScreenH        int
	Frames         []contract.StoredFrame
	FrameCountHint int
	FetchedAt      time.Time
}

type frameReadyKey struct {
	runID  string
	branch string
	seq    int
}

type manifestInflight struct {
	done chan struct{}
	val  cachedRunManifest
	err  error
}

type cachedLiveSnap struct {
	agents []LiveAgent
	at     time.Time
}

type liveSnapInflight struct {
	done   chan struct{}
	gen    uint64
	agents []LiveAgent
	err    error
}

type cachedLivePlugins struct {
	plugins    []LivePluginItem
	lastlooks    []LiveLastLook
	byLastLookSid map[string]LiveLastLook
	seq        uint64
	at         time.Time
}

type livePluginsInflight struct {
	done       chan struct{}
	gen        uint64
	seq        uint64
	plugins    []LivePluginItem
	lastlooks    []LiveLastLook
	byLastLookSid map[string]LiveLastLook
}

type cachedOrgEntry struct {
	org tenant.Org
	seq uint64
	at  time.Time
}

type cachedOrgSubsEntry struct {
	subs []tenant.PluginSubscription
	seq  uint64
	at   time.Time
}

type cachedLiveUserQuestions struct {
	items []contract.UserQuestionRecord
	seq   uint64
	at    time.Time
}

type cachedRunAnnotations struct {
	raw map[string][]byte
	at  time.Time
}

type annInflightCall struct {
	done chan struct{}
	raw  map[string][]byte
	err  error
}

type cachedRunOwner struct {
	orgID      string
	ownerEmail string
	exists     bool
	at         time.Time
}

type cachedSessionChain struct {
	orgID   string
	visible []tenant.RunMeta
	stats   []runStats
	at      time.Time
}

type cachedMonthlyCount struct {
	count int
	at    time.Time
}

type cachedNotifSettings struct {
	prefs tenant.NotificationSettings
	at    time.Time
}

type stepRunCache struct {
	mu           sync.Mutex
	closed       bool
	manifests    map[string]cachedRunManifest
	manifestKeys []string
	inflight     map[string]*manifestInflight

	storedRuns    map[string]contract.Run
	storedRunKeys []string

	shares     map[string]contract.Share
	shareKeys  []string
	shareByRun map[string]string

	frameReady map[frameReadyKey]struct{}
	readyByRun map[string][]frameReadyKey
	readyCount int

	annotations map[string]cachedRunAnnotations
	annKeys     []string
	annInflight map[string]*annInflightCall

	runOwners    map[string]cachedRunOwner
	runOwnerKeys []string

	chainViews   map[string]cachedSessionChain
	chainByOrg   map[string][]string
	monthlyRuns  map[string]cachedMonthlyCount
	notifPrefs   map[string]cachedNotifSettings
	notifByOrg   map[string][]string

	liveGen             map[string]uint64
	liveSnaps           map[string]cachedLiveSnap
	liveByOrg           map[string][]string
	liveInflight        map[string]*liveSnapInflight
	livePlugins         map[string]cachedLivePlugins
	livePluginsByOrg    map[string][]string
	livePluginsInflight map[string]*livePluginsInflight
	orgs                map[string]cachedOrgEntry
	orgPluginSubs       map[string]cachedOrgSubsEntry
	liveUserQuestions   map[string]cachedLiveUserQuestions
	progressCal         map[string]orgProgressCalibration

	lastSweep        map[string]time.Time
	lastStaleReap    map[string]time.Time
	staleReapRunning map[string]bool
	bgWG             sync.WaitGroup
}

func newStepRunCache() *stepRunCache {
	return &stepRunCache{
		manifests:           make(map[string]cachedRunManifest),
		inflight:            make(map[string]*manifestInflight),
		storedRuns:          make(map[string]contract.Run),
		shares:              make(map[string]contract.Share),
		shareByRun:          make(map[string]string),
		frameReady:          make(map[frameReadyKey]struct{}),
		readyByRun:          make(map[string][]frameReadyKey),
		annotations:         make(map[string]cachedRunAnnotations),
		annInflight:         make(map[string]*annInflightCall),
		runOwners:           make(map[string]cachedRunOwner),
		chainViews:          make(map[string]cachedSessionChain),
		chainByOrg:          make(map[string][]string),
		monthlyRuns:         make(map[string]cachedMonthlyCount),
		notifPrefs:          make(map[string]cachedNotifSettings),
		notifByOrg:          make(map[string][]string),
		liveGen:             make(map[string]uint64),
		liveSnaps:           make(map[string]cachedLiveSnap),
		liveByOrg:           make(map[string][]string),
		liveInflight:        make(map[string]*liveSnapInflight),
		livePlugins:         make(map[string]cachedLivePlugins),
		livePluginsByOrg:    make(map[string][]string),
		livePluginsInflight: make(map[string]*livePluginsInflight),
		orgs:                make(map[string]cachedOrgEntry),
		orgPluginSubs:       make(map[string]cachedOrgSubsEntry),
		liveUserQuestions:   make(map[string]cachedLiveUserQuestions),
		progressCal:         make(map[string]orgProgressCalibration),
		lastSweep:           make(map[string]time.Time),
		lastStaleReap:       make(map[string]time.Time),
		staleReapRunning:    make(map[string]bool),
	}
}

func (c *stepRunCache) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.bgWG.Wait()
}

func (c *stepRunCache) getManifest(runID string, wantFinalized bool, frameCountHint int, now time.Time) (cachedRunManifest, bool) {
	if c == nil || runID == "" {
		return cachedRunManifest{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.manifests[runID]
	if !ok {
		return cachedRunManifest{}, false
	}
	if wantFinalized {
		if !entry.Finalized {
			return cachedRunManifest{}, false
		}
		if len(entry.Frames) == 0 && frameCountHint > 0 && entry.FrameCountHint < frameCountHint {
			return cachedRunManifest{}, false
		}
		return entry, true
	}
	if entry.Finalized {
		return entry, true
	}
	if (frameCountHint < 0 || entry.FrameCountHint == frameCountHint) && now.Sub(entry.FetchedAt) <= liveManifestTTL {
		return entry, true
	}
	return cachedRunManifest{}, false
}

func (c *stepRunCache) putManifest(runID string, entry cachedRunManifest) {
	if c == nil || runID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.manifests[runID]; !exists {
		if len(c.manifestKeys) >= maxCachedManifests {
			evict := c.manifestKeys[0]
			c.manifestKeys = c.manifestKeys[1:]
			delete(c.manifests, evict)
		}
		c.manifestKeys = append(c.manifestKeys, runID)
	}
	c.manifests[runID] = entry
}

func (c *stepRunCache) appendLiveFrame(runID string, frame contract.StoredFrame, now time.Time) {
	if c == nil || runID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.manifests[runID]
	if !ok || entry.Finalized {
		return
	}
	next := make([]contract.StoredFrame, 0, len(entry.Frames)+1)
	inserted := false
	for _, f := range entry.Frames {
		if !inserted {
			if f.Branch == frame.Branch && f.Seq == frame.Seq {
				next = append(next, frame)
				inserted = true
				continue
			}
			if frame.Branch < f.Branch || (frame.Branch == f.Branch && frame.Seq < f.Seq) {
				next = append(next, frame)
				inserted = true
			}
		}
		next = append(next, f)
	}
	if !inserted {
		next = append(next, frame)
	}
	entry.Frames = next
	entry.FrameCountHint = len(next)
	entry.FetchedAt = now
	if entry.Hostname == "" && frame.Hostname != "" {
		entry.Hostname = frame.Hostname
	}
	c.manifests[runID] = entry
}

func (c *stepRunCache) invalidateRun(runID string) {
	if c == nil || runID == "" {
		return
	}
	c.mu.Lock()
	delete(c.manifests, runID)
	c.mu.Unlock()
}

func (c *stepRunCache) evictRun(runID string) {
	if c == nil || runID == "" {
		return
	}
	c.mu.Lock()
	delete(c.manifests, runID)
	delete(c.storedRuns, runID)
	delete(c.annotations, runID)
	delete(c.runOwners, runID)
	if sid := c.shareByRun[runID]; sid != "" {
		delete(c.shares, sid)
		delete(c.shareByRun, runID)
	}
	if keys := c.readyByRun[runID]; len(keys) > 0 {
		for _, k := range keys {
			if _, ok := c.frameReady[k]; ok {
				delete(c.frameReady, k)
				c.readyCount--
			}
		}
		delete(c.readyByRun, runID)
	}
	for k := range c.chainViews {
		if strings.HasPrefix(k, runID+"\x00") {
			delete(c.chainViews, k)
		}
	}
	c.mu.Unlock()
}

func (c *stepRunCache) getShare(shareID string) (contract.Share, bool) {
	if c == nil || shareID == "" {
		return contract.Share{}, false
	}
	c.mu.Lock()
	sh, ok := c.shares[shareID]
	c.mu.Unlock()
	return sh, ok
}

func (c *stepRunCache) getShareByRun(runID string) (string, bool) {
	if c == nil || runID == "" {
		return "", false
	}
	c.mu.Lock()
	sid := c.shareByRun[runID]
	c.mu.Unlock()
	return sid, sid != ""
}

func (c *stepRunCache) putShare(sh contract.Share) {
	if c == nil || sh.ShareID == "" || sh.RunID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.shares[sh.ShareID]; !exists {
		if len(c.shareKeys) >= maxCachedShares {
			evict := c.shareKeys[0]
			c.shareKeys = c.shareKeys[1:]
			if old, ok := c.shares[evict]; ok {
				if c.shareByRun[old.RunID] == evict {
					delete(c.shareByRun, old.RunID)
				}
			}
			delete(c.shares, evict)
		}
		c.shareKeys = append(c.shareKeys, sh.ShareID)
	}
	c.shares[sh.ShareID] = sh
	c.shareByRun[sh.RunID] = sh.ShareID
}

func (c *stepRunCache) isReady(runID, branch string, seq int) bool {
	if c == nil || runID == "" || seq <= 0 {
		return false
	}
	k := frameReadyKey{runID: runID, branch: contract.NormalizeBranch(branch), seq: seq}
	c.mu.Lock()
	_, ok := c.frameReady[k]
	c.mu.Unlock()
	return ok
}

func (c *stepRunCache) markReady(runID, branch string, seq int) {
	if c == nil || runID == "" || seq <= 0 {
		return
	}
	k := frameReadyKey{runID: runID, branch: contract.NormalizeBranch(branch), seq: seq}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.frameReady[k]; exists {
		return
	}
	if c.readyCount >= maxCachedFrameReady {
		c.frameReady = make(map[frameReadyKey]struct{}, 1024)
		c.readyByRun = make(map[string][]frameReadyKey, 256)
		c.readyCount = 0
	}
	c.frameReady[k] = struct{}{}
	c.readyByRun[runID] = append(c.readyByRun[runID], k)
	c.readyCount++
}

func (c *stepRunCache) getStoredRun(runID string) (contract.Run, bool) {
	if c == nil || runID == "" {
		return contract.Run{}, false
	}
	c.mu.Lock()
	r, ok := c.storedRuns[runID]
	c.mu.Unlock()
	return r, ok
}

func (c *stepRunCache) putStoredRun(runID string, run contract.Run) {
	if c == nil || runID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.storedRuns[runID]; !exists {
		if len(c.storedRunKeys) >= maxCachedStoredRuns {
			evict := c.storedRunKeys[0]
			c.storedRunKeys = c.storedRunKeys[1:]
			delete(c.storedRuns, evict)
		}
		c.storedRunKeys = append(c.storedRunKeys, runID)
	}
	c.storedRuns[runID] = run
}

func (c *stepRunCache) invalidateOrgLive(orgID string) {
	if c == nil || orgID == "" {
		return
	}
	c.mu.Lock()
	c.liveGen[orgID]++
	for _, k := range c.liveByOrg[orgID] {
		delete(c.liveSnaps, k)
	}
	delete(c.liveByOrg, orgID)
	for _, pk := range c.livePluginsByOrg[orgID] {
		delete(c.livePlugins, pk)
	}
	delete(c.livePluginsByOrg, orgID)
	delete(c.orgs, orgID)
	delete(c.orgPluginSubs, orgID)
	delete(c.liveUserQuestions, orgID)
	for _, ck := range c.chainByOrg[orgID] {
		delete(c.chainViews, ck)
	}
	delete(c.chainByOrg, orgID)
	delete(c.monthlyRuns, orgID)
	for _, nk := range c.notifByOrg[orgID] {
		delete(c.notifPrefs, nk)
	}
	delete(c.notifByOrg, orgID)
	c.mu.Unlock()
}

func (c *stepRunCache) getOrg(orgID string, seq uint64, now time.Time) (tenant.Org, bool) {
	if c == nil || orgID == "" {
		return tenant.Org{}, false
	}
	c.mu.Lock()
	entry, ok := c.orgs[orgID]
	if !ok || entry.seq != seq || now.Sub(entry.at) > orgCacheTTL {
		c.mu.Unlock()
		return tenant.Org{}, false
	}
	o := entry.org
	c.mu.Unlock()
	return o, true
}

func (c *stepRunCache) putOrg(orgID string, org tenant.Org, seq uint64, now time.Time) {
	if c == nil || orgID == "" {
		return
	}
	c.mu.Lock()
	if len(c.orgs) >= 512 {
		c.orgs = make(map[string]cachedOrgEntry, 64)
	}
	c.orgs[orgID] = cachedOrgEntry{org: org, seq: seq, at: now}
	c.mu.Unlock()
}

func (c *stepRunCache) getOrgPluginSubs(orgID string, seq uint64, now time.Time) ([]tenant.PluginSubscription, bool) {
	if c == nil || orgID == "" {
		return nil, false
	}
	c.mu.Lock()
	entry, ok := c.orgPluginSubs[orgID]
	if !ok || entry.seq != seq || now.Sub(entry.at) > orgPluginSubsTTL {
		c.mu.Unlock()
		return nil, false
	}
	cp := make([]tenant.PluginSubscription, len(entry.subs))
	copy(cp, entry.subs)
	c.mu.Unlock()
	return cp, true
}

func (c *stepRunCache) currentLiveGen(orgID string) uint64 {
	if c == nil || orgID == "" {
		return 0
	}
	c.mu.Lock()
	g := c.liveGen[orgID]
	c.mu.Unlock()
	return g
}

func (c *stepRunCache) getLiveUserQuestions(orgID string, seq uint64, now time.Time) ([]contract.UserQuestionRecord, bool) {
	if c == nil || orgID == "" {
		return nil, false
	}
	c.mu.Lock()
	entry, ok := c.liveUserQuestions[orgID]
	if !ok || entry.seq != seq || now.Sub(entry.at) > liveUserQuestionsTTL {
		c.mu.Unlock()
		return nil, false
	}
	cp := make([]contract.UserQuestionRecord, len(entry.items))
	copy(cp, entry.items)
	c.mu.Unlock()
	return cp, true
}

func (c *stepRunCache) putLiveUserQuestions(orgID string, items []contract.UserQuestionRecord, seq uint64, now time.Time) {
	if c == nil || orgID == "" {
		return
	}
	cp := make([]contract.UserQuestionRecord, len(items))
	copy(cp, items)
	c.mu.Lock()
	if c.liveGen[orgID] != seq {
		c.mu.Unlock()
		return
	}
	if len(c.liveUserQuestions) >= 512 {
		c.liveUserQuestions = make(map[string]cachedLiveUserQuestions, 64)
	}
	c.liveUserQuestions[orgID] = cachedLiveUserQuestions{items: cp, seq: seq, at: now}
	c.mu.Unlock()
}

func (c *stepRunCache) putOrgPluginSubs(orgID string, subs []tenant.PluginSubscription, seq uint64, now time.Time) {
	if c == nil || orgID == "" {
		return
	}
	cp := make([]tenant.PluginSubscription, len(subs))
	copy(cp, subs)
	c.mu.Lock()
	if len(c.orgPluginSubs) >= 512 {
		c.orgPluginSubs = make(map[string]cachedOrgSubsEntry, 64)
	}
	c.orgPluginSubs[orgID] = cachedOrgSubsEntry{subs: cp, seq: seq, at: now}
	c.mu.Unlock()
}

func (c *stepRunCache) getLivePlugins(key string, seq uint64, now time.Time) ([]LivePluginItem, []LiveLastLook, map[string]LiveLastLook, bool) {
	if c == nil || key == "" {
		return nil, nil, nil, false
	}
	c.mu.Lock()
	entry, ok := c.livePlugins[key]
	if !ok || entry.seq != seq || now.Sub(entry.at) > livePluginsTTL {
		c.mu.Unlock()
		return nil, nil, nil, false
	}
	var plugins []LivePluginItem
	if len(entry.plugins) > 0 {
		plugins = make([]LivePluginItem, len(entry.plugins))
		copy(plugins, entry.plugins)
	}
	var lastlooks []LiveLastLook
	if len(entry.lastlooks) > 0 {
		lastlooks = make([]LiveLastLook, len(entry.lastlooks))
		copy(lastlooks, entry.lastlooks)
	}
	byLastLook := entry.byLastLookSid
	c.mu.Unlock()
	return plugins, lastlooks, byLastLook, true
}

func (c *stepRunCache) putLivePlugins(orgID, key string, gen uint64, plugins []LivePluginItem, lastlooks []LiveLastLook, byLastLookSid map[string]LiveLastLook, seq uint64, now time.Time) {
	if c == nil || orgID == "" || key == "" {
		return
	}
	var cpPlugins []LivePluginItem
	if len(plugins) > 0 {
		cpPlugins = make([]LivePluginItem, len(plugins))
		copy(cpPlugins, plugins)
	}
	var cpLastLooks []LiveLastLook
	if len(lastlooks) > 0 {
		cpLastLooks = make([]LiveLastLook, len(lastlooks))
		copy(cpLastLooks, lastlooks)
	}
	c.mu.Lock()
	if c.liveGen[orgID] != gen {
		c.mu.Unlock()
		return
	}
	if _, exists := c.livePlugins[key]; !exists {
		if len(c.livePlugins) >= 512 {
			c.livePlugins = make(map[string]cachedLivePlugins, 64)
			c.livePluginsByOrg = make(map[string][]string, 32)
		}
		c.livePluginsByOrg[orgID] = append(c.livePluginsByOrg[orgID], key)
	}
	c.livePlugins[key] = cachedLivePlugins{
		plugins:       cpPlugins,
		lastlooks:     cpLastLooks,
		byLastLookSid: byLastLookSid,
		seq:           seq,
		at:            now,
	}
	c.mu.Unlock()
}

func (s *Server) cachedOrg(ctx context.Context, orgID string, now time.Time) (tenant.Org, error) {
	if s == nil || s.accounts == nil || orgID == "" {
		return tenant.Org{}, tenant.ErrNotFound
	}
	seq := s.accounts.OrgWriteSeq()
	if s.runCache != nil {
		if o, ok := s.runCache.getOrg(orgID, seq, now); ok {
			return o, nil
		}
	}
	o, err := s.accounts.Org(ctx, orgID)
	if err == nil && s.runCache != nil {
		s.runCache.putOrg(orgID, o, seq, now)
	}
	return o, err
}

func (s *Server) cachedOrgPluginSubs(ctx context.Context, orgID string, now time.Time) ([]tenant.PluginSubscription, error) {
	if s == nil || s.accounts == nil || orgID == "" {
		return nil, nil
	}
	seq := s.accounts.PluginWriteSeq()
	if s.runCache != nil {
		if subs, ok := s.runCache.getOrgPluginSubs(orgID, seq, now); ok {
			return subs, nil
		}
	}
	subs, err := s.accounts.ListOrgPluginSubscriptions(ctx, orgID)
	if err == nil && s.runCache != nil {
		s.runCache.putOrgPluginSubs(orgID, subs, seq, now)
	}
	return subs, err
}

func (c *stepRunCache) getNotifPrefs(key string, now time.Time) (tenant.NotificationSettings, bool) {
	if c == nil || key == "" {
		return tenant.NotificationSettings{}, false
	}
	c.mu.Lock()
	entry, ok := c.notifPrefs[key]
	if !ok || now.Sub(entry.at) > notifPrefsTTL {
		c.mu.Unlock()
		return tenant.NotificationSettings{}, false
	}
	p := entry.prefs
	c.mu.Unlock()
	return p, true
}

func (c *stepRunCache) putNotifPrefs(orgID, key string, prefs tenant.NotificationSettings, now time.Time) {
	if c == nil || orgID == "" || key == "" {
		return
	}
	c.mu.Lock()
	if _, exists := c.notifPrefs[key]; !exists {
		if len(c.notifPrefs) >= 512 {
			c.notifPrefs = make(map[string]cachedNotifSettings, 64)
			c.notifByOrg = make(map[string][]string, 32)
		}
		c.notifByOrg[orgID] = append(c.notifByOrg[orgID], key)
	}
	c.notifPrefs[key] = cachedNotifSettings{prefs: prefs, at: now}
	c.mu.Unlock()
}

func (c *stepRunCache) getLiveSnap(key string, now time.Time) ([]LiveAgent, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	c.mu.Lock()
	entry, ok := c.liveSnaps[key]
	if !ok || now.Sub(entry.at) > liveSnapshotTTL {
		c.mu.Unlock()
		return nil, false
	}
	cp := make([]LiveAgent, len(entry.agents))
	copy(cp, entry.agents)
	c.mu.Unlock()
	return cp, true
}

func (c *stepRunCache) putLiveSnap(orgID, key string, gen uint64, agents []LiveAgent, now time.Time) {
	if c == nil || orgID == "" || key == "" {
		return
	}
	cp := make([]LiveAgent, len(agents))
	copy(cp, agents)
	c.mu.Lock()
	if c.liveGen[orgID] != gen {
		c.mu.Unlock()
		return
	}
	if _, exists := c.liveSnaps[key]; !exists {
		if len(c.liveSnaps) >= 512 {
			c.liveSnaps = make(map[string]cachedLiveSnap, 64)
			c.liveByOrg = make(map[string][]string, 32)
		}
		c.liveByOrg[orgID] = append(c.liveByOrg[orgID], key)
	}
	c.liveSnaps[key] = cachedLiveSnap{agents: cp, at: now}
	c.mu.Unlock()
}

func (c *stepRunCache) getAnnotations(runID string, now time.Time) (map[string][]byte, bool) {
	if c == nil || runID == "" {
		return nil, false
	}
	c.mu.Lock()
	entry, ok := c.annotations[runID]
	if !ok || now.Sub(entry.at) > runAnnotationsTTL {
		c.mu.Unlock()
		return nil, false
	}
	raw := entry.raw
	c.mu.Unlock()
	return raw, true
}

func (c *stepRunCache) putAnnotations(runID string, raw map[string][]byte, now time.Time) {
	if c == nil || runID == "" {
		return
	}
	c.mu.Lock()
	if _, exists := c.annotations[runID]; !exists {
		if len(c.annKeys) >= maxCachedAnnotations {
			evict := c.annKeys[0]
			c.annKeys = c.annKeys[1:]
			delete(c.annotations, evict)
		}
		c.annKeys = append(c.annKeys, runID)
	}
	c.annotations[runID] = cachedRunAnnotations{raw: raw, at: now}
	c.mu.Unlock()
}

func (c *stepRunCache) invalidateAnnotations(runID string) {
	if c == nil || runID == "" {
		return
	}
	c.mu.Lock()
	delete(c.annotations, runID)
	c.mu.Unlock()
}

func (s *Server) invalidateRunAnnotationsCache(runID string) {
	if s == nil || s.runCache == nil || runID == "" {
		return
	}
	s.runCache.invalidateAnnotations(runID)
}

func (c *stepRunCache) getRunOwner(runID string, now time.Time) (cachedRunOwner, bool) {
	if c == nil || runID == "" {
		return cachedRunOwner{}, false
	}
	c.mu.Lock()
	entry, ok := c.runOwners[runID]
	if !ok || now.Sub(entry.at) > runOwnerStateTTL {
		c.mu.Unlock()
		return cachedRunOwner{}, false
	}
	c.mu.Unlock()
	return entry, true
}

func (c *stepRunCache) putRunOwner(runID string, state cachedRunOwner) {
	if c == nil || runID == "" {
		return
	}
	c.mu.Lock()
	if _, exists := c.runOwners[runID]; !exists {
		if len(c.runOwnerKeys) >= maxCachedRunOwners {
			evict := c.runOwnerKeys[0]
			c.runOwnerKeys = c.runOwnerKeys[1:]
			delete(c.runOwners, evict)
		}
		c.runOwnerKeys = append(c.runOwnerKeys, runID)
	}
	c.runOwners[runID] = state
	c.mu.Unlock()
}

func (c *stepRunCache) getChainView(key string, now time.Time) ([]tenant.RunMeta, []runStats, bool) {
	if c == nil || key == "" {
		return nil, nil, false
	}
	c.mu.Lock()
	entry, ok := c.chainViews[key]
	if !ok || now.Sub(entry.at) > chainViewTTL {
		c.mu.Unlock()
		return nil, nil, false
	}
	vis := make([]tenant.RunMeta, len(entry.visible))
	copy(vis, entry.visible)
	st := make([]runStats, len(entry.stats))
	copy(st, entry.stats)
	c.mu.Unlock()
	return vis, st, true
}

func (c *stepRunCache) putChainView(orgID, key string, visible []tenant.RunMeta, stats []runStats, now time.Time) {
	if c == nil || orgID == "" || key == "" {
		return
	}
	vis := make([]tenant.RunMeta, len(visible))
	copy(vis, visible)
	st := make([]runStats, len(stats))
	copy(st, stats)
	c.mu.Lock()
	if _, exists := c.chainViews[key]; !exists {
		if len(c.chainViews) >= maxCachedChainViews {
			c.chainViews = make(map[string]cachedSessionChain, 64)
			c.chainByOrg = make(map[string][]string, 32)
		}
		c.chainByOrg[orgID] = append(c.chainByOrg[orgID], key)
	}
	c.chainViews[key] = cachedSessionChain{orgID: orgID, visible: vis, stats: st, at: now}
	c.mu.Unlock()
}

func (c *stepRunCache) getMonthlyRuns(orgID string, now time.Time) (int, bool) {
	if c == nil || orgID == "" {
		return 0, false
	}
	c.mu.Lock()
	entry, ok := c.monthlyRuns[orgID]
	if !ok || now.Sub(entry.at) > monthlyRunsTTL {
		c.mu.Unlock()
		return 0, false
	}
	c.mu.Unlock()
	return entry.count, true
}

func (c *stepRunCache) putMonthlyRuns(orgID string, count int, now time.Time) {
	if c == nil || orgID == "" {
		return
	}
	c.mu.Lock()
	c.monthlyRuns[orgID] = cachedMonthlyCount{count: count, at: now}
	c.mu.Unlock()
}

func (s *Server) invalidateRunCache(runID string) {
	if s == nil || s.runCache == nil {
		return
	}
	s.runCache.invalidateRun(runID)
}

func (s *Server) evictRunCache(runID string) {
	if s == nil || s.runCache == nil {
		return
	}
	s.runCache.evictRun(runID)
}

func (s *Server) storeFinalizedManifestCache(runID string, man contract.Manifest) {
	if s == nil || s.runCache == nil || runID == "" {
		return
	}
	frames := make([]contract.StoredFrame, len(man.Frames))
	copy(frames, man.Frames)
	s.runCache.putManifest(runID, cachedRunManifest{
		Finalized:      man.Finalized,
		FinalizedAt:    man.FinalizedAt,
		Outcome:        man.Outcome,
		OutcomeDetail:  man.OutcomeDetail,
		Killed:         man.Killed,
		Hostname:       man.Hostname,
		ScreenW:        man.ScreenW,
		ScreenH:        man.ScreenH,
		Frames:         frames,
		FrameCountHint: len(frames),
		FetchedAt:      time.Now().UTC(),
	})
}

func (s *Server) buildManifestMeta(ctx context.Context, runID, finalizedAt, outcome, outcomeDetail, hostname string, killed bool, frames []contract.StoredFrame, probePreview bool) tenant.RunManifestMeta {
	host := hostname
	var minF, maxF time.Time
	var minFTS, maxFTS string
	haveF := false
	for _, f := range frames {
		if host == "" && f.Hostname != "" {
			host = f.Hostname
		}
		if sp, ok := contract.EntrySpanFromTS(f.Ts, 0); ok && !sp.Start.IsZero() {
			if !haveF || sp.Start.Before(minF) {
				minF = sp.Start
				minFTS = sp.Start.UTC().Format(time.RFC3339Nano)
			}
			if !haveF || sp.End.After(maxF) {
				maxF = sp.End
				maxFTS = sp.End.UTC().Format(time.RFC3339Nano)
			}
			haveF = true
		}
	}
	meta := tenant.RunManifestMeta{
		FinalizedAt:   finalizedAt,
		Outcome:       outcome,
		OutcomeDetail: outcomeDetail,
		Killed:        killed,
		Hostname:      host,
		FrameCount:    len(frames),
		MinFrameTS:    minFTS,
		MaxFrameTS:    maxFTS,
	}
	if len(frames) == 0 {
		meta.PreviewReady = true
		return meta
	}
	if probePreview {
		if chosen := s.pickPreviewFrame(ctx, runID, frames); chosen != nil {
			meta.PreviewSeq = chosen.Seq
			meta.PreviewBranch = chosen.Branch
			meta.PreviewTrigger = chosen.Trigger
			meta.PreviewApp = chosen.App
			meta.PreviewWindow = chosen.WindowTitle
			meta.PreviewHasThumb = chosen.ThumbObject != ""
			meta.PreviewReady = true
		}
	}
	return meta
}

func (s *Server) syncFinalizedManifest(ctx context.Context, orgID, runID string, man contract.Manifest) {
	if s == nil || runID == "" {
		return
	}
	s.storeFinalizedManifestCache(runID, man)
	if s.accounts != nil && orgID != "" && man.Finalized {
		meta := s.buildManifestMeta(ctx, runID, man.FinalizedAt, man.Outcome, man.OutcomeDetail, man.Hostname, man.Killed, man.Frames, true)
		s.accounts.SaveRunManifestMeta(ctx, orgID, runID, meta)
	}
}

func (s *Server) saveManifestMetaFromCached(ctx context.Context, orgID, runID string, man cachedRunManifest, probePreview bool) tenant.RunManifestMeta {
	meta := s.buildManifestMeta(ctx, runID, man.FinalizedAt, man.Outcome, man.OutcomeDetail, man.Hostname, man.Killed, man.Frames, probePreview)
	if s != nil && s.accounts != nil && orgID != "" && runID != "" && man.Finalized {
		s.accounts.SaveRunManifestMeta(ctx, orgID, runID, meta)
	}
	return meta
}

func (s *Server) recordLiveFrameCache(runID string, frame contract.StoredFrame) {
	if s == nil || s.runCache == nil || runID == "" {
		return
	}
	s.runCache.appendLiveFrame(runID, frame, time.Now().UTC())
}

func (s *Server) cachedStoredRun(ctx context.Context, runID string) (contract.Run, error) {
	if s.runCache != nil {
		if r, ok := s.runCache.getStoredRun(runID); ok {
			return r, nil
		}
	}
	r, err := s.store.GetRun(ctx, runID)
	if err == nil && s.runCache != nil {
		s.runCache.putStoredRun(runID, r)
	}
	return r, err
}

func (s *Server) loadCachedManifest(ctx context.Context, runID string, finalized bool, frameCountHint int, now time.Time) (cachedRunManifest, error) {
	return s.loadCachedManifestWithOptions(ctx, runID, finalized, frameCountHint, now, false)
}

func (s *Server) loadCachedManifestWithOptions(ctx context.Context, runID string, finalized bool, frameCountHint int, now time.Time, allowZeroLive bool) (cachedRunManifest, error) {
	if !finalized && frameCountHint <= 0 && !allowZeroLive {
		return cachedRunManifest{}, nil
	}
	if s.runCache != nil {
		if hit, ok := s.runCache.getManifest(runID, finalized, frameCountHint, now); ok {
			return hit, nil
		}
	}
	if s.runCache == nil {
		return s.fetchRunManifestUncached(ctx, runID, finalized, frameCountHint)
	}

	sfKey := runID + "|" + strconv.FormatBool(finalized)
	s.runCache.mu.Lock()
	if hit, ok := s.runCache.getManifestLocked(runID, finalized, frameCountHint, now); ok {
		s.runCache.mu.Unlock()
		return hit, nil
	}
	if call, busy := s.runCache.inflight[sfKey]; busy {
		s.runCache.mu.Unlock()
		select {
		case <-call.done:
			return call.val, call.err
		case <-ctx.Done():
			return cachedRunManifest{}, ctx.Err()
		}
	}
	call := &manifestInflight{done: make(chan struct{})}
	s.runCache.inflight[sfKey] = call
	s.runCache.mu.Unlock()

	val, err := s.fetchRunManifestUncached(ctx, runID, finalized, frameCountHint)
	if err == nil {
		s.runCache.putManifest(runID, val)
	}

	s.runCache.mu.Lock()
	call.val = val
	call.err = err
	delete(s.runCache.inflight, sfKey)
	close(call.done)
	s.runCache.mu.Unlock()
	return val, err
}

// loadStepManifest loads a full contract.Manifest for stepDocument using stepRunCache
// and singleflight deduplication instead of re-listing all frame sidecars on every request.
func (s *Server) loadStepManifest(ctx context.Context, runID string, storedRun contract.Run, hasRunMeta bool, runMeta tenant.RunMeta, now time.Time) (contract.Manifest, error) {
	wantFinalized := hasRunMeta && runMeta.Finalized
	frameCountHint := -1
	if hasRunMeta {
		frameCountHint = runMeta.FrameCount
	}
	cm, err := s.loadCachedManifestWithOptions(ctx, runID, wantFinalized, frameCountHint, now, true)
	if err != nil {
		return contract.Manifest{}, err
	}
	host := storedRun.Hostname
	if host == "" {
		host = cm.Hostname
	}
	if host == "" && hasRunMeta {
		host = runMeta.Hostname
	}
	if host == "" {
		for _, f := range cm.Frames {
			if f.Hostname != "" {
				host = f.Hostname
				break
			}
		}
	}
	screenW := storedRun.ScreenW
	screenH := storedRun.ScreenH
	if screenW == 0 {
		screenW = cm.ScreenW
		screenH = cm.ScreenH
	}
	return contract.Manifest{
		RunID:         storedRun.RunID,
		RunName:       storedRun.RunName,
		Hostname:      host,
		ScreenW:       screenW,
		ScreenH:       screenH,
		Scale:         storedRun.Scale,
		CreatedAt:     storedRun.CreatedAt,
		Finalized:     cm.Finalized,
		FinalizedAt:   cm.FinalizedAt,
		Outcome:       cm.Outcome,
		OutcomeDetail: cm.OutcomeDetail,
		Killed:        cm.Killed,
		Source:        storedRun.Source,
		FrameCount:    len(cm.Frames),
		Frames:        cm.Frames,
	}, nil
}

func (c *stepRunCache) getManifestLocked(runID string, wantFinalized bool, frameCountHint int, now time.Time) (cachedRunManifest, bool) {
	entry, ok := c.manifests[runID]
	if !ok {
		return cachedRunManifest{}, false
	}
	if wantFinalized {
		if !entry.Finalized {
			return cachedRunManifest{}, false
		}
		if len(entry.Frames) == 0 && frameCountHint > 0 && entry.FrameCountHint < frameCountHint {
			return cachedRunManifest{}, false
		}
		return entry, true
	}
	if entry.Finalized {
		return entry, true
	}
	if (frameCountHint < 0 || entry.FrameCountHint == frameCountHint) && now.Sub(entry.FetchedAt) <= liveManifestTTL {
		return entry, true
	}
	return cachedRunManifest{}, false
}

func (s *Server) fetchRunManifestUncached(ctx context.Context, runID string, finalized bool, frameCountHint int) (cachedRunManifest, error) {
	now := time.Now().UTC()
	if finalized {
		var out cachedRunManifest
		have := false
		if raw, err := s.store.GetBytes(ctx, contract.ManifestKey(runID)); err == nil {
			var man contract.Manifest
			if json.Unmarshal(raw, &man) == nil {
				out = cachedRunManifest{
					Finalized:      true,
					FinalizedAt:    man.FinalizedAt,
					Outcome:        man.Outcome,
					OutcomeDetail:  man.OutcomeDetail,
					Killed:         man.Killed,
					Hostname:       man.Hostname,
					ScreenW:        man.ScreenW,
					ScreenH:        man.ScreenH,
					Frames:         man.Frames,
					FrameCountHint: maxInt(frameCountHint, len(man.Frames)),
					FetchedAt:      now,
				}
				have = true
			}
		}
		if len(out.Frames) == 0 && frameCountHint > 0 {
			if man, err := s.manifest(ctx, runID); err == nil {
				if out.FinalizedAt == "" {
					out.FinalizedAt = man.FinalizedAt
				}
				if out.Outcome == "" {
					out.Outcome = man.Outcome
					out.OutcomeDetail = man.OutcomeDetail
				}
				if man.Killed {
					out.Killed = true
				}
				if out.Hostname == "" {
					out.Hostname = man.Hostname
				}
				if out.ScreenW == 0 {
					out.ScreenW = man.ScreenW
					out.ScreenH = man.ScreenH
				}
				out.Finalized = true
				out.Frames = man.Frames
				out.FrameCountHint = maxInt(frameCountHint, len(man.Frames))
				out.FetchedAt = now
				have = true
			}
		}
		if have {
			return out, nil
		}
		return cachedRunManifest{Finalized: true, FrameCountHint: frameCountHint, FetchedAt: now}, nil
	}

	man, err := s.manifest(ctx, runID)
	if err != nil {
		return cachedRunManifest{}, err
	}
	return cachedRunManifest{
		Finalized:      man.Finalized,
		FinalizedAt:    man.FinalizedAt,
		Outcome:        man.Outcome,
		OutcomeDetail:  man.OutcomeDetail,
		Killed:         man.Killed,
		Hostname:       man.Hostname,
		ScreenW:        man.ScreenW,
		ScreenH:        man.ScreenH,
		Frames:         man.Frames,
		FrameCountHint: maxInt(frameCountHint, len(man.Frames)),
		FetchedAt:      now,
	}, nil
}

// cachedManifestForRunID loads a run's manifest using the memory cache when finalized,
// or ManifestKey before falling back to ListSidecars.
func (s *Server) cachedManifestForRunID(ctx context.Context, runID string) (cachedRunManifest, error) {
	now := time.Now().UTC()
	if s.runCache != nil {
		if hit, ok := s.runCache.getManifest(runID, false, -1, now); ok && hit.Finalized {
			return hit, nil
		}
	}
	if raw, err := s.store.GetBytes(ctx, contract.ManifestKey(runID)); err == nil {
		var man contract.Manifest
		if json.Unmarshal(raw, &man) == nil && (man.Finalized || len(man.Frames) > 0) {
			entry := cachedRunManifest{
				Finalized:      man.Finalized,
				FinalizedAt:    man.FinalizedAt,
				Outcome:        man.Outcome,
				OutcomeDetail:  man.OutcomeDetail,
				Hostname:       man.Hostname,
				ScreenW:        man.ScreenW,
				ScreenH:        man.ScreenH,
				Frames:         man.Frames,
				FrameCountHint: len(man.Frames),
				FetchedAt:      now,
			}
			if man.Finalized && s.runCache != nil {
				s.runCache.putManifest(runID, entry)
			}
			return entry, nil
		}
	}
	man, err := s.manifest(ctx, runID)
	if err != nil {
		return cachedRunManifest{}, err
	}
	entry := cachedRunManifest{
		Finalized:      man.Finalized,
		FinalizedAt:    man.FinalizedAt,
		Outcome:        man.Outcome,
		OutcomeDetail:  man.OutcomeDetail,
		Hostname:       man.Hostname,
		ScreenW:        man.ScreenW,
		ScreenH:        man.ScreenH,
		Frames:         man.Frames,
		FrameCountHint: len(man.Frames),
		FetchedAt:      now,
	}
	if s.runCache != nil {
		s.runCache.putManifest(runID, entry)
	}
	return entry, nil
}

// resolveCanonicalInFrames follows IdenticalToSeq hops in memory without reading sidecars from GCS.
func resolveCanonicalInFrames(frames []contract.StoredFrame, idx int) *contract.StoredFrame {
	if idx < 0 || idx >= len(frames) {
		return nil
	}
	cur := &frames[idx]
	normBranch := contract.NormalizeBranch(cur.Branch)
	for hops := 0; hops < 4; hops++ {
		if cur.IdenticalToSeq <= 0 || cur.IdenticalToSeq >= cur.Seq {
			break
		}
		targetSeq := cur.IdenticalToSeq
		var next *contract.StoredFrame
		for j := range frames {
			cand := &frames[j]
			if cand.Seq == targetSeq && contract.NormalizeBranch(cand.Branch) == normBranch {
				next = cand
				break
			}
		}
		if next == nil {
			break
		}
		cur = next
	}
	return cur
}

// isStoredFrameReady checks whether frames[idx] (or its canonical deduplicated target)
// has uploaded bytes in storage, using in-memory canonical resolution and positive caching.
func (s *Server) isStoredFrameReady(ctx context.Context, runID string, frames []contract.StoredFrame, idx int) bool {
	canon := resolveCanonicalInFrames(frames, idx)
	if canon == nil {
		return false
	}
	branch := contract.NormalizeBranch(canon.Branch)
	seq := canon.Seq
	if s.runCache != nil && s.runCache.isReady(runID, branch, seq) {
		return true
	}
	// Only probe .thumb.jpg first when the sidecar actually recorded a ThumbObject;
	// legacy frames never issued .thumb.jpg, so checking ImageSize directly saves a 404 RPC.
	if canon.ThumbObject != "" {
		if sz, err := s.store.ThumbSize(ctx, runID, branch, seq); err == nil && sz > 0 {
			if s.runCache != nil {
				s.runCache.markReady(runID, branch, seq)
			}
			return true
		}
	}
	if sz, err := s.store.ImageSize(ctx, runID, branch, seq); err == nil && sz > 0 {
		if s.runCache != nil {
			s.runCache.markReady(runID, branch, seq)
		}
		return true
	}
	// Fallback if IdenticalToSeq referenced a frame missing from the slice.
	orig := &frames[idx]
	if orig.IdenticalToSeq > 0 && canon.Seq == orig.Seq {
		if s.frameReadyResolved(ctx, runID, orig.Branch, orig.Seq) {
			if s.runCache != nil {
				s.runCache.markReady(runID, contract.NormalizeBranch(orig.Branch), orig.Seq)
			}
			return true
		}
	}
	return false
}

// pickPreviewFrame selects the preview card frame in O(1) storage checks:
// first main-branch click/URL frame with uploaded bytes, else first ready frame.
func (s *Server) pickPreviewFrame(ctx context.Context, runID string, storedFrames []contract.StoredFrame) *contract.StoredFrame {
	if len(storedFrames) == 0 {
		return nil
	}
	const maxUnreadyProbes = 4
	unready := 0
	for i := range storedFrames {
		f := &storedFrames[i]
		if (f.Branch == "" || f.Branch == "main") && (f.Trigger == contract.TriggerClick || strings.TrimSpace(f.URL) != "") {
			if s.isStoredFrameReady(ctx, runID, storedFrames, i) {
				return f
			}
			unready++
			if unready >= maxUnreadyProbes {
				break
			}
		}
	}
	unready = 0
	for i := range storedFrames {
		if s.isStoredFrameReady(ctx, runID, storedFrames, i) {
			return &storedFrames[i]
		}
		unready++
		if unready >= maxUnreadyProbes {
			break
		}
	}
	return nil
}

func runSummaryNeedsStatusUpgrade(run tenant.RunMeta) bool {
	if run.UsageSummaryJSON == "" || run.UsageSummaryJSON == "{}" {
		return false
	}
	var us tenant.RunUsageSummary
	if json.Unmarshal([]byte(run.UsageSummaryJSON), &us) != nil {
		return false
	}
	return us.LastNonEmpty != nil && us.LastNonEmpty.Kind == "tool_call" && us.LastNonEmpty.ToolName == ""
}

func runListSummaryFromRunMeta(run tenant.RunMeta, sample *tenant.RunPreviewSample) *tenant.RunListSummary {
	sum := &tenant.RunListSummary{
		CommandCount:         run.CommandCount,
		FailedCommandCount:   run.FailedCommandCount,
		TraceCount:           run.EventCount,
		SubstantiveTraceCnt:  run.SubstantiveEvents,
		EmptySessionHeartCnt: run.EmptyHeartbeats,
		ToolErrorCount:       run.ToolErrorCount,
		OtherTraceErrorCount: run.OtherErrorCount,
		Harness:              run.Harness,
		Model:                run.Model,
		Hostname:             run.Hostname,
	}
	if run.MinSpanUnix != 0 || run.MaxSpanUnix != 0 {
		sum.HasSpan = true
		sum.MinSpanStart = time.Unix(0, run.MinSpanUnix).UTC()
		sum.MaxSpanEnd = time.Unix(0, run.MaxSpanUnix).UTC()
	}
	if run.UsageSummaryJSON != "" && run.UsageSummaryJSON != "{}" {
		var us tenant.RunUsageSummary
		if json.Unmarshal([]byte(run.UsageSummaryJSON), &us) == nil {
			sum.ThoughtCount = us.ThoughtCount
			sum.LogicalToolCount = us.ToolCallCount
			sum.ToolCount = us.ToolCallCount * 2
			sum.StatusEvents = us.StatusEvents
			sum.CommitReady = us.CommitReady
			sum.CommitBranch = us.CommitBranch
			if us.LatestCmdNS > 0 {
				sum.LatestCmdNS = us.LatestCmdNS
				sum.HasLatestCmd = true
			}
			if us.LastNonEmpty != nil && !sum.HasLatestTrace {
				sum.LatestTraceKind = us.LastNonEmpty.Kind
				sum.LatestTraceTool = us.LastNonEmpty.ToolName
				sum.LatestTraceText = us.LastNonEmpty.Text
				sum.LatestTraceArgs = us.LastNonEmpty.Args
				sum.LatestTraceResult = us.LastNonEmpty.Result
				if t, ok := contract.ParseStepTime(us.LastNonEmpty.Ts); ok {
					sum.LatestTraceNS = t.UnixNano()
				}
				sum.HasLatestTrace = true
			}
		}
	}
	if sample != nil {
		sum.FirstCommand = sample.FirstCommand
		sum.PromptSampleRaw = sample.PromptSampleRaw
		sum.ThoughtSampleRaw = sample.ThoughtSampleRaw
		sum.ToolName = sample.ToolName
		sum.ToolResultSampleRaw = sample.ToolResultSampleRaw
		sum.ToolStatus = sample.ToolStatus
		sum.ResponseSampleRaw = sample.ResponseSampleRaw
		sum.FallbackKind = sample.FallbackKind
		sum.FallbackTextRaw = sample.FallbackTextRaw
	}
	return sum
}

// buildRunListStatsBatch computes runStats for all listed runs using pre-aggregated
// run columns, targeted preview samples, and zero-GCS manifest metadata when synced.
func (s *Server) buildRunListStatsBatch(ctx context.Context, orgID string, runs []tenant.RunMeta, now time.Time) []runStats {
	stats, _ := s.buildRunListStatsBatchMode(ctx, orgID, runs, now, true)
	return stats
}

func (s *Server) buildRunListStatsBatchMode(ctx context.Context, orgID string, runs []tenant.RunMeta, now time.Time, includePreview bool) ([]runStats, map[string]*tenant.RunListSummary) {
	out := make([]runStats, len(runs))
	if len(runs) == 0 {
		return out, nil
	}
	summaries := make(map[string]*tenant.RunListSummary, len(runs))
	var unsyncedIDs []string
	var sampleIDs []string
	for i := range runs {
		r := runs[i]
		if !r.SummarySynced || runSummaryNeedsStatusUpgrade(r) {
			unsyncedIDs = append(unsyncedIDs, r.ID)
			continue
		}
		if includePreview && (r.CommandCount > 0 || r.EventCount > 0) {
			sampleIDs = append(sampleIDs, r.ID)
		}
	}
	if s.accounts != nil && len(unsyncedIDs) > 0 {
		if legacy, err := s.accounts.BatchRunSummaries(ctx, orgID, unsyncedIDs); err == nil {
			for id, sum := range legacy {
				summaries[id] = sum
			}
		}
	}
	var samples map[string]*tenant.RunPreviewSample
	if includePreview && s.accounts != nil && len(sampleIDs) > 0 {
		samples, _ = s.accounts.BatchRunPreviewSamples(ctx, orgID, sampleIDs)
	}
	for i := range runs {
		r := runs[i]
		if r.SummarySynced && summaries[r.ID] == nil {
			var samp *tenant.RunPreviewSample
			if samples != nil {
				samp = samples[r.ID]
			}
			summaries[r.ID] = runListSummaryFromRunMeta(r, samp)
		}
	}

	sem := make(chan struct{}, manifestFetchPar)
	var wg sync.WaitGroup
	for i := range runs {
		i := i
		run := runs[i]
		if run.OrgID == "" {
			run.OrgID = orgID
		}
		sum := summaries[run.ID]
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = s.computeRunStatsCore(ctx, run, sum, now, includePreview)
		}()
	}
	wg.Wait()
	return out, summaries
}

func (s *Server) hydratePagePreviewCards(ctx context.Context, orgID string, runs []tenant.RunMeta, stats []runStats, summaries map[string]*tenant.RunListSummary, now time.Time) {
	if len(runs) == 0 {
		return
	}
	var sampleIDs []string
	for i := range runs {
		r := runs[i]
		if r.SummarySynced && (r.CommandCount > 0 || r.EventCount > 0) {
			sampleIDs = append(sampleIDs, r.ID)
		}
	}
	var samples map[string]*tenant.RunPreviewSample
	if s.accounts != nil && len(sampleIDs) > 0 {
		samples, _ = s.accounts.BatchRunPreviewSamples(ctx, orgID, sampleIDs)
	}

	sem := make(chan struct{}, manifestFetchPar)
	var wg sync.WaitGroup
	for i := range runs {
		i := i
		run := runs[i]
		if run.OrgID == "" {
			run.OrgID = orgID
		}
		var sum *tenant.RunListSummary
		if summaries != nil && summaries[run.ID] != nil && (!run.SummarySynced || runSummaryNeedsStatusUpgrade(run)) {
			sum = summaries[run.ID]
		} else if run.SummarySynced {
			var samp *tenant.RunPreviewSample
			if samples != nil {
				samp = samples[run.ID]
			}
			sum = runListSummaryFromRunMeta(run, samp)
		} else if summaries != nil {
			sum = summaries[run.ID]
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if run.Finalized && run.ManifestSynced && (run.PreviewReady || run.FrameCount == 0 || run.ShareID == "") {
				stats[i].Preview = s.buildStepPreviewCardSynced(run, sum)
				return
			}
			man, err := s.loadCachedManifest(ctx, run.ID, run.Finalized, run.FrameCount, now)
			if err == nil && run.Finalized {
				s.saveManifestMetaFromCached(ctx, run.OrgID, run.ID, man, true)
			}
			stats[i].Preview = s.buildStepPreviewCardFast(ctx, run, man.Frames, sum)
		}()
	}
	wg.Wait()
}

func computeStepActivityTimes(run tenant.RunMeta, finalizedAt string, spans []contract.EntrySpan) (updatedAt string, updatedNano int64, completedNano int64) {
	var maxT time.Time
	if ct, ok := contract.ParseStepTime(run.CreatedAt); ok {
		maxT = ct.UTC()
	} else if run.CreatedUnix > 0 {
		maxT = time.Unix(0, run.CreatedUnix).UTC()
	}
	for _, sp := range spans {
		if !sp.End.IsZero() && (maxT.IsZero() || sp.End.After(maxT)) {
			maxT = sp.End.UTC()
		}
		if !sp.Start.IsZero() && (maxT.IsZero() || sp.Start.After(maxT)) {
			maxT = sp.Start.UTC()
		}
	}
	finT, hasFin := contract.ParseStepTime(finalizedAt)
	if hasFin && (maxT.IsZero() || finT.After(maxT)) {
		maxT = finT.UTC()
	}
	if !maxT.IsZero() {
		updatedNano = maxT.UnixNano()
		updatedAt = maxT.Format(time.RFC3339Nano)
	}
	if run.Finalized {
		if hasFin {
			completedNano = finT.UTC().UnixNano()
		} else {
			completedNano = updatedNano
		}
	}
	return updatedAt, updatedNano, completedNano
}

func (s *Server) computeRunStatsFromSummary(ctx context.Context, run tenant.RunMeta, sum *tenant.RunListSummary, now time.Time) runStats {
	return s.computeRunStatsCore(ctx, run, sum, now, true)
}

func (s *Server) computeRunStatsCore(ctx context.Context, run tenant.RunMeta, sum *tenant.RunListSummary, now time.Time, includePreview bool) runStats {
	var finalizedAt, outcome, outcomeDetail, manHost string
	var manKilled bool
	var storedFrames []contract.StoredFrame
	useSyncedPreview := false

	canSkipManifestFetch := run.Finalized && run.ManifestSynced && (!includePreview || run.PreviewReady || run.FrameCount == 0 || run.ShareID == "")
	if canSkipManifestFetch {
		finalizedAt = run.FinalizedAt
		outcome = run.Outcome
		outcomeDetail = run.OutcomeDetail
		manKilled = run.Killed
		manHost = run.Hostname
		useSyncedPreview = true
	} else {
		man, err := s.loadCachedManifest(ctx, run.ID, run.Finalized, run.FrameCount, now)
		finalizedAt = man.FinalizedAt
		outcome = man.Outcome
		outcomeDetail = man.OutcomeDetail
		manKilled = man.Killed
		manHost = man.Hostname
		storedFrames = man.Frames
		if err == nil && run.Finalized && (!run.ManifestSynced || (includePreview && !run.PreviewReady && len(man.Frames) > 0)) {
			s.saveManifestMetaFromCached(ctx, run.OrgID, run.ID, man, includePreview || len(man.Frames) == 0)
		}
	}

	var maxFrameNS, maxCmdNS int64
	var spans []contract.EntrySpan
	if canSkipManifestFetch {
		if minT, okMin := contract.ParseStepTime(run.MinFrameTS); okMin {
			maxT := minT
			if t2, okMax := contract.ParseStepTime(run.MaxFrameTS); okMax && t2.After(maxT) {
				maxT = t2
			}
			maxFrameNS = maxT.UnixNano()
			spans = append(spans, contract.EntrySpan{Start: minT, End: maxT})
		}
	} else if len(storedFrames) > 0 {
		var minF, maxF time.Time
		haveF := false
		for _, f := range storedFrames {
			if sp, ok := contract.EntrySpanFromTS(f.Ts, 0); ok && !sp.Start.IsZero() {
				if !haveF || sp.Start.Before(minF) {
					minF = sp.Start
				}
				if !haveF || sp.End.After(maxF) {
					maxF = sp.End
				}
				haveF = true
			}
		}
		if haveF {
			maxFrameNS = maxF.UnixNano()
			spans = append(spans, contract.EntrySpan{Start: minF, End: maxF})
		}
	}
	var statusEvents []contract.TraceEvent
	if sum != nil {
		statusEvents = sum.StatusEvents
		maxCmdNS = sum.LatestCmdNS
		if sum.HasSpan {
			spans = append(spans, contract.EntrySpan{Start: sum.MinSpanStart, End: sum.MaxSpanEnd})
		}
	}
	stepStatus, stepStatusLabel, stepStatusDetail := resolveRunStatusAt(run.Finalized, run.Killed || manKilled, outcome, outcomeDetail, statusEvents, maxFrameNS, maxCmdNS)

	durationMS, liveStartMS := contract.ComputeStepTiming(run.CreatedAt, run.Finalized, finalizedAt, spans, now)
	updatedAt, updatedNano, completedNano := computeStepActivityTimes(run, finalizedAt, spans)
	var card stepPreviewCard
	if includePreview {
		if useSyncedPreview {
			card = s.buildStepPreviewCardSynced(run, sum)
		} else {
			card = s.buildStepPreviewCardFast(ctx, run, storedFrames, sum)
		}
	}

	frameCount := run.FrameCount
	if len(storedFrames) > frameCount {
		frameCount = len(storedFrames)
	}
	host := run.Hostname
	if host == "" {
		host = manHost
	}
	cmdCount := 0
	failedCmds := 0
	toolErrs := 0
	otherTraceErrs := 0
	subTraces := 0
	emptyHeartbeats := 0
	var harness, model string
	if sum != nil {
		cmdCount = sum.CommandCount
		failedCmds = sum.FailedCommandCount
		toolErrs = sum.ToolErrorCount
		otherTraceErrs = sum.OtherTraceErrorCount
		subTraces = sum.SubstantiveTraceCnt
		emptyHeartbeats = sum.EmptySessionHeartCnt
		harness = sum.Harness
		model = sum.Model
		if host == "" {
			host = sum.Hostname
		}
	}
	if host == "" {
		for _, f := range storedFrames {
			if f.Hostname != "" {
				host = f.Hostname
				break
			}
		}
	}
	entryCount := 0
	if subTotal := frameCount + cmdCount + subTraces; subTotal > 0 {
		entryCount = subTotal
	} else if emptyHeartbeats > 0 {
		entryCount = 1
	}
	errorCount, _, _, _ := contract.ResolveStepErrorCounts(toolErrs, failedCmds, otherTraceErrs, stepStatus)

	return runStats{
		EntryCount:        entryCount,
		ErrorCount:        errorCount,
		ErrorSummary:      contract.FormatErrorCount(errorCount),
		ErrorDetail:       contract.FormatErrorBreakdown(toolErrs, failedCmds, otherTraceErrs, stepStatus),
		Preview:           card,
		DurationMS:        durationMS,
		LiveStartMS:       liveStartMS,
		FinalizedAt:       finalizedAt,
		UpdatedAt:         updatedAt,
		UpdatedUnixNano:   updatedNano,
		CompletedUnixNano: completedNano,
		StepStatus:        stepStatus,
		StepStatusLabel:   stepStatusLabel,
		StepStatusDetail:  stepStatusDetail,
		Harness:           harness,
		Model:             model,
		Hostname:          host,
	}
}

func populatePreviewScreenshotCard(card *stepPreviewCard, shareID string, seq int, branch, trigger, app, windowTitle string, isArtifact bool) {
	if shareID == "" || seq <= 0 {
		return
	}
	card.HasScreenshot = true
	card.ScreenshotSeq = seq
	if isArtifact || trigger == contract.TriggerArtifact || (contract.NormalizeBranch(branch) == "main" && seq > contract.ArtifactSeqBase && app == "Artifact") {
		card.ScreenshotBadge = "ARTIFACT #" + strconv.Itoa(seq)
	} else {
		card.ScreenshotBadge = "SCREENSHOT #" + strconv.Itoa(seq)
	}
	var metaBits []string
	if trigger != "" {
		metaBits = append(metaBits, trigger)
	}
	if strings.TrimSpace(app) != "" {
		metaBits = append(metaBits, strings.TrimSpace(app))
	}
	if strings.TrimSpace(windowTitle) != "" {
		metaBits = append(metaBits, strings.TrimSpace(windowTitle))
	}
	card.ScreenshotMeta = strings.Join(metaBits, " · ")
	thumbURL := "/s/" + shareID + "/thumb/" + strconv.Itoa(seq)
	fullURL := "/s/" + shareID + "/frames/" + strconv.Itoa(seq)
	if b := contract.NormalizeBranch(branch); b != "" && b != "main" {
		q := "?branch=" + url.QueryEscape(b)
		thumbURL += q
		fullURL += q
	}
	card.ScreenshotURL = thumbURL
	card.ScreenshotFullURL = fullURL
}

func finishStepPreviewCardText(card *stepPreviewCard, run tenant.RunMeta, sum *tenant.RunListSummary) {
	promptRaw := strings.TrimSpace(run.Prompt)
	if promptRaw == "" && sum != nil {
		promptRaw = sum.PromptSampleRaw
	}
	card.PromptSample = previewSample(promptRaw, 3, 220)

	if sum != nil && sum.ThoughtSampleRaw != "" {
		card.ThoughtSample = previewSample(sum.ThoughtSampleRaw, 3, 220)
	}
	if sum != nil && (sum.ToolName != "" || sum.ToolResultSampleRaw != "") {
		card.ToolName = sum.ToolName
		card.ToolResultSample = previewSample(sum.ToolResultSampleRaw, 3, 220)
		card.ToolIsError = contract.IsTraceErrorStatus(sum.ToolStatus)
	}
	if card.ToolName == "" && card.ToolResultSample == "" && sum != nil && strings.TrimSpace(sum.ResponseSampleRaw) != "" {
		card.FallbackBadge = "RESPONSE"
		card.FallbackSample = previewSample(sum.ResponseSampleRaw, 3, 220)
	}
	if card.PromptSample == "" && card.ThoughtSample == "" && !card.HasScreenshot && card.ToolName == "" && card.ToolResultSample == "" && card.FallbackSample == "" && sum != nil {
		if sum.CommandCount > 0 && strings.TrimSpace(sum.FirstCommand) != "" {
			card.FallbackBadge = "SHELL COMMAND"
			card.FallbackSample = "$ " + previewSample(sum.FirstCommand, 2, 180)
		} else if tx := previewSample(sum.FallbackTextRaw, 2, 180); tx != "" {
			card.FallbackBadge = strings.ToUpper(strings.ReplaceAll(sum.FallbackKind, "_", " "))
			card.FallbackSample = tx
		}
	}
	card.HasAny = card.PromptSample != "" || card.ThoughtSample != "" || card.HasScreenshot || card.ToolName != "" || card.ToolResultSample != "" || card.FallbackSample != ""
}

func (s *Server) buildStepPreviewCardSynced(run tenant.RunMeta, sum *tenant.RunListSummary) stepPreviewCard {
	var card stepPreviewCard
	if run.ShareID != "" && run.PreviewSeq > 0 && run.PreviewReady {
		populatePreviewScreenshotCard(&card, run.ShareID, run.PreviewSeq, run.PreviewBranch, run.PreviewTrigger, run.PreviewApp, run.PreviewWindow, false)
	}
	finishStepPreviewCardText(&card, run, sum)
	return card
}

func (s *Server) buildStepPreviewCardFast(ctx context.Context, run tenant.RunMeta, storedFrames []contract.StoredFrame, sum *tenant.RunListSummary) stepPreviewCard {
	var card stepPreviewCard
	if run.ShareID != "" && len(storedFrames) > 0 {
		if chosen := s.pickPreviewFrame(ctx, run.ID, storedFrames); chosen != nil {
			populatePreviewScreenshotCard(&card, run.ShareID, chosen.Seq, chosen.Branch, chosen.Trigger, chosen.App, chosen.WindowTitle, chosen.Artifact != nil)
		}
	}
	finishStepPreviewCardText(&card, run, sum)
	return card
}

// collectLiveAgentsCoalesced coalesces concurrent live-agent queries across open
// SSE tabs and snapshots for the same principal, using BatchRunSummaries + cached manifests.
func (s *Server) collectLiveAgentsCoalesced(ctx context.Context, r *http.Request, p tenant.Principal, useAccurateProgress bool) ([]LiveAgent, error) {
	now := time.Now().UTC()
	if !p.Session && p.Email == "" && p.OrgID != "" {
		if org, err := s.cachedOrg(ctx, p.OrgID, now); err == nil {
			p.Email = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
		}
	}
	appBase := strings.TrimRight(s.appURL, "/")
	if appBase == "" && r != nil {
		appBase = s.base(r)
	}
	if s.runCache == nil || p.OrgID == "" {
		return s.collectLiveAgentsUncached(ctx, p, appBase, useAccurateProgress)
	}

	useShare := p.Session
	cacheKey := p.OrgID + "\x00" + strings.ToLower(strings.TrimSpace(p.Email)) + "\x00" + strconv.FormatBool(useShare) + "\x00" + strconv.FormatBool(useAccurateProgress) + "\x00" + appBase
	if cached, ok := s.runCache.getLiveSnap(cacheKey, now); ok {
		return cached, nil
	}

	s.runCache.mu.Lock()
	gen := s.runCache.liveGen[p.OrgID]
	if call, busy := s.runCache.liveInflight[cacheKey]; busy && call.gen == gen {
		s.runCache.mu.Unlock()
		select {
		case <-call.done:
			if call.err != nil {
				return nil, call.err
			}
			cp := make([]LiveAgent, len(call.agents))
			copy(cp, call.agents)
			return cp, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &liveSnapInflight{done: make(chan struct{}), gen: gen}
	s.runCache.liveInflight[cacheKey] = call
	s.runCache.mu.Unlock()

	agents, err := s.collectLiveAgentsUncached(ctx, p, appBase, useAccurateProgress)
	if err == nil {
		s.runCache.putLiveSnap(p.OrgID, cacheKey, gen, agents, time.Now().UTC())
	}

	s.runCache.mu.Lock()
	call.agents = agents
	call.err = err
	if s.runCache.liveInflight[cacheKey] == call {
		delete(s.runCache.liveInflight, cacheKey)
	}
	close(call.done)
	s.runCache.mu.Unlock()
	return agents, err
}

func resolveLiveRunSessionKey(r tenant.RunMeta, byID map[string]tenant.RunMeta) string {
	if s := strings.TrimSpace(r.SessionID); s != "" && !r.IsBackground {
		return s
	}
	if r.PreviousRunID != "" && len(byID) > 0 {
		cur := r
		seen := map[string]bool{cur.ID: true}
		for depth := 0; depth < 16 && cur.PreviousRunID != ""; depth++ {
			if seen[cur.PreviousRunID] {
				break
			}
			seen[cur.PreviousRunID] = true
			par, ok := byID[cur.PreviousRunID]
			if !ok {
				break
			}
			cur = par
			if !cur.IsBackground && strings.TrimSpace(cur.SessionID) != "" {
				return strings.TrimSpace(cur.SessionID)
			}
		}
		if strings.TrimSpace(cur.SessionID) != "" {
			return strings.TrimSpace(cur.SessionID)
		}
		return tenant.EffectiveSessionID(cur)
	}
	return tenant.EffectiveSessionID(r)
}

func (s *Server) collectLiveAgentsUncached(ctx context.Context, p tenant.Principal, appBase string, useAccurateProgress bool) ([]LiveAgent, error) {
	now := time.Now().UTC()
	s.scheduleStaleOrgReap(p.OrgID, now)
	runs, err := s.accounts.ListLiveRuns(ctx, p, 64)
	if err != nil {
		return nil, err
	}

	byID := make(map[string]tenant.RunMeta, len(runs))
	for _, r := range runs {
		byID[r.ID] = r
	}
	var activeSessionIDs []string
	seenActiveSess := make(map[string]bool)
	for _, r := range runs {
		if r.Finalized {
			continue
		}
		sk := resolveLiveRunSessionKey(r, byID)
		if sk != "" && !strings.HasPrefix(sk, "run:") && !seenActiveSess[sk] {
			seenActiveSess[sk] = true
			activeSessionIDs = append(activeSessionIDs, sk)
		}
	}
	if len(activeSessionIDs) > 0 {
		if extra, serr := s.accounts.ListLiveSessionRuns(ctx, p, activeSessionIDs, 48); serr == nil && len(extra) > 0 {
			added := false
			for _, er := range extra {
				if _, exists := byID[er.ID]; !exists {
					byID[er.ID] = er
					runs = append(runs, er)
					added = true
				}
			}
			if added {
				sort.SliceStable(runs, func(i, j int) bool {
					if runs[i].CreatedUnix != runs[j].CreatedUnix {
						return runs[i].CreatedUnix > runs[j].CreatedUnix
					}
					return runs[i].ID > runs[j].ID
				})
			}
		}
	}

	s.backfillShares(ctx, p, runs)
	for _, r := range runs {
		byID[r.ID] = r
	}

	activeSessKeys := make(map[string]bool)
	fgRunCheck := 0
	bgRunCheck := 0
	for _, run := range runs {
		if run.Finalized {
			continue
		}
		if run.IsBackground {
			if createdAt, ok := parseRunTime(run.CreatedAt); ok && now.Sub(createdAt) > 12*time.Hour && bgRunCheck >= 4 {
				continue
			}
			if bgRunCheck >= 12 {
				continue
			}
			bgRunCheck++
		} else {
			if createdAt, ok := parseRunTime(run.CreatedAt); ok && now.Sub(createdAt) > 12*time.Hour && fgRunCheck >= 4 {
				continue
			}
			if fgRunCheck >= 12 {
				continue
			}
			fgRunCheck++
		}
		activeSessKeys[resolveLiveRunSessionKey(run, byID)] = true
	}

	selected := make([]tenant.RunMeta, 0, len(runs))
	runningCount := 0
	doneCount := 0
	bgRunningCount := 0
	bgDoneCount := 0
	activeFgDonePerSess := make(map[string]int)
	activeBgDonePerSess := make(map[string]int)
	doneFgSessCount := make(map[string]int)
	extraDoneFgTotal := 0

	for _, run := range runs {
		sessKey := resolveLiveRunSessionKey(run, byID)
		hasExplicitSess := sessKey != "" && !strings.HasPrefix(sessKey, "run:")
		if run.IsBackground {
			if !run.Finalized {
				if createdAt, ok := parseRunTime(run.CreatedAt); ok && now.Sub(createdAt) > 12*time.Hour && bgRunningCount >= 4 {
					continue
				}
				if bgRunningCount >= 12 {
					continue
				}
				bgRunningCount++
			} else if activeSessKeys[sessKey] {
				if activeBgDonePerSess[sessKey] >= 8 {
					continue
				}
				activeBgDonePerSess[sessKey]++
			} else {
				if bgDoneCount >= 8 {
					continue
				}
				bgDoneCount++
			}
		} else {
			if !run.Finalized {
				if createdAt, ok := parseRunTime(run.CreatedAt); ok && now.Sub(createdAt) > 12*time.Hour && runningCount >= 4 {
					continue
				}
				if runningCount >= 12 {
					continue
				}
				runningCount++
			} else if activeSessKeys[sessKey] {
				if activeFgDonePerSess[sessKey] >= 10 {
					continue
				}
				activeFgDonePerSess[sessKey]++
			} else if hasExplicitSess && doneFgSessCount[sessKey] > 0 {
				if doneFgSessCount[sessKey] >= 6 || extraDoneFgTotal >= 16 {
					continue
				}
				doneFgSessCount[sessKey]++
				extraDoneFgTotal++
			} else {
				if doneCount >= 8 {
					continue
				}
				doneCount++
				if hasExplicitSess {
					doneFgSessCount[sessKey] = 1
				}
			}
		}
		selected = append(selected, run)
	}
	if len(selected) == 0 {
		return []LiveAgent{}, nil
	}

	sessTitleByKey := make(map[string]string)
	for _, r := range runs {
		if strings.TrimSpace(r.SessionTitle) == "" {
			continue
		}
		sk := resolveLiveRunSessionKey(r, byID)
		if !r.IsBackground && sessTitleByKey[sk] == "" {
			sessTitleByKey[sk] = strings.TrimSpace(r.SessionTitle)
		}
	}
	for _, r := range runs {
		if strings.TrimSpace(r.SessionTitle) == "" {
			continue
		}
		sk := resolveLiveRunSessionKey(r, byID)
		if sessTitleByKey[sk] == "" {
			sessTitleByKey[sk] = strings.TrimSpace(r.SessionTitle)
		}
	}

	summaries := make(map[string]*tenant.RunListSummary, len(selected))
	var needFullSummaryIDs []string
	var needPromptSampleIDs []string
	for i := range selected {
		r := selected[i]
		if !r.Finalized || !r.SummarySynced {
			needFullSummaryIDs = append(needFullSummaryIDs, r.ID)
			continue
		}
		if strings.TrimSpace(r.Prompt) == "" && strings.TrimSpace(r.Name) == "" && r.EventCount > 0 {
			needPromptSampleIDs = append(needPromptSampleIDs, r.ID)
		}
	}
	if len(needFullSummaryIDs) > 0 {
		if full, _ := s.accounts.BatchRunSummaries(ctx, p.OrgID, needFullSummaryIDs); full != nil {
			for id, sum := range full {
				summaries[id] = sum
			}
		}
	}
	var samples map[string]*tenant.RunPreviewSample
	if len(needPromptSampleIDs) > 0 {
		samples, _ = s.accounts.BatchRunPreviewSamples(ctx, p.OrgID, needPromptSampleIDs)
	}
	for i := range selected {
		r := selected[i]
		if r.Finalized && r.SummarySynced {
			var samp *tenant.RunPreviewSample
			if samples != nil {
				samp = samples[r.ID]
			}
			summaries[r.ID] = runListSummaryFromRunMeta(r, samp)
		}
	}

	if runningCount+bgRunningCount > 0 {
		_ = s.loadProgressCalibration(ctx, p.OrgID, now)
	}

	out := make([]LiveAgent, len(selected))
	sem := make(chan struct{}, manifestFetchPar)
	var wg sync.WaitGroup
	for i := range selected {
		i := i
		run := selected[i]
		sessKey := resolveLiveRunSessionKey(run, byID)
		if run.SessionTitle == "" && sessTitleByKey[sessKey] != "" {
			run.SessionTitle = sessTitleByKey[sessKey]
		}
		var sum *tenant.RunListSummary
		if summaries != nil {
			sum = summaries[run.ID]
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ag := s.buildLiveAgentFromSummary(ctx, p, appBase, run, sum, now, useAccurateProgress)
			if sessKey != "" {
				ag.SessionURL = "/app/sessions/" + url.PathEscape(sessKey)
				if appBase != "" {
					ag.SessionWebURL = appBase + ag.SessionURL
				}
			}
			out[i] = ag
		}()
	}
	wg.Wait()
	if s.accounts != nil && len(out) > 0 && !s.accounts.OrgLaunchesDisabled(ctx, p.OrgID) {
		sids := make([]string, 0, len(out))
		for _, ag := range out {
			if ag.SessionID != "" {
				sids = append(sids, ag.SessionID)
			}
		}
		latestFgBySess := s.accounts.LatestForegroundRunIDs(ctx, p.OrgID, sids)
		var (
			workersChecked  bool
			sidecarOnline   map[string]bool
			anyDaemonOnline bool
			setupCmd        = cloudSidecarSetupCmd(appBase)
		)
		for i := range out {
			ag := &out[i]
			if !ag.Running && !ag.IsBackground {
				var fu contract.FollowUpAction
				if ag.IsMine && contract.CanonicalLaunchHarness(ag.Harness).ID == "antigravity-app" {
					if !workersChecked {
						workersChecked = true
						var daemonOnline map[string]bool
						sidecarOnline, daemonOnline = s.accounts.OnlineUserHostWorkers(ctx, p, p.Email)
						anyDaemonOnline = len(daemonOnline) > 0
					}
					hk := tenant.NormalizeLaunchHostname(ag.Hostname)
					cliAvail := anyDaemonOnline
					fu = contract.BuildFollowUpActionWithOptions(
						ag.SessionID, ag.ConversationID, ag.RunID, ag.Harness, ag.Hostname, ag.Workspace, ag.IsMine,
						contract.FollowUpOptions{
							SidecarStatusKnown:   true,
							SidecarOnline:        hk != "" && sidecarOnline[hk],
							SidecarSetupCmd:      setupCmd,
							CLIFallbackAvailable: &cliAvail,
						},
					)
				} else {
					fu = contract.BuildFollowUpAction(ag.SessionID, ag.ConversationID, ag.RunID, ag.Harness, ag.Hostname, ag.Workspace, ag.IsMine)
				}
				if fu.Available {
					ag.FollowUp = &fu
				}
			}
			if !ag.CommitReady {
				continue
			}
			sid := strings.TrimSpace(ag.SessionID)
			if sid != "" && latestFgBySess[sid] != ag.RunID {
				ag.CommitReady = false
				ag.CommitBranch = ""
				ag.CommitActions = nil
				continue
			}
			links := contract.BuildCommitActionLinks(true, ag.SessionID, ag.RunID, ag.Harness, ag.Hostname, ag.Workspace, ag.CommitBranch, ag.IsMine)
			if links.Ready {
				ag.CommitActions = &links
			} else {
				ag.CommitReady = false
				ag.CommitBranch = ""
				ag.CommitActions = nil
			}
		}
	} else {
		for i := range out {
			out[i].CommitReady = false
			out[i].CommitBranch = ""
			out[i].CommitActions = nil
			out[i].FollowUp = nil
		}
	}
	return out, nil
}

func (s *Server) buildLiveAgentFromSummary(ctx context.Context, p tenant.Principal, appBase string, run tenant.RunMeta, sum *tenant.RunListSummary, now time.Time, useAccurateProgress bool) LiveAgent {
	prompt := strings.TrimSpace(run.Prompt)
	if prompt == "" && sum != nil {
		prompt = strings.TrimSpace(sum.PromptSampleRaw)
	}
	label := strings.TrimSpace(run.Name)
	if label == "" {
		label = contract.PromptTitle(prompt)
	}
	if label == "" {
		label = "Agent run"
	}

	stepURL := "/app/runs/" + run.ID
	webURL := ""
	if contract.ValidShareID(run.ShareID) {
		stepURL = "/s/" + run.ShareID
		if appBase != "" {
			webURL = appBase + "/s/" + run.ShareID
		}
	} else if appBase != "" {
		webURL = appBase + "/app/runs/" + run.ID
	}

	var man cachedRunManifest
	if run.Finalized && run.ManifestSynced && run.FrameCount == 0 {
		man = cachedRunManifest{
			Finalized:     true,
			FinalizedAt:   run.FinalizedAt,
			Outcome:       run.Outcome,
			OutcomeDetail: run.OutcomeDetail,
			Killed:        run.Killed,
			Hostname:      run.Hostname,
			ScreenW:       run.ScreenW,
			ScreenH:       run.ScreenH,
		}
	} else {
		man, _ = s.loadCachedManifest(ctx, run.ID, run.Finalized, run.FrameCount, now)
	}
	storedFrames := man.Frames

	var maxFrameNS, maxCmdNS int64
	var spans []contract.EntrySpan
	if len(storedFrames) > 0 {
		var minF, maxF time.Time
		haveF := false
		for _, f := range storedFrames {
			if sp, ok := contract.EntrySpanFromTS(f.Ts, 0); ok && !sp.Start.IsZero() {
				if !haveF || sp.Start.Before(minF) {
					minF = sp.Start
				}
				if !haveF || sp.End.After(maxF) {
					maxF = sp.End
				}
				haveF = true
			}
		}
		if haveF {
			maxFrameNS = maxF.UnixNano()
			spans = append(spans, contract.EntrySpan{Start: minF, End: maxF})
		}
	} else if t2, okMax := contract.ParseStepTime(run.MaxFrameTS); okMax {
		maxFrameNS = t2.UnixNano()
	}
	var statusEvents []contract.TraceEvent
	if sum != nil {
		statusEvents = sum.StatusEvents
		maxCmdNS = sum.LatestCmdNS
		if sum.HasSpan {
			spans = append(spans, contract.EntrySpan{Start: sum.MinSpanStart, End: sum.MaxSpanEnd})
		}
	}
	stepStatus, stepStatusLabel, stepStatusDetail := resolveRunStatusAt(run.Finalized, run.Killed || man.Killed, man.Outcome, man.OutcomeDetail, statusEvents, maxFrameNS, maxCmdNS)
	durationMS, liveStartMS := contract.ComputeStepTiming(run.CreatedAt, run.Finalized, man.FinalizedAt, spans, now)
	durLabel := contract.FormatStepDuration(durationMS, !run.Finalized)

	createdUnixMS := run.CreatedUnix * 1000
	if createdAt, ok := parseRunTime(run.CreatedAt); ok {
		createdUnixMS = createdAt.UnixMilli()
	}
	totalTokens := contract.ResolveTotalTokens(run.InputTokens, run.CacheReadTokens, run.OutputTokens, run.TotalTokens)
	tokenSummary := contract.FormatTokenSummary(totalTokens)
	if tokenSummary == "" {
		tokenSummary = "0 tokens"
	}
	tokenDetail := contract.FormatTokenBreakdown(run.InputTokens, run.CacheReadTokens, run.OutputTokens, totalTokens)
	if tokenDetail == "" {
		tokenDetail = "0 tokens recorded so far"
	}

	host := run.Hostname
	if host == "" {
		host = man.Hostname
	}
	model := run.Model
	harness := run.Harness
	thoughtCount := 0
	thoughtRunes := 0
	toolCount := 0
	logicalToolCount := 0
	editCount := 0
	verifyCount := 0
	lastVerifyPassed := false
	lastActionFailed := false
	planTotal := 0
	planDone := 0
	planActive := 0
	planStepTitle := ""
	actionsSincePlan := 0
	hasAIEst := false
	aiEstPct := 0
	aiEstSteps := 0
	aiEstSecs := 0
	actionsSinceEst := 0
	hasResponse := false
	cmdCount := run.CommandCount
	traceCount := run.EventCount
	failedCmds := run.FailedCommandCount
	toolErrs := run.ToolErrorCount
	otherTraceErrs := 0
	if sum != nil {
		if sum.Model != "" {
			model = sum.Model
		}
		if sum.Harness != "" {
			harness = sum.Harness
		}
		if host == "" {
			host = sum.Hostname
		}
		thoughtCount = sum.ThoughtCount
		thoughtRunes = sum.ThoughtRunes
		toolCount = sum.ToolCount
		logicalToolCount = sum.LogicalToolCount
		if logicalToolCount == 0 && toolCount > 0 {
			logicalToolCount = (toolCount + 1) / 2
		}
		editCount = sum.EditCount
		verifyCount = sum.VerifyCount
		lastVerifyPassed = sum.LastVerifyPassed
		lastActionFailed = sum.LastActionFailed
		planTotal = sum.PlanTotal
		planDone = sum.PlanDone
		planActive = sum.PlanActive
		planStepTitle = sum.PlanStepTitle
		actionsSincePlan = sum.ActionsSincePlan
		hasAIEst = sum.HasAIEstimate
		aiEstPct = sum.AIEstimatePct
		aiEstSteps = sum.AIEstimatedSteps
		aiEstSecs = sum.AIEstimatedSecs
		actionsSinceEst = sum.ActionsSinceAIEst
		hasResponse = sum.HasResponse
		cmdCount = sum.CommandCount
		traceCount = sum.TraceCount
		failedCmds = sum.FailedCommandCount
		toolErrs = sum.ToolErrorCount
		otherTraceErrs = sum.OtherTraceErrorCount
	}
	errorCount, _, _, _ := contract.ResolveStepErrorCounts(toolErrs, failedCmds, otherTraceErrs, stepStatus)
	errorSummary := contract.FormatErrorCount(errorCount)
	errorDetail := contract.FormatErrorBreakdown(toolErrs, failedCmds, otherTraceErrs, stepStatus)
	if host == "" {
		for _, f := range storedFrames {
			if f.Hostname != "" {
				host = f.Hostname
				break
			}
		}
	}

	explicitLevel := ""
	if s.live != nil {
		explicitLevel = s.live.getThinkingLevel(run.ID)
	}
	thinkingLevel, thinkingLabel := resolveThinkingLevel(explicitLevel, model, thoughtCount, thoughtRunes, run.OutputTokens)

	frameCount := run.FrameCount
	if len(storedFrames) > frameCount {
		frameCount = len(storedFrames)
	}

	shot := s.latestReadyShotFast(ctx, run.ID, run.ShareID, p.Session, storedFrames)
	stage, stageLabel, _, activity, activityFull := classifyLiveStageSummary(run, stepStatus, stepStatusDetail, sum, storedFrames, shot)
	waitingEventID := ""
	if (stage == contract.StepStatusWaitingForUser || stepStatus == contract.StepStatusWaitingForUser) && s.accounts != nil {
		if traces, err := s.accounts.ListTraceEvents(ctx, p.OrgID, run.ID); err == nil {
			waitingEventID = extractLiveWaitingEventID(traces)
		}
	}
	var hubEst liveRunEstimate
	var hasHubEst bool
	if s.live != nil {
		hubEst, hasHubEst = s.live.getRunEstimate(run.ID)
	}
	var calSamples []tenant.ProgressSample
	if !run.Finalized {
		calSamples = s.loadProgressCalibration(ctx, p.OrgID, now)
	}
	progEst := computeLiveProgress(progressInput{
		Finalized:        run.Finalized,
		IsBackground:     run.IsBackground,
		Stage:            stage,
		ThinkingLevel:    thinkingLevel,
		Model:            model,
		Harness:          harness,
		Prompt:           prompt,
		LatestNote:       run.Description,
		DurationMS:       durationMS,
		ThoughtCount:     thoughtCount,
		LogicalToolCount: logicalToolCount,
		CommandCount:     cmdCount,
		FrameCount:       frameCount,
		OutputTokens:     run.OutputTokens,
		EditCount:        editCount,
		VerifyCount:      verifyCount,
		LastVerifyPassed: lastVerifyPassed,
		LastActionFailed: lastActionFailed,
		HasResponse:      hasResponse,
		PlanTotal:        planTotal,
		PlanDone:         planDone,
		PlanActive:       planActive,
		PlanStepTitle:    planStepTitle,
		ActionsSincePlan: actionsSincePlan,
		HasAIEstimate:    hasAIEst,
		AIEstimatePct:    aiEstPct,
		AIEstimatedSteps: aiEstSteps,
		AIEstimatedSecs:  aiEstSecs,
		ActionsSinceEst:  actionsSinceEst,
		HubEstimate:        hubEst,
		HasHubEstimate:     hasHubEst,
		DisableAIEstimates: !useAccurateProgress,
		Calibration:        calSamples,
	})

	vis := run.Visibility
	if vis == "" {
		vis = contract.VisPrivate
	}
	isMine := s.liveRunIsMine(ctx, p, run, now)
	harnessLink := resolveLiveHarnessLink(harness, run.SessionID, run.ConversationID, run.Workspace, isMine)
	wsOut := ""
	if isMine {
		wsOut = cleanLocalWorkspacePath(run.Workspace)
	}
	effSessID := tenant.EffectiveSessionID(run)
	sessURL := "/app/sessions/" + url.PathEscape(effSessID)
	sessWebURL := ""
	if appBase != "" {
		sessWebURL = appBase + sessURL
	}

	commitReady := false
	commitBranch := ""
	if sum != nil && sum.CommitReady {
		commitReady = true
		commitBranch = contract.CleanCommitBranch(sum.CommitBranch)
	} else if cr, cb := run.CommitReadyState(); cr {
		commitReady = true
		commitBranch = cb
	}
	if commitBranch == "" {
		commitBranch = contract.CleanCommitBranch(run.GitBranch)
	}
	if !commitReady || run.IsBackground || !run.Finalized || !isMine || run.Killed || man.Killed ||
		stepStatus == contract.StepStatusError || stepStatus == contract.StepStatusStoppedByUser || stepStatus == contract.StepStatusQuotaExceeded {
		commitReady = false
		commitBranch = ""
	}

	return LiveAgent{
		RunID:           run.ID,
		ShareID:         run.ShareID,
		SessionID:       run.SessionID,
		SessionTitle:    run.SessionTitle,
		SessionURL:      sessURL,
		SessionWebURL:   sessWebURL,
		PreviousRunID:   run.PreviousRunID,
		PreviousStepID:  run.PreviousRunID,
		IsBackground:    run.IsBackground,
		BackgroundKind:  run.BackgroundKind,
		AgentName:       run.AgentName,
		AgentRole:       run.AgentRole,
		Killed:          run.Killed || man.Killed,
		RunURL:          stepURL,
		StepURL:         stepURL,
		WebURL:          webURL,
		Label:           label,
		Prompt:          prompt,
		Visibility:      vis,
		IsMine:          isMine,
		OwnerEmail:      run.OwnerEmail,
		Hostname:        host,
		Model:           model,
		Harness:         harness,
		ConversationID:  run.ConversationID,
		Workspace:       wsOut,
		GitRepo:         run.GitRepo,
		GitBranch:       run.GitBranch,
		CommitReady:     commitReady,
		CommitBranch:    commitBranch,
		HarnessID:       harnessLink.ID,
		HarnessLabel:    harnessLink.Label,
		HarnessURL:      harnessLink.URL,
		HarnessWebURL:   harnessLink.WebURL,
		HarnessCLI:      harnessLink.CLI,
		HarnessScope:    harnessLink.Scope,
		CreatedAt:       run.CreatedAt,
		CreatedUnixMS:   createdUnixMS,
		LiveStartMS:     liveStartMS,
		DurationMS:      durationMS,
		DurationLabel:   durLabel,
		Running:         !run.Finalized,
		Finalized:       run.Finalized,
		Status:          stepStatus,
		StatusLabel:     stepStatusLabel,
		StatusDetail:    stepStatusDetail,
		Stage:           stage,
		StageLabel:      stageLabel,
		StageColor:      resolveLiveDotColor(stage, stepStatus, run.Finalized, progEst.Progress),
		Activity:        activity,
		ActivityFull:    activityFull,
		WaitingEventID:  waitingEventID,
		ThinkingLevel:   thinkingLevel,
		ThinkingLabel:   thinkingLabel,
		Progress:        progEst.Progress,
		ProgressCeiling: progEst.ProgressCeiling,
		ProgressSource:  progEst.Source,
		ProgressLabel:   progEst.Label,
		ProgressDetail:  progEst.Detail,
		PlanDone:        progEst.PlanDone,
		PlanTotal:       progEst.PlanTotal,
		WorkSteps:       progEst.WorkSteps,
		ExpectedSteps:   progEst.ExpectedSteps,
		ExpectedMS:      progEst.ExpectedMS,
		ETASeconds:      progEst.ETASeconds,
		FrameCount:      frameCount,
		EventCount:      traceCount,
		CommandCount:    cmdCount,
		ErrorCount:      errorCount,
		ErrorSummary:    errorSummary,
		ErrorDetail:     errorDetail,
		InputTokens:     run.InputTokens,
		CacheReadTokens: run.CacheReadTokens,
		OutputTokens:    run.OutputTokens,
		TotalTokens:     totalTokens,
		TokenSummary:    tokenSummary,
		TokenDetail:     tokenDetail,
		LatestShot:      shot,
	}
}

func (s *Server) latestReadyShotFast(ctx context.Context, runID, shareID string, useShareURLs bool, frames []contract.StoredFrame) *LiveShot {
	if len(frames) == 0 {
		return nil
	}
	checked := 0
	for i := len(frames) - 1; i >= 0 && checked < 6; i-- {
		checked++
		if !s.isStoredFrameReady(ctx, runID, frames, i) {
			continue
		}
		f := frames[i]
		branchQuery := ""
		if b := contract.NormalizeBranch(f.Branch); b != "" && b != "main" {
			branchQuery = "?branch=" + url.QueryEscape(b)
		}
		thumbURL := "/runs/" + runID + "/thumb/" + strconv.Itoa(f.Seq) + branchQuery
		fullURL := "/runs/" + runID + "/frames/" + strconv.Itoa(f.Seq) + branchQuery
		if useShareURLs && contract.ValidShareID(shareID) {
			shareThumbURL := "/s/" + shareID + "/thumb/" + strconv.Itoa(f.Seq)
			fullShareURL := "/s/" + shareID + "/frames/" + strconv.Itoa(f.Seq)
			if branchQuery != "" {
				shareThumbURL += branchQuery
				fullShareURL += branchQuery
			}
			thumbURL = shareThumbURL
			fullURL = fullShareURL
		}
		return &LiveShot{
			Seq:      f.Seq,
			Branch:   f.Branch,
			ImageURL: thumbURL,
			ThumbURL: thumbURL,
			FullURL:  fullURL,
			Caption:  shotCaption(f),
			Trigger:  f.Trigger,
			Ts:       f.Ts,
		}
	}
	return nil
}

func classifyLiveStageSummary(run tenant.RunMeta, stepStatus, stepStatusDetail string, sum *tenant.RunListSummary, frames []contract.StoredFrame, shot *LiveShot) (stage, label, color, activity, activityFull string) {
	if run.Finalized {
		switch stepStatus {
		case contract.StepStatusWaitingForUser:
			qAct := firstNonBlank(stepStatusDetail, run.Prompt)
			if qAct == "" {
				qAct = "Waiting for your answer"
			}
			s, f := liveActivityPair(qAct, 88)
			return "waiting_for_user", "Waiting for user", "#ef4444", s, f
		case contract.StepStatusError, contract.StepStatusQuotaExceeded:
			return "error", contract.FormatStepStatusLabel(stepStatus), "#f87171", cleanOneLine(run.Prompt, 88), ""
		case contract.StepStatusStoppedByUser:
			raw := firstNonBlank(stepStatusDetail, run.Prompt)
			s, f := liveActivityPair(raw, 88)
			if strings.TrimSpace(raw) == strings.TrimSpace(run.Prompt) {
				f = ""
			}
			return "stopped", "Stopped", "#38bdf8", s, f
		case contract.StepStatusInactive:
			raw := firstNonBlank(stepStatusDetail, run.Prompt)
			s, f := liveActivityPair(raw, 88)
			if strings.TrimSpace(raw) == strings.TrimSpace(run.Prompt) {
				f = ""
			}
			return "stopped", "Inactive", "#38bdf8", s, f
		default:
			act := ""
			if shot != nil && shot.Caption != "" {
				act = shot.Caption
			}
			return "completed", "Completed", "#38bdf8", act, ""
		}
	}
	if stepStatus == contract.StepStatusWaitingForUser {
		qAct := stepStatusDetail
		if qAct == "" && sum != nil {
			qAct = contract.ExtractAskUserQuestionSummary(sum.LatestTraceArgs, sum.LatestTraceText)
		}
		if qAct == "" {
			qAct = "Waiting for your answer"
		}
		s, f := liveActivityPair(qAct, 88)
		return "waiting_for_user", "Waiting for user", "#ef4444", s, f
	}

	type timedItem struct {
		ns      int64
		kind    string
		summary string
		detail  string
		full    string
	}
	var latest timedItem
	consider := func(ns int64, kind, summary, detail, full string) {
		if ns >= latest.ns {
			latest = timedItem{ns: ns, kind: kind, summary: summary, detail: detail, full: full}
		}
	}

	for i, f := range frames {
		ns := parseTimeNano(f.Ts)
		if ns == 0 {
			ns = parseTimeNano(f.ReceivedAt)
		}
		if ns == 0 {
			ns = int64(i + 1)
		}
		consider(ns, "frame", "Capturing screen", shotCaption(f), "")
	}
	if sum != nil && sum.HasLatestCmd {
		rawCmd := strings.TrimSpace(sum.LatestCmdText)
		if rawCmd != "" {
			rawCmd = "$ " + rawCmd
		} else {
			rawCmd = "$"
		}
		s, full := liveActivityPair(rawCmd, 88)
		consider(sum.LatestCmdNS, "command", "Running command", s, full)
	}
	if sum != nil && sum.HasLatestTrace {
		ns := sum.LatestTraceNS
		switch sum.LatestTraceKind {
		case "user_prompt":
			s, full := liveActivityPair(sum.LatestTraceText, 88)
			if strings.TrimSpace(sum.LatestTraceText) == strings.TrimSpace(run.Prompt) {
				full = ""
			}
			consider(ns, "planning", "Reading prompt", s, full)
		case "thought":
			s, full := liveActivityPair(sum.LatestTraceText, 88)
			consider(ns, "thinking", "Thinking", s, full)
		case "tool_call":
			tName := strings.TrimSpace(sum.LatestTraceTool)
			if tName == "" {
				tName = "tool"
			}
			s, full := liveActivityPair(firstNonBlank(sum.LatestTraceArgs, sum.LatestTraceText), 88)
			consider(ns, "tool", "Running "+cleanOneLine(tName, 28), s, full)
		case "tool_result":
			tName := strings.TrimSpace(sum.LatestTraceTool)
			rawRes := strings.TrimSpace(sum.LatestTraceResult)
			det := cleanOneLine(rawRes, 88)
			full := ""
			if tName != "" && det != "" {
				det, full = liveActivityPair(tName+" · "+rawRes, 88)
			} else if tName != "" {
				det = cleanOneLine("Finished "+tName, 88)
			} else if rawRes != "" {
				det, full = liveActivityPair(rawRes, 88)
			}
			consider(ns, "analyzing", "Analyzing output", det, full)
		case "subagent":
			s, full := liveActivityPair(firstNonBlank(sum.LatestTraceTool, sum.LatestTraceText), 88)
			consider(ns, "subagent", "Subagent active", s, full)
		case "assistant_response":
			s, full := liveActivityPair(sum.LatestTraceText, 88)
			consider(ns, "responding", "Synthesizing", s, full)
		}
	}

	switch latest.kind {
	case "planning":
		return "planning", latest.summary, "#818cf8", latest.detail, latest.full
	case "thinking":
		return "thinking", latest.summary, "#a78bfa", latest.detail, latest.full
	case "tool":
		return "tool", latest.summary, "#fbbf24", latest.detail, latest.full
	case "command":
		return "command", latest.summary, "#2dd4bf", latest.detail, latest.full
	case "frame":
		return "capturing", latest.summary, "#60a5fa", latest.detail, latest.full
	case "analyzing":
		return "analyzing", latest.summary, "#38bdf8", latest.detail, latest.full
	case "subagent":
		return "subagent", latest.summary, "#22d3ee", latest.detail, latest.full
	case "responding":
		return "responding", latest.summary, "#6ee7b7", latest.detail, latest.full
	default:
		return "starting", "Starting", "#facc15", cleanOneLine(run.Prompt, 88), ""
	}
}

// sweepGCBackground runs pending storage_gc cleanup off the HTTP request path,
// rate-limited per org and bounded by Server.Close() so tests never leak goroutines.
func (s *Server) sweepGCBackground(orgID string) {
	if s == nil || s.runCache == nil || orgID == "" {
		return
	}
	now := time.Now()
	s.runCache.mu.Lock()
	if s.runCache.closed {
		s.runCache.mu.Unlock()
		return
	}
	if last, ok := s.runCache.lastSweep[orgID]; ok && now.Sub(last) < gcSweepMinInterval {
		s.runCache.mu.Unlock()
		return
	}
	s.runCache.lastSweep[orgID] = now
	s.runCache.bgWG.Add(1)
	s.runCache.mu.Unlock()

	go func() {
		defer s.runCache.bgWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if s.live != nil {
			go func() {
				select {
				case <-s.live.done:
					cancel()
				case <-ctx.Done():
				}
			}()
		}
		s.sweepGC(ctx, orgID)
	}()
}

// representativeFrameSource selects and opens ONLY the single representative frame PNG
// needed by /preview-thumb and /preview-frame instead of downloading every PNG in the run.
func (s *Server) representativeFrameSource(ctx context.Context, runID string) (preview.Source, error) {
	man, err := s.cachedManifestForRunID(ctx, runID)
	if err != nil {
		return preview.Source{}, err
	}
	if len(man.Frames) == 0 {
		return preview.Source{}, errNotFound
	}
	type orderedFrame struct {
		at time.Time
		f  contract.StoredFrame
	}
	items := make([]orderedFrame, len(man.Frames))
	for i, f := range man.Frames {
		items[i] = orderedFrame{at: previewAt(f.Ts).at, f: f}
	}
	for i := 1; i < len(items); i++ {
		j := i
		for j > 0 && items[j].at.Before(items[j-1].at) {
			items[j], items[j-1] = items[j-1], items[j]
			j--
		}
	}
	ordered := make([]contract.StoredFrame, len(items))
	for i := range items {
		ordered[i] = items[i].f
	}

	buildSrc := func(f contract.StoredFrame, pngBytes []byte) preview.Source {
		stamp := previewAt(f.Ts)
		spaceW, spaceH := man.ScreenW, man.ScreenH
		if f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 {
			spaceW, spaceH = f.Monitor.W, f.Monitor.H
		}
		return preview.Source{
			Kind: "frame", Seq: f.Seq, Trigger: f.Trigger, PNG: pngBytes,
			X: f.X, Y: f.Y, ScreenW: spaceW, ScreenH: spaceH,
			AtMS: stamp.ms, HasAt: stamp.ok,
		}
	}
	hasValidMarker := func(f contract.StoredFrame) bool {
		if f.Trigger != "click" && f.Trigger != "key" {
			return false
		}
		spaceW, spaceH := man.ScreenW, man.ScreenH
		if f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 {
			spaceW, spaceH = f.Monitor.W, f.Monitor.H
		}
		if spaceW < 1 || spaceH < 1 {
			return false
		}
		return f.X >= 0 && f.Y >= 0 && f.X <= spaceW && f.Y <= spaceH
	}
	tryOpen := func(f contract.StoredFrame) ([]byte, bool) {
		rc, err := s.openFrameResolved(ctx, runID, f.Branch, f.Seq)
		if err != nil {
			return nil, false
		}
		raw, rerr := io.ReadAll(io.LimitReader(rc, 8<<20))
		rc.Close()
		if rerr != nil || len(raw) == 0 {
			return nil, false
		}
		return raw, true
	}

	for _, f := range ordered {
		if f.Trigger == "click" && hasValidMarker(f) {
			if pngBytes, ok := tryOpen(f); ok {
				return buildSrc(f, pngBytes), nil
			}
		}
	}
	for _, f := range ordered {
		if f.Trigger == "key" && hasValidMarker(f) {
			if pngBytes, ok := tryOpen(f); ok {
				return buildSrc(f, pngBytes), nil
			}
		}
	}
	for _, f := range ordered {
		if pngBytes, ok := tryOpen(f); ok {
			return buildSrc(f, pngBytes), nil
		}
	}
	return preview.Source{}, errNotFound
}

// Unused import guard for http if needed by future extensions.
var _ *http.Request

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
