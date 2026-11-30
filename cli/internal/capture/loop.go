// Package capture debounces input events into screenshot triggers.
package capture

import (
	"sync"
	"time"

	"github.com/23Step/23step-client/cli/internal/contract"
)

// Event is one observed press. KeyCategory is a class, never the key.
type Event struct {
	Kind        string
	Button      int
	KeyCategory string
	X           int
	Y           int
	At          time.Time
	// URL, Title, Element, and DOMSnapshot are set by the browser listener.
	// They are empty for an X event.
	URL         string
	Title       string
	Element     *contract.Element
	DOMSnapshot string
	// Screen is set for a CDP point. X and Y are device pixels from the
	// primary output, not RandR root coordinates.
	Screen bool
	// Focus is set when a CDP key used the focused element's centre
	// rather than the pointer.
	Focus bool
	// VX, VY, VW, and VH are the CSS viewport point and size for CDP
	// Page.captureScreenshot frames.
	VX int
	VY int
	VW int
	VH int
	// SessionID is the flattened CDP session that produced the event.
	SessionID string
	// Headless is set when the browser has no X11 window so screenshots
	// must be captured over CDP instead of X11.
	Headless bool
	// CSSBox is the element box in viewport CSS pixels plus the same
	// screen origin click points use. Nil for an X11-only event.
	CSSBox *CSSBox
}

// CSSBox is an element rectangle in CSS pixels. OriginX and OriginY are the
// viewport origin in screen CSS pixels (screenX/screenY plus chrome).
type CSSBox struct {
	Left, Top, Width, Height float64
	OriginX, OriginY, DPR    float64
}

// Gate keeps one of two events of the same kind that arrive within Window.
// A real X press and the matching DOM event become a single frame.
type Gate struct {
	Window time.Duration
	mu     sync.Mutex
	last   map[string]time.Time
}

// Allow reports whether ev should be captured.
func (g *Gate) Allow(ev Event) bool {
	if g == nil {
		return true
	}
	window := g.Window
	if window <= 0 {
		window = 50 * time.Millisecond
	}
	at := ev.At
	if at.IsZero() {
		at = time.Now()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.last == nil {
		g.last = map[string]time.Time{}
	}
	if prev, ok := g.last[ev.Kind]; ok && at.Sub(prev) < window && prev.Sub(at) < window {
		return false
	}
	g.last[ev.Kind] = at
	return true
}

// Run reads events until in is closed, then returns.
//
// Clicks are delivered immediately. Keys in a burst become one "key" trigger
// per debounce window, measured from the first key of that window. When settle
// is positive, a "timer" trigger follows each click or key frame.
func Run(in <-chan Event, debounce, settle time.Duration, take func(kind string, ev Event)) {
	RunFlush(in, nil, debounce, settle, take)
}

// RunFlush is Run plus a flush channel. Sending a done channel flushes a
// pending key and settle into take, then closes done. The settle timer is
// cancelled so it cannot open a later run.
func RunFlush(in <-chan Event, flush <-chan chan struct{}, debounce, settle time.Duration, take func(kind string, ev Event)) {
	if debounce < time.Millisecond {
		debounce = time.Millisecond
	}
	var (
		keyArmed      bool
		settlePending bool
		keyGen        int
		settleGen     int
		keyTimer      *time.Timer
		settleTimer   *time.Timer
		lastKey       Event
		lastPos       Event
	)
	keyC := make(chan int, 1)
	settleC := make(chan int, 1)

	armSettle := func() {
		if settle <= 0 {
			return
		}
		settlePending = true
		settleGen++
		gen := settleGen
		if settleTimer != nil {
			settleTimer.Stop()
		}
		settleTimer = time.AfterFunc(settle, func() {
			select {
			case settleC <- gen:
			default:
			}
		})
	}

	flushKey := func() {
		if keyTimer != nil {
			keyTimer.Stop()
		}
		if !keyArmed {
			return
		}
		keyArmed = false
		take("key", lastKey)
		armSettle()
	}

	// flushNow emits a pending key and a pending settle immediately and
	// cancels their timers. A key that had not yet armed its settle is
	// followed by that settle so it is not left for a later run.
	flushNow := func() {
		pendingKey := keyArmed
		pendingSettle := settlePending
		if keyTimer != nil {
			keyTimer.Stop()
		}
		if settleTimer != nil {
			settleTimer.Stop()
			settleGen++
		}
		keyArmed = false
		settlePending = false
		if pendingKey {
			take("key", lastKey)
		}
		if pendingSettle || (pendingKey && settle > 0) {
			ev := lastPos
			if pendingKey {
				ev = lastKey
			}
			ev.Kind = "timer"
			ev.Button = 0
			ev.KeyCategory = ""
			ev.At = time.Now()
			take("timer", ev)
		}
	}

	handle := func(ev Event) {
		switch ev.Kind {
		case "click":
			lastPos = ev
			take("click", ev)
			armSettle()
		case "key":
			lastKey = ev
			lastPos = ev
			if !keyArmed {
				keyArmed = true
				keyGen++
				gen := keyGen
				if keyTimer != nil {
					keyTimer.Stop()
				}
				keyTimer = time.AfterFunc(debounce, func() {
					select {
					case keyC <- gen:
					default:
					}
				})
			}
		case contract.TriggerTimer:
			flushKey()
			if settleTimer != nil {
				settleTimer.Stop()
				settleGen++
			}
			settlePending = false
			take(contract.TriggerTimer, ev)
		}
	}

	for {
		select {
		case ev, ok := <-in:
			if !ok {
				flushNow()
				return
			}
			handle(ev)
		case done, ok := <-flush:
			if !ok {
				return
			}
			flushNow()
			close(done)
		case gen := <-keyC:
			if !keyArmed || gen != keyGen {
				continue
			}
			keyArmed = false
			take("key", lastKey)
			armSettle()
		case gen := <-settleC:
			if gen != settleGen || settle <= 0 {
				continue
			}
			settlePending = false
			ev := lastPos
			ev.Kind = "timer"
			ev.Button = 0
			ev.KeyCategory = ""
			ev.At = time.Now()
			take("timer", ev)
		}
	}
}
