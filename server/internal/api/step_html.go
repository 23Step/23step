package api

import (
	"strings"

	"github.com/23Step/23step/cli/pkg/viewer"
)

const cloudStepShareControls = `<div class="share-controls">
    <div id="vis-ctrl-wrap" class="vis-ctrl-wrap">
      <label class="ctrl-pill"><span class="ctrl-label">Visibility</span>
        <select id="visibility" aria-label="Visibility">
          <option value="private">Private</option>
          <option value="squad">Squad only</option>
          <option value="team">Team only</option>
          <option value="org">Org only</option>
          <option value="public">Public</option>
        </select>
      </label>
      <div id="session-vis-pop" class="session-vis-pop" role="dialog" aria-label="Apply visibility to session" hidden>
        <div class="session-vis-pop-head">
          <strong id="session-vis-pop-title" class="session-vis-pop-title">Update session visibility?</strong>
        </div>
        <p id="session-vis-pop-msg" class="session-vis-pop-msg"></p>
        <div class="session-vis-pop-actions">
          <button id="session-vis-skip" class="ghost btn-xs" type="button">This run only</button>
          <button id="session-vis-apply" class="btn-xs" type="button">Apply to session</button>
        </div>
      </div>
    </div>
    <label class="ctrl-pill"><span class="ctrl-label">Discoverability</span>
      <select id="discoverability" aria-label="Discoverability">
        <option value="hidden">Hidden</option>
        <option value="squad">Squad</option>
        <option value="team">Team</option>
        <option value="org">Org</option>
      </select>
    </label>
    __LAUNCH_CONTROL__
    <div class="link-group">
      <input id="steplink" readonly value="" aria-label="Run link">
      <button id="copy" class="ghost btn-sm" type="button">Copy run link</button>
      <button id="share-btn" class="btn-sm share-trigger-btn" type="button" aria-haspopup="dialog" aria-expanded="false">Share</button>
    </div>
  </div>`

const cloudStepPluginBar = `<section id="step-plugin-bar" class="step-plugin-bar" aria-label="Step plugins" hidden>
  <div class="step-plugin-bar-inner">
    <div class="step-plugin-bar-left">
      <span class="step-plugin-bar-label">Plugins</span>
      <div id="step-plugin-pills" class="step-plugin-pills"></div>
    </div>
    <div class="step-plugin-bar-right">
      <span id="step-plugin-status-note" class="lastlook-soon-inline" role="status" aria-live="polite" hidden></span>
      <div id="step-plugins-ctrl" class="step-plugins-ctrl">
        <button id="step-plugins-btn" class="btn-sm step-plugins-trigger" type="button" aria-haspopup="dialog" aria-expanded="false" title="Plugins — Select completed plugin reports or run LastLook, DebtRadar, SchemaWatch, Aegis, and more on this step" data-plugin-tip="Plugins — Select completed plugin reports or run LastLook, DebtRadar, SchemaWatch, Aegis, and more on this step">+ Run plugin ▾</button>
        <div id="step-plugins-pop" class="step-plugins-pop" role="dialog" aria-label="Select or run AI plugins on this step" hidden>
          <div class="step-plugins-head">
            <div class="step-plugins-title-row">
              <strong id="step-plugins-title">Select or run a plugin</strong>
              <span id="step-plugins-credits" class="step-plugins-credits" hidden></span>
            </div>
            <p id="step-plugins-sub" class="step-plugins-sub"></p>
          </div>
          <div id="step-plugins-notice" class="step-plugins-notice" role="status" aria-live="polite" hidden></div>
          <div id="step-plugins-list" class="step-plugins-list"></div>
          <div id="step-plugins-foot" class="step-plugins-foot" hidden></div>
        </div>
      </div>
    </div>
  </div>
</section>`

// stepHTML is composed from the shared open-source viewer.StepPageTemplate
// layered with 23step Cloud's visibility, discoverability, dedicated plugin
// selector bar, and Smartlook slots. __SHARE_ID__, __PAYLOAD__, and page chrome
// placeholders are replaced per request.
var stepHTML = buildCloudStepHTML()

func buildCloudStepHTML() string {
	h := viewer.StepPageTemplate
	h = strings.Replace(h, "__HEAD_PRE__", "__SMARTLOOK__", 1)
	h = strings.Replace(h, "__HEAD_LINKS__", appHeadLinks+"\n"+stepScriptPreload, 1)
	h = strings.Replace(h, "__SHARE_CONTROLS__", cloudStepShareControls, 1)
	h = strings.Replace(h, "__PUBLIC_BANNER__", "__PUBLIC_BANNER__\n"+cloudStepPluginBar, 1)
	h = strings.Replace(h, "__BODY_SCRIPTS__", `<script id="step-plugins-bootstrap" type="application/json">__STEP_PLUGINS__</script>`+"\n"+stepScript, 1)
	return h
}
