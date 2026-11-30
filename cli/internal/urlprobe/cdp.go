package urlprobe

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"
)

type target struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

type pageState struct {
	Focus   bool `json:"focus"`
	Visible bool `json:"visible"`
}

func (p *Probe) query(ctx context.Context, base string) (string, string, bool) {
	if _, ok := loopbackBase(base); !ok {
		return "", "", false
	}
	pages, err := p.listPages(ctx, base)
	if err != nil || len(pages) == 0 {
		return "", "", false
	}
	if len(pages) == 1 {
		u := stripUserinfo(pages[0].URL)
		if u == "" {
			return "", "", false
		}
		return u, pages[0].Title, true
	}
	var visible *target
	for i := range pages {
		if ctx.Err() != nil {
			return "", "", false
		}
		state, ok := p.evalState(ctx, pages[i].WebSocketDebuggerURL)
		if !ok {
			continue
		}
		if state.Focus {
			u := stripUserinfo(pages[i].URL)
			if u == "" {
				return "", "", false
			}
			return u, pages[i].Title, true
		}
		if state.Visible && visible == nil {
			pg := pages[i]
			visible = &pg
		}
	}
	if visible != nil {
		u := stripUserinfo(visible.URL)
		if u != "" {
			return u, visible.Title, true
		}
	}
	return "", "", false
}

func (p *Probe) listPages(ctx context.Context, base string) ([]target, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/json", nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errStatus
	}
	var all []target
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, err
	}
	var pages []target
	for _, t := range all {
		if t.Type != "page" || !pageURL(t.URL) {
			continue
		}
		pages = append(pages, t)
	}
	return pages, nil
}

func pageURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "chrome-extension", "devtools", "chrome", "chrome-untrusted":
		return false
	default:
		return true
	}
}

func (p *Probe) evalState(ctx context.Context, wsURL string) (pageState, bool) {
	if _, ok := loopbackWS(wsURL); !ok {
		return pageState{}, false
	}
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return pageState{}, false
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	payload, err := json.Marshal(map[string]any{
		"id":     1,
		"method": "Runtime.evaluate",
		"params": map[string]any{
			"expression":    "({focus:document.hasFocus(),visible:document.visibilityState==='visible'})",
			"returnByValue": true,
		},
	})
	if err != nil {
		return pageState{}, false
	}
	if err := conn.Write(ctx, websocket.MessageText, payload); err != nil {
		return pageState{}, false
	}
	for {
		if ctx.Err() != nil {
			return pageState{}, false
		}
		_, data, err := conn.Read(ctx)
		if err != nil {
			return pageState{}, false
		}
		var msg struct {
			ID     int `json:"id"`
			Result struct {
				Result struct {
					Value json.RawMessage `json:"value"`
				} `json:"result"`
			} `json:"result"`
		}
		if err := json.Unmarshal(data, &msg); err != nil || msg.ID != 1 {
			continue
		}
		var state pageState
		if err := json.Unmarshal(msg.Result.Result.Value, &state); err != nil {
			return pageState{}, false
		}
		return state, true
	}
}

func loopbackWS(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return "", false
	}
	return raw, true
}

func stripUserinfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.User = nil
	return u.String()
}

var errStatus = errString("devtools list status")

type errString string

func (e errString) Error() string { return string(e) }
