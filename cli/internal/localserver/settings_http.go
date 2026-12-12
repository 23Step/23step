package localserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"strings"

	"github.com/23Step/23step/cli/pkg/viewer"
)

type localSettingsPageData struct {
	Header            template.HTML
	NotifyBackground  bool
	LiveOverlayCard   template.HTML
	BaseURL           string
	MCPEndpoint       string
	OTLPEndpoint      string
	DataDir           string
	RedactPII         bool
	RetainLabel       string
	MaxDiskLabel      string
	Version           string
}

const localDesktopOverlayHTML = template.HTML(`<div class="overlay-setting-row">
    <div class="overlay-setting-info">
      <span class="overlay-setting-title">23step Overlay desktop app (Electron · macOS &amp; Linux)</span>
      <span class="overlay-setting-desc">Pin this live dock above your IDE, terminal, and full-screen spaces without keeping a browser tab open. Install via Homebrew (<code>brew install --cask 23step/tap/23step-overlay</code>) or APT/RPM (<a href="https://open.23step.com" target="_blank" rel="noopener">open.23step.com</a>) and point it at your local server.</span>
    </div>
  </div>`)

var localSettingsPageTmpl = template.Must(template.New("local_settings").Parse(
	strings.Replace(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Settings — 23step Local</title>
<link rel="icon" href="/favicon.ico">
__LOCAL_HEAD__
</head>
<body>
{{.Header}}
<main class="wrap stack">
<div class="page-head">
  <div>
    <h1>Settings</h1>
    <p class="muted">Configure the local Live Agent widget, notification alerts, and overlay tuning on this machine.</p>
  </div>
</div>

{{.LiveOverlayCard}}

<section class="card" id="local-server-mcp">
  <h2>Local Server &amp; MCP</h2>
  <p class="muted">All runs, thoughts, screenshots, and preferences are stored locally on this machine with zero cloud dependencies.</p>
  <div class="overlay-setting-row">
    <div class="overlay-setting-info">
      <span class="overlay-setting-title">Local MCP context sharing</span>
      <span class="overlay-setting-desc">Streamable HTTP endpoint: <code>{{.MCPEndpoint}}</code> · Wire all harnesses: <code>23step mcp install --global --local all</code></span>
    </div>
  </div>
  <div class="overlay-divider"></div>
  <div class="overlay-setting-row">
    <div class="overlay-setting-info">
      <span class="overlay-setting-title">OTLP ingest endpoint</span>
      <span class="overlay-setting-desc"><code>{{.OTLPEndpoint}}</code></span>
    </div>
  </div>
  <div class="overlay-divider"></div>
  <div class="overlay-setting-row">
    <div class="overlay-setting-info">
      <span class="overlay-setting-title">Storage &amp; privacy</span>
      <span class="overlay-setting-desc">Data dir: <code>{{.DataDir}}</code> · PII redaction: <strong>{{if .RedactPII}}enabled{{else}}disabled{{end}}</strong> · Retention: <code>{{.RetainLabel}}</code> · Max disk: <code>{{.MaxDiskLabel}}</code> · Version: <code>{{.Version}}</code></span>
    </div>
  </div>
</section>
</main>
</body>
</html>`, "__LOCAL_HEAD__", localHeadLinks, 1)))

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	prefs := s.loadLocalLivePrefs(r.Context())
	uiPrefsJSON := ""
	if len(prefs) > 0 {
		if b, err := json.Marshal(prefs); err == nil {
			uiPrefsJSON = string(b)
		}
	}
	notifyBg := s.loadLocalNotifyBackground(r.Context())
	base := s.baseURL(r)

	retainLabel := "unlimited"
	if s.cfg.Retain > 0 {
		retainLabel = s.cfg.Retain.String()
	}
	maxDiskLabel := "unlimited"
	if s.cfg.MaxDiskBytes > 0 {
		maxDiskLabel = formatByteLimit(s.cfg.MaxDiskBytes)
	}

	bgChecked := ""
	if notifyBg {
		bgChecked = " checked"
	}
	localNotifSourcesHTML := template.HTML(`<form method="POST" action="/app/settings" id="live-notif-form" data-notif-endpoint="/app/live/preferences" class="stack-sm">
          <input type="hidden" name="action" value="notifications">
          <div class="overlay-setting-row">
            <div class="overlay-setting-info">
              <span class="overlay-setting-title">Background agent notifications <span id="live-notif-status" class="muted" style="font-size:0.74rem;font-weight:500;margin-left:4px"></span></span>
              <span class="overlay-setting-desc">Blink, pop up start/done previews, and show rail dots for subagents, background commands, and schedules. Always listed in the Background tab.</span>
            </div>
            <label class="overlay-switch">
              <input id="pref-notify-background" type="checkbox" name="notify_background" value="1"` + bgChecked + ` aria-label="Background agent notifications">
              <span class="overlay-switch-track"></span>
            </label>
          </div>
          <noscript><p class="row"><button type="submit" class="ghost btn-xs">Save notification settings</button></p></noscript>
        </form>`)

	data := localSettingsPageData{
		Header:           s.localPageHeader(r.Context(), "settings"),
		NotifyBackground: notifyBg,
		LiveOverlayCard: viewer.RenderLiveOverlaySettingsCard(viewer.LiveOverlaySettingsOptions{
			UIPrefsJSON:             uiPrefsJSON,
			Endpoint:                "/app/live/preferences",
			DesktopAppHTML:          localDesktopOverlayHTML,
			NotificationSourcesHTML: localNotifSourcesHTML,
			IncludePluginsNote:      false,
		}),
		BaseURL:      base,
		MCPEndpoint:  base + "/mcp",
		OTLPEndpoint: base + "/v1/traces",
		DataDir:      s.store.Root(),
		RedactPII:    s.cfg.RedactPII,
		RetainLabel:  retainLabel,
		MaxDiskLabel: maxDiskLabel,
		Version:      firstNonEmpty(s.cfg.Version, "dev"),
	}

	var buf bytes.Buffer
	if err := localSettingsPageTmpl.Execute(&buf, data); err != nil {
		http.Error(w, "render settings: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handlePostSettings(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		var body struct {
			Action                  string          `json:"action"`
			NotifyBackground        *bool           `json:"notify_background"`
			ShowProgressBar         *bool           `json:"show_progress_bar"`
			AskIn23step             *bool           `json:"ask_in_23step"`
			CommitReady             *bool           `json:"commit_ready"`
			AutoLaunchCommitActions *bool           `json:"auto_launch_commit_actions"`
			UIPrefs                 json.RawMessage `json:"ui_prefs"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		switch body.Action {
		case "notifications":
			if body.NotifyBackground != nil {
				if err := s.saveLocalNotifyBackground(r.Context(), *body.NotifyBackground); err != nil {
					writeJSONErr(w, http.StatusInternalServerError, err.Error())
					return
				}
				s.hub.notifyReason("settings_changed")
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"notify_background": s.loadLocalNotifyBackground(r.Context()),
			})
			return
		case "ui_prefs", "":
			var patch map[string]any
			trimmed := strings.TrimSpace(string(body.UIPrefs))
			if trimmed != "" && trimmed != "null" {
				if err := json.Unmarshal(body.UIPrefs, &patch); err != nil {
					writeJSONErr(w, http.StatusBadRequest, "invalid ui_prefs json")
					return
				}
			}
			merged, err := s.saveLocalUIPrefsPatch(r.Context(), patch, body.ShowProgressBar, body.AskIn23step, body.CommitReady, body.AutoLaunchCommitActions)
			if err != nil {
				writeJSONErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			if body.NotifyBackground != nil {
				if err := s.saveLocalNotifyBackground(r.Context(), *body.NotifyBackground); err != nil {
					writeJSONErr(w, http.StatusInternalServerError, err.Error())
					return
				}
			}
			s.hub.notifyReason("settings_changed")
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"notify_background": s.loadLocalNotifyBackground(r.Context()),
				"ui_prefs":          merged,
			})
			return
		default:
			writeJSONErr(w, http.StatusBadRequest, "unsupported action")
			return
		}
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if r.PostForm.Get("action") == "notifications" {
		nb := r.PostForm.Get("notify_background") == "1"
		if err := s.saveLocalNotifyBackground(r.Context(), nb); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.hub.notifyReason("settings_changed")
	}
	http.Redirect(w, r, "/app/settings", http.StatusSeeOther)
}

func formatByteLimit(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(gb))
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
