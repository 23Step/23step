package cdpinput

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/23Step/23step-client/cli/internal/capture"
	"github.com/23Step/23step-client/cli/internal/contract"
	"github.com/23Step/23step-client/cli/internal/urlprobe"
)

const bindingName = "step23Input"

// Shot is one browser viewport captured through Page.captureScreenshot.
// X and Y are pixel coordinates inside PNG.
type Shot struct {
	PNG   []byte
	W     int
	H     int
	X     int
	Y     int
	URL   string
	Title string
}

// Listener attaches to Chrome over the DevTools protocol, forwards DOM clicks
// and keys, and captures viewport PNGs when X11 is not used or Chrome runs headless.
type Listener struct {
	Probe *urlprobe.Probe
	// Headless forces CDP screenshot mode (including page-load timer frames)
	// even when /json/version does not report HeadlessChrome.
	Headless bool
	// ResolveBase optionally resolves the current loopback DevTools base URL
	// dynamically (for example when a lifecycle hook updates <state-dir>/cdp_url).
	ResolveBase func() (string, bool)
	// AllowBase optionally gates whether this listener may attach to or remain
	// attached to a discovered DevTools base URL.
	AllowBase func(base string) bool

	mu     sync.Mutex
	active *connState
}

// Run discovers a loopback DevTools endpoint and listens until ctx is done.
// It retries while Chrome is not open yet. emit receives DOM clicks and keys.
func Run(ctx context.Context, probe *urlprobe.Probe, emit func(capture.Event)) {
	(&Listener{Probe: probe}).Run(ctx, emit)
}

// Run discovers a loopback DevTools endpoint and listens until ctx is done.
func (l *Listener) Run(ctx context.Context, emit func(capture.Event)) {
	probe := l.Probe
	if probe == nil {
		probe = urlprobe.Default
	}
	for {
		if ctx.Err() != nil {
			return
		}
		var (
			base string
			ok   bool
		)
		if l.ResolveBase != nil {
			base, ok = l.ResolveBase()
		} else {
			base, ok = probe.DevToolsBase()
		}
		if !ok || (l.AllowBase != nil && !l.AllowBase(base)) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
			continue
		}
		err := l.listen(ctx, base, emit)
		if err != nil && ctx.Err() == nil {
			// Avoid spamming logs while waiting for Chrome to start listening on an override port.
			if !isDialRefused(err) {
				log.Printf("cdp input: %v", err)
			}
		}
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Capture grabs a PNG of the page viewport for ev through Page.captureScreenshot.
func (l *Listener) Capture(ctx context.Context, ev capture.Event) (Shot, error) {
	l.mu.Lock()
	st := l.active
	l.mu.Unlock()
	if st == nil {
		return Shot{}, errors.New("cdp screenshot: not connected")
	}
	if l.AllowBase != nil && st.base != "" && !l.AllowBase(st.base) {
		return Shot{}, errors.New("cdp screenshot: port claimed by another session")
	}
	return st.capture(ctx, ev)
}

// ViewportSize probes an open Chrome page for its viewport pixel dimensions.
func ViewportSize(ctx context.Context, probe *urlprobe.Probe) (int, int, bool) {
	if probe == nil {
		probe = urlprobe.Default
	}
	base, ok := probe.DevToolsBase()
	if !ok {
		return 0, 0, false
	}
	pctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, strings.TrimRight(base, "/")+"/json", nil)
	if err != nil {
		return 0, 0, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, 0, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		return 0, 0, false
	}
	var pages []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
		WS   string `json:"webSocketDebuggerUrl"`
	}
	if json.Unmarshal(body, &pages) != nil {
		return 0, 0, false
	}
	for _, p := range pages {
		if p.Type != "page" || !pageURL(p.URL) || !loopbackWS(p.WS) {
			continue
		}
		w, h, ok := layoutViewport(pctx, p.WS)
		if ok {
			return w, h, true
		}
	}
	return 0, 0, false
}

func layoutViewport(ctx context.Context, wsURL string) (int, int, bool) {
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return 0, 0, false
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(1 << 20)
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Page.getLayoutMetrics"}`)); err != nil {
		return 0, 0, false
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return 0, 0, false
		}
		var msg struct {
			ID     int `json:"id"`
			Result struct {
				CSSVisualViewport struct {
					ClientWidth  float64 `json:"clientWidth"`
					ClientHeight float64 `json:"clientHeight"`
				} `json:"cssVisualViewport"`
				LayoutViewport struct {
					ClientWidth  int `json:"clientWidth"`
					ClientHeight int `json:"clientHeight"`
				} `json:"layoutViewport"`
			} `json:"result"`
		}
		if json.Unmarshal(data, &msg) != nil || msg.ID != 1 {
			continue
		}
		w, h := msg.Result.LayoutViewport.ClientWidth, msg.Result.LayoutViewport.ClientHeight
		if w <= 0 || h <= 0 {
			w = int(math.Round(msg.Result.CSSVisualViewport.ClientWidth))
			h = int(math.Round(msg.Result.CSSVisualViewport.ClientHeight))
		}
		if w < 1 || h < 1 || w > 16384 || h > 16384 {
			return 0, 0, false
		}
		return w, h, true
	}
}

type rpcReply struct {
	result json.RawMessage
	err    string
}

type sessionMeta struct {
	sessionID string
	targetID  string
	url       string
	title     string
	lastNav   string
	armed     bool
}

type connState struct {
	conn     *websocket.Conn
	base     string
	headless bool

	mu          sync.Mutex
	next        int
	closed      bool
	pending     map[int]chan rpcReply
	boundsWait  map[int]string
	sessions    map[string]*sessionMeta
	byTarget    map[string]string
	lastSession string
}

func newConnState(conn *websocket.Conn, base string, headless bool) *connState {
	return &connState{
		conn:       conn,
		base:       base,
		headless:   headless,
		next:       1,
		pending:    map[int]chan rpcReply{},
		boundsWait: map[int]string{},
		sessions:   map[string]*sessionMeta{},
		byTarget:   map[string]string{},
	}
}

func (st *connState) closeAll() {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return
	}
	st.closed = true
	pending := st.pending
	st.pending = map[int]chan rpcReply{}
	st.mu.Unlock()
	for _, ch := range pending {
		ch <- rpcReply{err: "connection closed"}
	}
}

func (st *connState) send(ctx context.Context, session, method string, params any) (int, error) {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return 0, errors.New("cdp connection closed")
	}
	id := st.next
	st.next++
	if method == "Browser.getWindowForTarget" && session != "" {
		st.boundsWait[id] = session
	}
	st.mu.Unlock()

	raw, err := marshalCDP(id, session, method, params)
	if err != nil {
		return 0, err
	}
	if err := st.conn.Write(ctx, websocket.MessageText, raw); err != nil {
		if method == "Browser.getWindowForTarget" && session != "" {
			st.mu.Lock()
			delete(st.boundsWait, id)
			st.mu.Unlock()
		}
		return 0, err
	}
	return id, nil
}

func (st *connState) rpc(ctx context.Context, session, method string, params any) (json.RawMessage, error) {
	ch := make(chan rpcReply, 1)
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return nil, errors.New("cdp connection closed")
	}
	id := st.next
	st.next++
	st.pending[id] = ch
	st.mu.Unlock()

	raw, err := marshalCDP(id, session, method, params)
	if err != nil {
		st.mu.Lock()
		delete(st.pending, id)
		st.mu.Unlock()
		return nil, err
	}
	if err := st.conn.Write(ctx, websocket.MessageText, raw); err != nil {
		st.mu.Lock()
		delete(st.pending, id)
		st.mu.Unlock()
		return nil, err
	}
	select {
	case rep := <-ch:
		if rep.err != "" {
			return nil, fmt.Errorf("cdp %s: %s", method, rep.err)
		}
		return rep.result, nil
	case <-ctx.Done():
		st.mu.Lock()
		delete(st.pending, id)
		st.mu.Unlock()
		return nil, ctx.Err()
	}
}

func marshalCDP(id int, session, method string, params any) ([]byte, error) {
	msg := map[string]any{"id": id, "method": method}
	if session != "" && method != "Browser.getWindowForTarget" {
		msg["sessionId"] = session
	}
	if params != nil {
		msg["params"] = params
	}
	return json.Marshal(msg)
}

func (st *connState) pickSession(preferred string) (string, string, string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if preferred != "" {
		if m, ok := st.sessions[preferred]; ok {
			return m.sessionID, m.url, m.title
		}
	}
	if st.lastSession != "" {
		if m, ok := st.sessions[st.lastSession]; ok {
			return m.sessionID, m.url, m.title
		}
	}
	for _, m := range st.sessions {
		return m.sessionID, m.url, m.title
	}
	return "", "", ""
}

func (st *connState) capture(ctx context.Context, ev capture.Event) (Shot, error) {
	session, metaURL, metaTitle := st.pickSession(ev.SessionID)
	if session == "" {
		return Shot{}, errors.New("cdp screenshot: no page session")
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := st.rpc(cctx, session, "Page.captureScreenshot", map[string]any{
		"format": "png",
	})
	if err != nil {
		return Shot{}, err
	}
	var res struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || res.Data == "" {
		return Shot{}, errors.New("cdp screenshot: empty payload")
	}
	pngBytes, err := base64.StdEncoding.DecodeString(res.Data)
	if err != nil {
		return Shot{}, fmt.Errorf("cdp screenshot decode: %w", err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 {
		return Shot{}, errors.New("cdp screenshot: invalid png")
	}
	x, y := ev.VX, ev.VY
	if ev.VW > 0 && ev.VH > 0 {
		x = int(math.Round(float64(ev.VX) * float64(cfg.Width) / float64(ev.VW)))
		y = int(math.Round(float64(ev.VY) * float64(cfg.Height) / float64(ev.VH)))
	}
	if x < 0 {
		x = 0
	} else if x >= cfg.Width {
		x = cfg.Width - 1
	}
	if y < 0 {
		y = 0
	} else if y >= cfg.Height {
		y = cfg.Height - 1
	}
	u := ev.URL
	if u == "" {
		u = metaURL
	}
	title := ev.Title
	if title == "" {
		title = metaTitle
	}
	return Shot{
		PNG:   pngBytes,
		W:     cfg.Width,
		H:     cfg.Height,
		X:     x,
		Y:     y,
		URL:   u,
		Title: title,
	}, nil
}

func (l *Listener) listen(ctx context.Context, base string, rawEmit func(capture.Event)) error {
	probe := l.Probe
	if probe == nil {
		probe = urlprobe.Default
	}
	wsURL, browserHeadless, err := browserSocket(ctx, probe, base)
	if err != nil {
		return err
	}
	isHeadless := l.Headless || browserHeadless
	log.Printf("cdp input: listening on %s (headless=%t)", base, isHeadless)

	connCtx, connCancel := context.WithCancel(ctx)
	defer connCancel()

	conn, _, err := websocket.Dial(connCtx, wsURL, nil)
	if err != nil {
		return err
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(32 << 20)

	stillAllowed := func() bool {
		if l.AllowBase != nil && !l.AllowBase(base) {
			return false
		}
		if l.ResolveBase != nil {
			want, ok := l.ResolveBase()
			if !ok || strings.TrimRight(want, "/") != strings.TrimRight(base, "/") {
				return false
			}
		}
		return true
	}
	emit := func(ev capture.Event) {
		if rawEmit == nil {
			return
		}
		if !stillAllowed() {
			connCancel()
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return
		}
		rawEmit(ev)
	}
	if l.AllowBase != nil || l.ResolveBase != nil {
		go func() {
			t := time.NewTicker(250 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-connCtx.Done():
					return
				case <-t.C:
					if !stillAllowed() {
						connCancel()
						_ = conn.Close(websocket.StatusNormalClosure, "")
						return
					}
				}
			}
		}()
	}

	st := newConnState(conn, base, isHeadless)
	l.mu.Lock()
	l.active = st
	l.mu.Unlock()
	defer func() {
		st.closeAll()
		l.mu.Lock()
		if l.active == st {
			l.active = nil
		}
		l.mu.Unlock()
	}()

	if _, err := st.send(connCtx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}); err != nil {
		return err
	}
	if _, err := st.send(connCtx, "", "Target.setAutoAttach", map[string]any{
		"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true,
	}); err != nil {
		return err
	}
	go attachOpenPages(connCtx, base, st)

	for {
		_, data, err := conn.Read(connCtx)
		if err != nil {
			if ctx.Err() != nil || connCtx.Err() != nil {
				return nil
			}
			return err
		}
		var msg struct {
			ID        int             `json:"id"`
			SessionID string          `json:"sessionId"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			Result    json.RawMessage `json:"result"`
			Error     *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.ID != 0 {
			st.mu.Lock()
			ch := st.pending[msg.ID]
			if ch != nil {
				delete(st.pending, msg.ID)
			}
			boundsSession := st.boundsWait[msg.ID]
			if boundsSession != "" {
				delete(st.boundsWait, msg.ID)
			}
			st.mu.Unlock()
			if ch != nil {
				errMsg := ""
				if msg.Error != nil {
					errMsg = msg.Error.Message
					if errMsg == "" {
						errMsg = "rpc error"
					}
				}
				ch <- rpcReply{result: msg.Result, err: errMsg}
			}
			if boundsSession != "" {
				go st.injectBounds(ctx, boundsSession, msg.Result)
			}
		}
		if msg.Method == "" {
			continue
		}
		switch msg.Method {
		case "Target.targetCreated":
			var p struct {
				TargetInfo struct {
					TargetID string `json:"targetId"`
					Type     string `json:"type"`
					URL      string `json:"url"`
				} `json:"targetInfo"`
			}
			if json.Unmarshal(msg.Params, &p) != nil || p.TargetInfo.Type != "page" || !pageURL(p.TargetInfo.URL) || p.TargetInfo.TargetID == "" {
				continue
			}
			st.mu.Lock()
			_, attached := st.byTarget[p.TargetInfo.TargetID]
			st.mu.Unlock()
			if !attached {
				go func(tid string) {
					_, _ = st.send(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tid, "flatten": true})
				}(p.TargetInfo.TargetID)
			}
		case "Target.attachedToTarget":
			var p struct {
				SessionID  string `json:"sessionId"`
				TargetInfo struct {
					TargetID string `json:"targetId"`
					Type     string `json:"type"`
					URL      string `json:"url"`
					Title    string `json:"title"`
				} `json:"targetInfo"`
			}
			if json.Unmarshal(msg.Params, &p) != nil || p.SessionID == "" || p.TargetInfo.Type != "page" || !pageURL(p.TargetInfo.URL) {
				continue
			}
			st.registerSession(p.SessionID, p.TargetInfo.TargetID, p.TargetInfo.URL, p.TargetInfo.Title)
			go st.arm(ctx, p.SessionID, p.TargetInfo.TargetID, emit)
		case "Target.targetInfoChanged":
			var p struct {
				TargetInfo struct {
					TargetID string `json:"targetId"`
					Type     string `json:"type"`
					URL      string `json:"url"`
					Title    string `json:"title"`
				} `json:"targetInfo"`
			}
			if json.Unmarshal(msg.Params, &p) != nil || p.TargetInfo.TargetID == "" {
				continue
			}
			st.updateTargetInfo(p.TargetInfo.TargetID, p.TargetInfo.URL, p.TargetInfo.Title)
			if p.TargetInfo.Type == "page" && pageURL(p.TargetInfo.URL) {
				st.mu.Lock()
				_, attached := st.byTarget[p.TargetInfo.TargetID]
				st.mu.Unlock()
				if !attached {
					go func(tid string) {
						_, _ = st.send(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tid, "flatten": true})
					}(p.TargetInfo.TargetID)
				}
			}
		case "Target.detachedFromTarget":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(msg.Params, &p) == nil && p.SessionID != "" {
				st.removeSession(p.SessionID)
			}
		case "Target.targetDestroyed":
			var p struct {
				TargetID string `json:"targetId"`
			}
			if json.Unmarshal(msg.Params, &p) == nil && p.TargetID != "" {
				st.removeTarget(p.TargetID)
			}
		case "Runtime.bindingCalled":
			var p struct {
				Name    string `json:"name"`
				Payload string `json:"payload"`
			}
			if json.Unmarshal(msg.Params, &p) != nil || p.Name != bindingName {
				continue
			}
			ev, ok := parsePayload(p.Payload)
			if !ok {
				continue
			}
			ev.SessionID = msg.SessionID
			ev.Headless = isHeadless
			st.touchSession(msg.SessionID, ev.URL, ev.Title)
			if emit != nil {
				emit(ev)
			}
		case "Page.loadEventFired", "Page.navigatedWithinDocument":
			if msg.SessionID != "" {
				go st.onPageLoaded(ctx, msg.SessionID, emit)
			}
		}
	}
}

func (st *connState) registerSession(sessionID, targetID, rawURL, title string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	m := st.sessions[sessionID]
	if m == nil {
		m = &sessionMeta{sessionID: sessionID, targetID: targetID}
		st.sessions[sessionID] = m
	}
	if targetID != "" {
		m.targetID = targetID
		st.byTarget[targetID] = sessionID
	}
	if u := stripUserinfo(rawURL); u != "" {
		m.url = u
	}
	if title != "" {
		m.title = title
	}
	if st.lastSession == "" {
		st.lastSession = sessionID
	}
}

func (st *connState) updateTargetInfo(targetID, rawURL, title string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	sid := st.byTarget[targetID]
	if sid == "" {
		return
	}
	m := st.sessions[sid]
	if m == nil {
		return
	}
	if u := stripUserinfo(rawURL); u != "" {
		m.url = u
	}
	if title != "" {
		m.title = title
	}
}

func (st *connState) touchSession(sessionID, cleanURL, title string) {
	if sessionID == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.lastSession = sessionID
	if m := st.sessions[sessionID]; m != nil {
		if cleanURL != "" {
			m.url = cleanURL
		}
		if title != "" {
			m.title = title
		}
	}
}

func (st *connState) removeSession(sessionID string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	m := st.sessions[sessionID]
	delete(st.sessions, sessionID)
	if m != nil && m.targetID != "" {
		delete(st.byTarget, m.targetID)
	}
	if st.lastSession == sessionID {
		st.lastSession = ""
		for sid := range st.sessions {
			st.lastSession = sid
			break
		}
	}
}

func (st *connState) removeTarget(targetID string) {
	st.mu.Lock()
	sid := st.byTarget[targetID]
	st.mu.Unlock()
	if sid != "" {
		st.removeSession(sid)
	}
}

func attachOpenPages(ctx context.Context, base string, st *connState) {
	type pageEntry struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		URL  string `json:"url"`
	}
	var pages []pageEntry
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/json", nil); err == nil {
		if resp, rerr := http.DefaultClient.Do(req); rerr == nil {
			body, berr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if berr == nil && resp.StatusCode == http.StatusOK {
				_ = json.Unmarshal(body, &pages)
			}
		}
	}
	if len(pages) == 0 {
		tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		raw, err := st.rpc(tctx, "", "Target.getTargets", map[string]any{})
		cancel()
		if err == nil {
			var res struct {
				TargetInfos []struct {
					TargetID string `json:"targetId"`
					Type     string `json:"type"`
					URL      string `json:"url"`
				} `json:"targetInfos"`
			}
			if json.Unmarshal(raw, &res) == nil {
				for _, ti := range res.TargetInfos {
					pages = append(pages, pageEntry{Type: ti.Type, ID: ti.TargetID, URL: ti.URL})
				}
			}
		}
	}
	for _, p := range pages {
		if p.Type != "page" || !pageURL(p.URL) || p.ID == "" {
			continue
		}
		st.mu.Lock()
		_, attached := st.byTarget[p.ID]
		st.mu.Unlock()
		if !attached {
			_, _ = st.send(ctx, "", "Target.attachToTarget", map[string]any{"targetId": p.ID, "flatten": true})
		}
	}
}

func (st *connState) arm(ctx context.Context, session, target string, emit func(capture.Event)) {
	if ctx.Err() != nil {
		return
	}
	st.mu.Lock()
	m := st.sessions[session]
	if m == nil || m.armed {
		st.mu.Unlock()
		return
	}
	m.armed = true
	st.mu.Unlock()

	actx, acancel := context.WithTimeout(ctx, 3*time.Second)
	_, _ = st.rpc(actx, session, "Runtime.enable", map[string]any{})
	_, _ = st.rpc(actx, session, "Page.enable", map[string]any{})
	_, _ = st.rpc(actx, session, "Runtime.addBinding", map[string]any{"name": bindingName})
	_, _ = st.rpc(actx, session, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": pageScript})
	_, _ = st.rpc(actx, session, "Runtime.evaluate", map[string]any{"expression": pageScript})
	acancel()
	if !st.headless {
		_, _ = st.send(ctx, session, "Browser.getWindowForTarget", map[string]any{"targetId": target})
	}
	log.Printf("cdp input: armed %s", target)
	st.checkInitialPage(ctx, session, emit)
}

const navEvalExpr = `(function(){
  var dom = "";
  try {
    var nodes = document.querySelectorAll("h1,h2,h3,[role='dialog'],[role='alert'],[aria-live],button,a,[role='button'],[role='tab'],label");
    var lines = [];
    var vw = window.innerWidth || 1280, vh = window.innerHeight || 720;
    for (var i = 0; i < nodes.length && lines.length < 14; i++) {
      var n = nodes[i];
      if (!n || !n.getBoundingClientRect) continue;
      var br = n.getBoundingClientRect();
      if (!(br.width > 0) || !(br.height > 0) || br.bottom < 0 || br.top > vh || br.right < 0 || br.left > vw) continue;
      var t = String(n.tagName || "").toLowerCase();
      if (t === "input" || t === "textarea" || t === "select") continue;
      var rl = (n.getAttribute && n.getAttribute("role")) || t;
      var lbl = (n.getAttribute && n.getAttribute("aria-label")) || "";
      if (!lbl && n.innerText) lbl = String(n.innerText).replace(/\s+/g, " ").trim().slice(0, 64);
      if (!lbl) continue;
      lines.push("[" + rl + "] " + lbl);
    }
    dom = lines.join("\n").slice(0, 900);
  } catch (e) {}
  return JSON.stringify({ready: String(document.readyState||""), url: String(location.href||""), title: String(document.title||""), dom: dom});
})()`

func (st *connState) checkInitialPage(ctx context.Context, session string, emit func(capture.Event)) {
	ectx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Re-evaluate idempotent pageScript in case the document committed while arm() was attaching.
	_, _ = st.rpc(ectx, session, "Runtime.evaluate", map[string]any{
		"expression": pageScript,
	})
	raw, err := st.rpc(ectx, session, "Runtime.evaluate", map[string]any{
		"expression":    navEvalExpr,
		"returnByValue": true,
	})
	if err != nil {
		return
	}
	info, ok := decodePageEval(raw)
	if !ok || info.Ready != "complete" {
		return
	}
	st.emitNav(session, info.URL, info.Title, info.DOM, emit)
}

func (st *connState) onPageLoaded(ctx context.Context, session string, emit func(capture.Event)) {
	ectx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Re-evaluate idempotent pageScript so navigations that raced Page.addScriptToEvaluateOnNewDocument stay armed.
	_, _ = st.rpc(ectx, session, "Runtime.evaluate", map[string]any{
		"expression": pageScript,
	})
	raw, err := st.rpc(ectx, session, "Runtime.evaluate", map[string]any{
		"expression":    navEvalExpr,
		"returnByValue": true,
	})
	if err != nil {
		return
	}
	info, ok := decodePageEval(raw)
	if !ok {
		return
	}
	st.emitNav(session, info.URL, info.Title, info.DOM, emit)
}

type pageEvalInfo struct {
	Ready string `json:"ready"`
	URL   string `json:"url"`
	Title string `json:"title"`
	DOM   string `json:"dom"`
}

func decodePageEval(raw json.RawMessage) (pageEvalInfo, bool) {
	var outer struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &outer) != nil || outer.Result.Value == "" {
		return pageEvalInfo{}, false
	}
	var info pageEvalInfo
	if json.Unmarshal([]byte(outer.Result.Value), &info) != nil {
		return pageEvalInfo{}, false
	}
	return info, true
}

func (st *connState) emitNav(session, rawURL, title, dom string, emit func(capture.Event)) {
	nav := navKey(rawURL)
	if nav == "" {
		return
	}
	cleanURL := stripUserinfo(rawURL)
	st.mu.Lock()
	m := st.sessions[session]
	if m == nil || m.lastNav == nav {
		st.mu.Unlock()
		return
	}
	m.lastNav = nav
	if cleanURL != "" {
		m.url = cleanURL
	}
	if title != "" {
		m.title = title
	}
	st.lastSession = session
	st.mu.Unlock()

	if emit != nil {
		emit(capture.Event{
			Kind:        contract.TriggerTimer,
			At:          time.Now(),
			URL:         cleanURL,
			Title:       title,
			DOMSnapshot: dom,
			SessionID:   session,
			Headless:    st.headless,
		})
	}
}

func (st *connState) injectBounds(ctx context.Context, session string, result json.RawMessage) {
	if ctx.Err() != nil || len(result) == 0 {
		return
	}
	var body struct {
		Bounds struct {
			Left   int `json:"left"`
			Top    int `json:"top"`
			Width  int `json:"width"`
			Height int `json:"height"`
		} `json:"bounds"`
	}
	if json.Unmarshal(result, &body) != nil || body.Bounds.Width <= 0 {
		return
	}
	raw, err := json.Marshal(map[string]int{
		"left": body.Bounds.Left, "top": body.Bounds.Top,
		"width": body.Bounds.Width, "height": body.Bounds.Height,
	})
	if err != nil {
		return
	}
	_, _ = st.send(ctx, session, "Runtime.evaluate", map[string]any{
		"expression": "window.__step23Bounds = " + string(raw),
	})
}

func browserSocket(ctx context.Context, probe *urlprobe.Probe, base string) (string, bool, error) {
	vctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(vctx, http.MethodGet, strings.TrimRight(base, "/")+"/json/version", nil)
	if err == nil {
		if resp, rerr := http.DefaultClient.Do(req); rerr == nil {
			body, berr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if berr == nil && resp.StatusCode == http.StatusOK {
				var meta struct {
					Browser   string `json:"Browser"`
					UserAgent string `json:"User-Agent"`
					WS        string `json:"webSocketDebuggerUrl"`
				}
				if json.Unmarshal(body, &meta) == nil && meta.WS != "" {
					if !loopbackWS(meta.WS) {
						return "", false, fmt.Errorf("devtools socket is not loopback")
					}
					headless := strings.Contains(strings.ToLower(meta.Browser), "headless") ||
						strings.Contains(strings.ToLower(meta.UserAgent), "headless")
					return meta.WS, headless, nil
				}
			}
		}
	}
	if probe != nil {
		if wsURL, ok := probe.DevToolsBrowserSocket(base); ok && loopbackWS(wsURL) {
			return wsURL, false, nil
		}
	}
	return "", false, fmt.Errorf("devtools version has no browser socket")
}

func loopbackWS(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func isDialRefused(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "connection refused") || strings.Contains(s, "connect: cannot assign")
}

func pageURL(raw string) bool {
	if raw == "" || raw == "about:blank" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "chrome", "chrome-untrusted", "chrome-extension", "devtools":
		return false
	default:
		return true
	}
}

func navKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "about:blank" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" {
			return ""
		}
		u.User = nil
		return u.String()
	case "file":
		if u.Path == "" {
			return ""
		}
		u.User = nil
		return u.String()
	default:
		return ""
	}
}

func parsePayload(payload string) (capture.Event, bool) {
	if len(payload) == 0 || len(payload) > 16384 {
		return capture.Event{}, false
	}
	var raw struct {
		Kind        string `json:"kind"`
		Button      int    `json:"button"`
		X           int    `json:"x"`
		Y           int    `json:"y"`
		VX          int    `json:"vx"`
		VY          int    `json:"vy"`
		VW          int    `json:"vw"`
		VH          int    `json:"vh"`
		KeyCategory string `json:"keyCategory"`
		Focus       bool   `json:"focus"`
		URL         string `json:"url"`
		Title       string `json:"title"`
		DOM         string `json:"dom"`
		Box         *struct {
			Left    float64 `json:"left"`
			Top     float64 `json:"top"`
			Width   float64 `json:"width"`
			Height  float64 `json:"height"`
			OriginX float64 `json:"originX"`
			OriginY float64 `json:"originY"`
			DPR     float64 `json:"dpr"`
		} `json:"box"`
		Element *struct {
			Tag  string                `json:"tag"`
			Role string                `json:"role"`
			Type string                `json:"type"`
			Name string                `json:"name"`
			Rect *contract.ElementRect `json:"rect"`
		} `json:"element"`
	}
	if json.Unmarshal([]byte(payload), &raw) != nil {
		return capture.Event{}, false
	}
	kind := raw.Kind
	if kind != contract.TriggerClick && kind != contract.TriggerKey {
		return capture.Event{}, false
	}
	ev := capture.Event{
		Kind:        kind,
		X:           raw.X,
		Y:           raw.Y,
		VX:          raw.VX,
		VY:          raw.VY,
		VW:          raw.VW,
		VH:          raw.VH,
		At:          time.Now(),
		URL:         stripUserinfo(raw.URL),
		Title:       raw.Title,
		DOMSnapshot: raw.DOM,
		Screen:      true,
	}
	if kind == contract.TriggerClick {
		if raw.Button < 1 || raw.Button > 8 {
			raw.Button = 1
		}
		ev.Button = raw.Button
	} else {
		ev.KeyCategory = knownCategory(raw.KeyCategory)
		ev.Focus = raw.Focus
	}
	if raw.Element != nil {
		ev.Element = &contract.Element{
			Tag: raw.Element.Tag, Role: raw.Element.Role, Type: raw.Element.Type, Name: raw.Element.Name, Rect: raw.Element.Rect,
		}
	}
	if raw.Box != nil && raw.Box.Width > 0 && raw.Box.Height > 0 && raw.Box.DPR > 0 {
		ev.CSSBox = &capture.CSSBox{
			Left: raw.Box.Left, Top: raw.Box.Top, Width: raw.Box.Width, Height: raw.Box.Height,
			OriginX: raw.Box.OriginX, OriginY: raw.Box.OriginY, DPR: raw.Box.DPR,
		}
	}
	return ev, true
}

func knownCategory(s string) string {
	switch s {
	case contract.KeyLetter, contract.KeyDigit, contract.KeyEnter, contract.KeyModifier,
		contract.KeySpace, contract.KeyTab, contract.KeyEscape, contract.KeyBackspace,
		contract.KeyFunction, contract.KeyNavigation, contract.KeyPunctuation, contract.KeyOther:
		return s
	default:
		return contract.KeyOther
	}
}

func stripUserinfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.User = nil
	return u.String()
}
