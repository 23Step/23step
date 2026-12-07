package api

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

type viewData struct {
	contract.Manifest
	Items  []viewItem
	Header template.HTML
}

type viewItem struct {
	contract.StoredFrame
	GapBefore   bool
	ShowMarker  bool
	MarkerStyle template.CSS
}

var viewTmpl = template.Must(template.New("view").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html>
<html lang="en">
<head>
__SMARTLOOK__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
<title>23step {{.RunID}}</title>
__APP_HEAD__
<style>.view-head { margin-bottom: 18px; } .view-head h1 { overflow-wrap: anywhere; } .view-head p { margin: 6px 0 0; color: var(--mute); font-size: 0.875rem; overflow-wrap: anywhere; } .view-item { padding: 14px; border-radius: 14px; background: var(--paper); border: 1px solid var(--line-soft); min-width: 0; } .view-item + .view-item { margin-top: 14px; } .shot { position: relative; display: block; max-width: 100%; width: fit-content; border-radius: 10px; overflow: hidden; border: 1px solid var(--line); } .shot img { display: block; max-width: 100%; height: auto; background: #000; } .shot .mark { position: absolute; width: 18px; height: 18px; border: 2px solid #f87171; border-radius: 50%; transform: translate(-50%, -50%); box-shadow: 0 0 0 2px #fff; pointer-events: none; } .meta { margin: 10px 0 0; padding: 10px 12px; border-radius: 8px; background: var(--surface); border: 1px solid var(--line); color: var(--mute); font: 0.8rem/1.5 var(--mono); white-space: pre-wrap; overflow-wrap: anywhere; overflow-x: auto; } .gap { color: var(--mark); font: 600 0.8125rem/1.4 var(--mono); margin: 14px 0 8px; } @media (max-width: 640px) { .view-item { padding: 11px; border-radius: 12px; } .meta { font-size: 0.75rem; padding: 8px 10px; } }</style>
</head>
<body>
{{.Header}}
<main class="wrap">
<div class="card view-head">
<p>Sign in required. This run is visible only to its organization.</p>
<h1>{{.RunID}}</h1>
<p>{{.ScreenW}}×{{.ScreenH}} scale {{.Scale}} · {{.FrameCount}} frames · {{if .Finalized}}finalized{{else}}live{{end}}{{if .RunName}} · {{.RunName}}{{end}}{{if .Hostname}} · {{.Hostname}}{{end}}</p>
</div>
{{range .Items}}
  {{if .GapBefore}}<p class="gap">Missing sequence numbers before seq {{.Seq}}.</p>{{end}}
  <section class="view-item">
    <div class="shot">
      <img src="/runs/{{$.RunID}}/thumb/{{.Seq}}" data-thumb-src="/runs/{{$.RunID}}/thumb/{{.Seq}}" data-full-src="/runs/{{$.RunID}}/frames/{{.Seq}}"{{if and (gt $.ScreenW 0) (gt $.ScreenH 0)}} width="{{$.ScreenW}}" height="{{$.ScreenH}}"{{end}} loading="lazy" decoding="async" alt="frame {{.Seq}}">
      {{if .ShowMarker}}<span class="mark" style="{{.MarkerStyle}}"></span>{{end}}
    </div>
    <p class="meta">seq {{.Seq}}  {{.Trigger}}  <time class="localtime" datetime="{{.Ts}}">{{.Ts}}</time>
x {{.X}}  y {{.Y}}{{if .Button}}  button {{.Button}}{{end}}{{if .KeyCategory}}  key {{.KeyCategory}}{{end}}{{if .Hostname}}  host {{.Hostname}}{{end}}{{if .URL}}
url {{.URL}}{{end}}
{{.WindowTitle}}
{{.App}}</p>
  </section>
{{end}}
{{if not .Finalized}}
<script>
(function () {
  var key = "23step:{{.RunID}}";
  var count = {{.FrameCount}};
  var now = Date.now();
  var state = {};
  try { state = JSON.parse(sessionStorage.getItem(key) || "{}"); } catch (e) { state = {}; }
  if (state.count !== count || !state.changed) {
    state = {count: count, changed: now};
    sessionStorage.setItem(key, JSON.stringify(state));
  }
  if (now - state.changed > 60000) return;
  function scheduleActiveReload() {
    setTimeout(function () {
      if (document.visibilityState === "hidden") {
        document.addEventListener("visibilitychange", function onVis() {
          if (document.visibilityState !== "hidden") {
            document.removeEventListener("visibilitychange", onVis);
            location.reload();
          }
        });
        return;
      }
      location.reload();
    }, 2000);
  }
  scheduleActiveReload();
})();
</script>
{{end}}
` + stepsPreviewScript + `
</main>
</body>
</html>
`, "__APP_HEAD__", appHeadLinks, 1))))

func (s *Server) view(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.Header.Get("Authorization") == "" && browserHTML(r) {
		p := s.caller(r)
		if p.OrgID == "" || (!p.Session && !p.Has(tenant.ScopeUI)) {
			if s.beginBrowserLogin(w, r, "/app/dashboard") {
				return
			}
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		readP := p
		if !readP.Session && !readP.Has(tenant.ScopeRead) {
			cp := make(map[string]bool, len(p.Scopes)+1)
			for k, v := range p.Scopes {
				cp[k] = v
			}
			cp[tenant.ScopeRead] = true
			readP.Scopes = cp
		}
		run, err := s.accounts.GetRun(r.Context(), readP, id)
		if err != nil {
			if errors.Is(err, tenant.ErrNotFound) {
				http.NotFound(w, r)
				return
			}
			s.failPage(w, r, err)
			return
		}
		shareID := run.ShareID
		if !contract.ValidShareID(shareID) {
			defaultVis := run.Visibility
			if !contract.ValidVisibility(defaultVis) {
				defaultVis = s.defaultVisibility(r.Context(), p.OrgID)
			}
			share, serr := s.ensureShare(r.Context(), id, p.Email, defaultVis)
			if serr != nil {
				s.failPage(w, r, serr)
				return
			}
			vis := share.Visibility
			if vis == "" {
				vis = contract.VisPrivate
			}
			if berr := s.accounts.BindShare(r.Context(), p, id, share.ShareID, vis); berr != nil {
				s.failPage(w, r, berr)
				return
			}
			shareID = share.ShareID
		}
		dest := s.stepURL(r, shareID)
		if qs := forwardStepViewerQuery(r); qs != "" {
			dest += "?" + qs
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)
		return
	}
	if !s.runVisible(r, id) {
		if s.caller(r).OrgID == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		http.NotFound(w, r)
		return
	}
	if !contract.ValidRunID(id) {
		http.NotFound(w, r)
		return
	}
	man, err := s.manifest(r.Context(), id)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	data := viewData{Manifest: man, Header: s.pageHeader(r, "")}
	prev := 0
	for _, f := range man.Frames {
		item := viewItem{StoredFrame: f, GapBefore: f.Seq != prev+1}
		mw, mh := man.ScreenW, man.ScreenH
		if f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 {
			mw, mh = f.Monitor.W, f.Monitor.H
		}
		if f.Trigger == contract.TriggerClick && mw > 0 && mh > 0 {
			item.ShowMarker = true
			item.MarkerStyle = template.CSS(markerStyle(f.X, f.Y, mw, mh))
		}
		data.Items = append(data.Items, item)
		prev = f.Seq
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", viewCSP())
	compressHTML(w)
	if err := viewTmpl.Execute(w, data); err != nil {
		s.fail(w, err)
	}
}

func markerStyle(x, y, w, h int) string {
	x, y, _ = x11Clamp(x, y, w, h)
	left := 100 * float64(x) / float64(w)
	top := 100 * float64(y) / float64(h)
	if left < 0 {
		left = 0
	}
	if top < 0 {
		top = 0
	}
	if left > 100 {
		left = 100
	}
	if top > 100 {
		top = 100
	}
	return fmt.Sprintf("left:%.4f%%;top:%.4f%%", left, top)
}

func x11Clamp(x, y, w, h int) (int, int, bool) {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	off := x < 0 || y < 0 || x >= w || y >= h
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	if x >= w {
		x = w - 1
	}
	if y >= h {
		y = h - 1
	}
	return x, y, off
}
