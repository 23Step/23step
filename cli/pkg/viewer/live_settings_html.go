package viewer

import (
	"bytes"
	"html/template"
)

// LiveOverlaySettingsOptions parameterizes the shared Live Agent Overlay & UI
// Tuning card rendered on both local `23step serve` and 23step Cloud `/app/settings`.
type LiveOverlaySettingsOptions struct {
	UIPrefsJSON             string        // serialized JSON UI preferences hydrated from server storage
	CSRF                    string        // optional CSRF token (Cloud POST /app/settings)
	Endpoint                string        // optional override endpoint (e.g. "/app/live/preferences" on local)
	DesktopAppHTML          template.HTML // optional desktop overlay install/download block rendered at top of card
	NotificationSourcesHTML template.HTML // optional server-backed notification sources form rendered inside the Notifications tab
	IncludePluginsNote      bool          // mention plugin runs alongside agent runs in start/completion copy
}

var liveOverlaySettingsTmpl = template.Must(template.New("live_overlay_settings").Parse(`<section class="card overlay-tuning-card" id="live-overlay-settings" data-server-ui-prefs="{{.UIPrefsJSON}}"{{if .CSRF}} data-ui-csrf="{{.CSRF}}"{{end}}{{if .Endpoint}} data-ui-endpoint="{{.Endpoint}}"{{end}}>
  <div class="subgroup-head">
    <h2>Live Agent Overlay &amp; UI Tuning</h2>
    <div class="row">
      <span id="ui-prefs-status" class="muted" style="font-size:0.78rem"></span>
      <button type="button" class="ghost btn-xs" id="btn-reset-blink">Reset defaults</button>
    </div>
  </div>
  <p class="muted">Tune the floating right-edge live agent dock, card width, popup durations, stage blur glow, and status flashes across 23step web pages.</p>
{{if .DesktopAppHTML}}
  {{.DesktopAppHTML}}
  <div class="overlay-divider"></div>
{{end}}
  <div class="overlay-settings-tabs" role="tablist" aria-label="Overlay settings sections">
    <button type="button" class="overlay-settings-tab is-active" role="tab" id="overlay-tab-display" aria-selected="true" aria-controls="overlay-panel-display" data-overlay-tab="display">Display</button>
    <button type="button" class="overlay-settings-tab" role="tab" id="overlay-tab-agents" aria-selected="false" aria-controls="overlay-panel-agents" data-overlay-tab="agents">Agents</button>
    <button type="button" class="overlay-settings-tab" role="tab" id="overlay-tab-notifications" aria-selected="false" aria-controls="overlay-panel-notifications" data-overlay-tab="notifications">Notifications</button>
    <button type="button" class="overlay-settings-tab" role="tab" id="overlay-tab-animations" aria-selected="false" aria-controls="overlay-panel-animations" data-overlay-tab="animations">Animations</button>
  </div>

  <!-- Tab 1: Display & Layout -->
  <div class="overlay-settings-panel" id="overlay-panel-display" role="tabpanel" aria-labelledby="overlay-tab-display" data-overlay-panel="display">
    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Show live agent overlay in web UI</span>
        <span class="overlay-setting-desc">Display the floating right-edge dock across 23step pages. Active step pages still update in real time when turned off. <span id="web-overlay-status" class="muted"></span></span>
      </div>
      <label class="overlay-switch">
        <input id="web-overlay-toggle" type="checkbox" checked aria-label="Show live agent overlay in web UI">
        <span class="overlay-switch-track"></span>
      </label>
    </div>

    <div class="overlay-divider"></div>

    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Show logo on overlay</span>
        <span class="overlay-setting-desc">Display the stepping-stairs mark on the right-edge rail and Live Agents header.</span>
      </div>
      <label class="overlay-switch">
        <input id="pref-show-logo" type="checkbox" checked aria-label="Show logo on overlay">
        <span class="overlay-switch-track"></span>
      </label>
    </div>

    <div class="overlay-divider"></div>

    <div class="overlay-slider-row">
      <div class="overlay-slider-head">
        <label class="overlay-slider-label" for="pref-panel-width">Expanded view &amp; card width</label>
        <span class="overlay-slider-val" id="val-panel-width">400px</span>
      </div>
      <input id="pref-panel-width" type="range" min="320" max="640" step="8" value="400">
      <span class="overlay-setting-desc">Applies to the expanded drawer, completed state cards, screenshot cards, and hover cards for longer session titles. You can also drag the left edge of the expanded view.</span>
    </div>

    <div class="overlay-divider"></div>

    <div class="overlay-setting-row overlay-setting-row-wrap">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Widget position &amp; orientation</span>
        <span class="overlay-setting-desc">Drag the widget handle up/down along an edge or drag across the viewport to dock on any edge.</span>
      </div>
      <div class="overlay-edge-picker-wrap">
        <div class="overlay-edge-picker" role="group" aria-label="Dock orientation">
          <button type="button" class="overlay-edge-btn is-active" data-dock-edge-btn="right" aria-pressed="true">Right</button>
          <button type="button" class="overlay-edge-btn" data-dock-edge-btn="left" aria-pressed="false">Left</button>
          <button type="button" class="overlay-edge-btn" data-dock-edge-btn="top" aria-pressed="false">Top</button>
          <button type="button" class="overlay-edge-btn" data-dock-edge-btn="bottom" aria-pressed="false">Bottom</button>
        </div>
        <button type="button" class="ghost btn-xs" id="btn-reset-dock-pos" title="Reset to right edge, centered">Reset</button>
      </div>
    </div>

    <div class="overlay-divider"></div>

    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Lock widget position</span>
        <span class="overlay-setting-desc">Prevent dragging the widget up/down or moving it to another edge.</span>
      </div>
      <label class="overlay-switch">
        <input id="pref-dock-locked" type="checkbox" aria-label="Lock widget position">
        <span class="overlay-switch-track"></span>
      </label>
    </div>

    <div class="overlay-divider"></div>

    <div class="overlay-setting-row overlay-setting-row-wrap">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">This machine (Open in Harness links)</span>
        <span class="overlay-setting-desc">Limit local IDE/CLI deep links in this browser to runs on this machine. Runs on your other machines fall back to copying the CLI resume command. Stored only in this browser. <span id="local-hostname-status" class="muted"></span></span>
      </div>
      <div class="overlay-host-control">
        <input id="pref-local-hostname" type="text" list="pref-local-hostname-list" placeholder="All your machines" autocomplete="off" spellcheck="false" aria-label="This machine hostname for Open in Harness links">
        <datalist id="pref-local-hostname-list"></datalist>
        <button type="button" class="ghost btn-xs" id="pref-local-hostname-clear" hidden>Clear</button>
      </div>
    </div>
  </div>

  <!-- Tab 2: Agents (Opt-in Coding Agent Hooks, MCP Prompts & Commit Actions) -->
  <div class="overlay-settings-panel" id="overlay-panel-agents" role="tabpanel" aria-labelledby="overlay-tab-agents" data-overlay-panel="agents" hidden>
    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Use accurate progress bar</span>
        <span class="overlay-setting-desc">Use agent-provided progress estimates (plan checklists and scope tags) instead of a rough estimate based on steps, time, and run history. Off by default because agent estimates use extra tokens and can slow down turns.</span>
      </div>
      <label class="overlay-switch">
        <input id="pref-show-progress" type="checkbox" aria-label="Use accurate progress bar">
        <span class="overlay-switch-track"></span>
      </label>
    </div>

    <div class="overlay-divider"></div>

    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Answer agent questions in 23step UI (opt-in)</span>
        <span class="overlay-setting-desc">Off by default. Exposes the <code>ask_user_in_23step</code> MCP tool so agents present clickable choices in the 23step Web UI and Desktop Overlay first, and automatically fall back to your coding harness if you dismiss the card or it times out. Requires 23step MCP (<code>23step mcp install --ask-in-23step</code>).</span>
      </div>
      <label class="overlay-switch">
        <input id="pref-ask-in-23step" type="checkbox" aria-label="Answer agent questions in 23step UI">
        <span class="overlay-switch-track"></span>
      </label>
    </div>

    <div class="overlay-slider-row" data-ask-in-23step-dependent>
      <div class="overlay-slider-head">
        <label class="overlay-slider-label" for="pref-ask-in-23step-timeout">Fall back to harness after</label>
        <span class="overlay-slider-val" id="val-ask-in-23step-timeout">60s</span>
      </div>
      <input id="pref-ask-in-23step-timeout" type="range" min="15" max="240" step="15" value="60">
      <span class="overlay-setting-desc">If you dismiss the question or do not answer in 23step within this time, the card closes and the agent re-asks directly in your coding harness.</span>
    </div>

    <div class="overlay-divider"></div>

    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Report ready-to-merge commits (opt-in)</span>
        <span class="overlay-setting-desc">Off by default. Instructs coding agents to emit <code>[commit-ready]</code> when they finish a clean local commit ready to push, open a PR, or merge, revealing the commit actions menu on Sessions, Runs, Replay, and the Live Widget.</span>
      </div>
      <label class="overlay-switch">
        <input id="pref-commit-ready" type="checkbox" aria-label="Report ready-to-merge commits">
        <span class="overlay-switch-track"></span>
      </label>
    </div>

    <div class="overlay-divider"></div>

    <div class="overlay-setting-row">
      <div class="overlay-setting-info">
        <span class="overlay-setting-title">Auto-launch commit actions without opening Launch UI</span>
        <span class="overlay-setting-desc">Off by default. When checked, clicking <strong>Push commit</strong>, <strong>Create PR</strong>, or <strong>Push and Merge</strong> immediately queues and launches the agent session instead of opening <code>/app/launch</code> first. Also controllable from the checkbox inside the Commit Ready menu.</span>
      </div>
      <label class="overlay-switch">
        <input id="pref-auto-launch-commit-actions" type="checkbox" aria-label="Auto-launch commit actions without opening Launch UI">
        <span class="overlay-switch-track"></span>
      </label>
    </div>
  </div>

  <!-- Tab 3: Notifications (Presets, Events, Sources & Pop-up Timing) -->
  <div class="overlay-settings-panel" id="overlay-panel-notifications" role="tabpanel" aria-labelledby="overlay-tab-notifications" data-overlay-panel="notifications" hidden>
    <div class="overlay-preset-box">
      <div class="overlay-preset-head">
        <span class="overlay-preset-label">Quick notification presets</span>
        <span class="overlay-preset-summary" id="notif-preset-summary">Default</span>
      </div>
      <div class="overlay-preset-chips" role="group" aria-label="Notification event presets">
        <button type="button" class="overlay-preset-chip" data-notif-preset="all">All</button>
        <button type="button" class="overlay-preset-chip" data-notif-preset="question_shot">Questions &amp; Screenshots</button>
        <button type="button" class="overlay-preset-chip" data-notif-preset="quiet">Quiet</button>
      </div>
    </div>

    <div class="overlay-tuning-grid">
      <div class="overlay-tuning-col">
        <h3 class="overlay-subhead">Events &amp; pop-ups</h3>
        <p class="overlay-setting-desc" style="margin-top:-6px">Toggle preview pop-up cards for each event. Dot blinks stay configurable in Animations.</p>

        <div class="overlay-notif-matrix" id="notif-events-matrix">
          <div class="overlay-notif-matrix-head" aria-hidden="true">
            <span>Event</span>
            <span class="overlay-notif-matrix-col">Pop-up</span>
          </div>

          <div class="overlay-notif-matrix-row">
            <div class="overlay-setting-info">
              <span class="overlay-setting-title overlay-notif-title-row"><span class="overlay-notif-dot is-start" aria-hidden="true"></span>Run started <span class="overlay-notif-mode-badge is-partial" id="mode-notify-start">Blinks only</span></span>
              <span class="overlay-setting-desc">When an agent{{if .IncludePluginsNote}} or plugin{{end}} run starts.</span>
            </div>
            <div class="overlay-notif-matrix-cell" data-popup-dependent>
              <label class="overlay-switch" title="Run started preview pop-up card">
                <input id="pref-start-popups" type="checkbox" aria-label="Run started preview popups">
                <span class="overlay-switch-track"></span>
              </label>
            </div>
          </div>

          <div class="overlay-notif-matrix-row">
            <div class="overlay-setting-info">
              <span class="overlay-setting-title overlay-notif-title-row"><span class="overlay-notif-dot is-question" aria-hidden="true"></span>Ask a question <span class="overlay-notif-mode-badge" id="mode-notify-question">Popups &amp; blinks</span></span>
              <span class="overlay-setting-desc">&ldquo;Answer &rarr;&rdquo; alert while an agent waits for your input.</span>
            </div>
            <div class="overlay-notif-matrix-cell" data-popup-dependent>
              <label class="overlay-switch" title="Ask a question preview pop-up card">
                <input id="pref-question-popups" type="checkbox" checked aria-label="Ask a question preview popups">
                <span class="overlay-switch-track"></span>
              </label>
            </div>
          </div>

          <div class="overlay-notif-matrix-row">
            <div class="overlay-setting-info">
              <span class="overlay-setting-title overlay-notif-title-row"><span class="overlay-notif-dot is-done" aria-hidden="true"></span>Completed <span class="overlay-notif-mode-badge is-partial" id="mode-notify-done">Blinks only</span></span>
              <span class="overlay-setting-desc">When an agent{{if .IncludePluginsNote}} or plugin{{end}} run finishes.</span>
            </div>
            <div class="overlay-notif-matrix-cell" data-popup-dependent>
              <label class="overlay-switch" title="Completion preview pop-up card">
                <input id="pref-done-popups" type="checkbox" aria-label="Completion preview pop-up card">
                <span class="overlay-switch-track"></span>
              </label>
            </div>
          </div>

          <div class="overlay-notif-matrix-row">
            <div class="overlay-setting-info">
              <span class="overlay-setting-title overlay-notif-title-row"><span class="overlay-notif-dot is-shot" aria-hidden="true"></span>Screenshots <span class="overlay-notif-mode-badge" id="mode-notify-screenshots">Popups &amp; blinks</span></span>
              <span class="overlay-setting-desc">Live screenshot thumbnails and shutter blinks on screen capture.</span>
            </div>
            <div class="overlay-notif-matrix-cell" data-popup-dependent>
              <label class="overlay-switch" title="Screenshot preview pop-ups and thumbnails">
                <input id="pref-screenshot-popups" type="checkbox" checked aria-label="Screenshot preview popups">
                <span class="overlay-switch-track"></span>
              </label>
            </div>
          </div>
        </div>

        <p class="overlay-notif-matrix-foot">Fine-tune individual dot blinks and halo pulse in <button type="button" class="overlay-inline-tab-link" data-overlay-jump-tab="animations">Animations &rarr;</button></p>
      </div>

      <div class="overlay-tuning-col">
        <h3 class="overlay-subhead">Sources</h3>
        <p class="overlay-setting-desc" style="margin-top:-6px">Control which run scopes and agent types trigger notifications or pop-up cards.</p>

        <div class="overlay-setting-row">
          <div class="overlay-setting-info">
            <span class="overlay-setting-title">Private notifications</span>
            <span class="overlay-setting-desc">Show live preview pop-ups for private runs. When off, private runs stay visible in the Live tab with rail dots and blinks, without pop-ups.</span>
          </div>
          <label class="overlay-switch">
            <input id="pref-notify-private" type="checkbox" checked aria-label="Private notifications">
            <span class="overlay-switch-track"></span>
          </label>
        </div>
{{if .NotificationSourcesHTML}}
        <div class="overlay-divider"></div>
        {{.NotificationSourcesHTML}}
        <div class="overlay-setting-row overlay-setting-subrow" id="bg-shot-subrow" data-shot-popup-dependent>
          <div class="overlay-setting-info">
            <span class="overlay-setting-title">Background screenshot pop-ups</span>
            <span class="overlay-setting-desc">Pop up live screenshots from background agents (e.g. browser subagents) even when background notifications are off.</span>
          </div>
          <label class="overlay-switch overlay-switch-sm">
            <input id="pref-bg-shot-popup" type="checkbox" checked aria-label="Background agent screenshot popups">
            <span class="overlay-switch-track"></span>
          </label>
        </div>
{{else}}
        <div class="overlay-divider"></div>
        <div class="overlay-setting-row" id="bg-shot-subrow" data-shot-popup-dependent>
          <div class="overlay-setting-info">
            <span class="overlay-setting-title">Background screenshot pop-ups</span>
            <span class="overlay-setting-desc">Pop up live screenshots from background agents (e.g. browser subagents) even when background agent notifications are off.</span>
          </div>
          <label class="overlay-switch">
            <input id="pref-bg-shot-popup" type="checkbox" checked aria-label="Background agent screenshot popups">
            <span class="overlay-switch-track"></span>
          </label>
        </div>
{{if .IncludePluginsNote}}
        <div class="overlay-divider"></div>
        <p class="overlay-setting-desc">Manage Background agent, Plugin, Squad, and Team notification sources in <a href="#live-notif-form">Live Notifications</a> above.</p>
{{end}}
{{end}}
      </div>
    </div>

    <div class="overlay-tuning-col">
      <div class="overlay-setting-row">
        <div class="overlay-setting-info">
          <h3 class="overlay-subhead">Pop-up display &amp; timing</h3>
          <span class="overlay-setting-desc">Master toggle for floating live preview &amp; token usage cards above the overlay. Turn off for blinks only.</span>
        </div>
        <label class="overlay-switch">
          <input id="pref-shot-popup" type="checkbox" checked aria-label="Expand live preview popup">
          <span class="overlay-switch-track"></span>
        </label>
      </div>

      <div class="overlay-divider"></div>

      <div class="overlay-timing-grid" data-popup-dependent>
        <div class="overlay-slider-row">
          <div class="overlay-slider-head">
            <label class="overlay-slider-label" for="pref-done-sec">Completed card auto-hide duration</label>
            <span class="overlay-slider-val" id="val-done-sec">12.0s</span>
          </div>
          <input id="pref-done-sec" type="range" min="2.0" max="60.0" step="0.5" value="12.0">
          <span class="overlay-setting-desc">How long completed cards stay visible for clicking harness or run links. Hovering pauses the timer.</span>
        </div>

        <div class="overlay-slider-row">
          <div class="overlay-slider-head">
            <label class="overlay-slider-label" for="pref-shot-sec">Screenshot &amp; start pop-up duration</label>
            <span class="overlay-slider-val" id="val-shot-sec">4.8s</span>
          </div>
          <input id="pref-shot-sec" type="range" min="1.5" max="12.0" step="0.1" value="4.8">
          <span class="overlay-setting-desc">How long screenshot and run-started cards stay visible. Hovering pauses the timer.</span>
        </div>
      </div>
    </div>
  </div>

  <!-- Tab 3: Animations & Flashes -->
  <div class="overlay-settings-panel" id="overlay-panel-animations" role="tabpanel" aria-labelledby="overlay-tab-animations" data-overlay-panel="animations" hidden>
    <div class="overlay-preview-box">
      <div class="overlay-preview-dot-item">
        <span class="p-dot" id="preview-dot"></span>
        <span id="preview-caption">Live dot preview</span>
      </div>
      <div class="overlay-preview-btns">
        <button type="button" class="ghost btn-xs" data-test="start">Test Start</button>
        <button type="button" class="ghost btn-xs" data-test="question">Test Question</button>
        <button type="button" class="ghost btn-xs" data-test="stage">Test Blur</button>
        <button type="button" class="ghost btn-xs" data-test="shot">Test Shot</button>
        <button type="button" class="ghost btn-xs" data-test="done">Test Done</button>
      </div>
    </div>

    <div class="overlay-tuning-grid">
      <div class="overlay-tuning-col">
        <div class="overlay-setting-row">
          <div class="overlay-setting-info">
            <span class="overlay-setting-title">Thinking stage radial-blur pulse</span>
            <span class="overlay-setting-desc">Smoothly breathe the dot halo color while an agent is working.</span>
          </div>
          <label class="overlay-switch">
            <input id="pref-stage-pulse" type="checkbox" checked aria-label="Thinking stage radial-blur pulse">
            <span class="overlay-switch-track"></span>
          </label>
        </div>

        <div class="overlay-slider-row">
          <div class="overlay-slider-head">
            <label class="overlay-slider-label" for="pref-pulse-dur">Stage pulse cycle speed</label>
            <span class="overlay-slider-val" id="val-pulse-dur">2.3s</span>
          </div>
          <input id="pref-pulse-dur" type="range" min="0.6" max="6.0" step="0.1" value="2.3">
        </div>

        <div class="overlay-slider-row">
          <div class="overlay-slider-head">
            <label class="overlay-slider-label" for="pref-blur-radius">Blur glow radius</label>
            <span class="overlay-slider-val" id="val-blur-radius">6px</span>
          </div>
          <input id="pref-blur-radius" type="range" min="0" max="16" step="1" value="6">
        </div>

        <div class="overlay-divider"></div>

        <div class="overlay-setting-row">
          <div class="overlay-setting-info">
            <span class="overlay-setting-title">Screenshot shutter blink over dot</span>
            <span class="overlay-setting-desc">Ring flash over the agent dot whenever a screenshot is captured.</span>
          </div>
          <label class="overlay-switch">
            <input id="pref-shot-blink" type="checkbox" checked aria-label="Screenshot shutter blink over dot">
            <span class="overlay-switch-track"></span>
          </label>
        </div>
      </div>

      <div class="overlay-tuning-col">
        <div class="overlay-setting-row">
          <div class="overlay-setting-info">
            <span class="overlay-setting-title">Yellow blink when agent starts</span>
            <span class="overlay-setting-desc">Flash bright yellow when a new run starts.</span>
          </div>
          <label class="overlay-switch">
            <input id="pref-start-flash" type="checkbox" checked aria-label="Yellow blink when agent starts">
            <span class="overlay-switch-track"></span>
          </label>
        </div>

        <div class="overlay-setting-row">
          <div class="overlay-setting-info">
            <span class="overlay-setting-title">Red blink while waiting for you</span>
            <span class="overlay-setting-desc">Continuously blink the status light red while an agent is waiting for your input until hovered, clicked, or resumed.</span>
          </div>
          <label class="overlay-switch">
            <input id="pref-question-flash" type="checkbox" checked aria-label="Red blink while waiting for you">
            <span class="overlay-switch-track"></span>
          </label>
        </div>

        <div class="overlay-setting-row">
          <div class="overlay-setting-info">
            <span class="overlay-setting-title">Flash whole widget red while waiting</span>
            <span class="overlay-setting-desc">Also flash the rail, cards, and popups red while waiting for you. Off by default to blink only the red light.</span>
          </div>
          <label class="overlay-switch">
            <input id="pref-question-surface-flash" type="checkbox" aria-label="Flash whole widget red while waiting">
            <span class="overlay-switch-track"></span>
          </label>
        </div>

        <div class="overlay-setting-row">
          <div class="overlay-setting-info">
            <span class="overlay-setting-title">Blue blink when agent finishes</span>
            <span class="overlay-setting-desc">Continuously blink the status light blue when a run completes while it lingers on the rail (30s) until hovered or clicked.</span>
          </div>
          <label class="overlay-switch">
            <input id="pref-done-flash" type="checkbox" checked aria-label="Blue blink when agent finishes">
            <span class="overlay-switch-track"></span>
          </label>
        </div>

        <div class="overlay-slider-row">
          <div class="overlay-slider-head">
            <label class="overlay-slider-label" for="pref-flash-count">Start &amp; done blink count</label>
            <span class="overlay-slider-val" id="val-flash-count">3×</span>
          </div>
          <input id="pref-flash-count" type="range" min="1" max="8" step="1" value="3">
        </div>

        <div class="overlay-slider-row">
          <div class="overlay-slider-head">
            <label class="overlay-slider-label" for="pref-flash-speed">Blink speed (per flash)</label>
            <span class="overlay-slider-val" id="val-flash-speed">560ms</span>
          </div>
          <input id="pref-flash-speed" type="range" min="200" max="1200" step="20" value="560">
        </div>
      </div>
    </div>
  </div>
</section>`))

// RenderLiveOverlaySettingsCard renders the shared open-source Live Agent Overlay & UI Tuning section.
func RenderLiveOverlaySettingsCard(opts LiveOverlaySettingsOptions) template.HTML {
	var buf bytes.Buffer
	if err := liveOverlaySettingsTmpl.Execute(&buf, opts); err != nil {
		return ""
	}
	return template.HTML(buf.String())
}
