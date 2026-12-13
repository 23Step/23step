package viewer

// StepPageTemplate is the shared HTML shell for the 23step Step Viewer:
// Run Graph (#sessiongraph + fullscreen minimap), Step Player (#stage),
// Context/Raw/Preview views, Annotations/Steering Pins, and Network & Shell
// Connection Graph (#toolgraphsec).
//
// Callers replace the __*__ placeholders per request:
//   - __HEAD_PRE__       optional scripts at top of <head> (e.g., analytics on Cloud)
//   - __PAGE_TITLE__     HTML-escaped <title>
//   - __SEO_HEAD__       optional meta/OG tags
//   - __HEAD_LINKS__     stylesheet & preload tags
//   - __HEADER_CLASS__   optional extra class on <header>
//   - __BRAND__          brand link HTML
//   - __NAV__            navigation links HTML
//   - __SHARE_CONTROLS__ topbar share/copy controls HTML
//   - __ACCOUNT__        optional account menu / status pill HTML
//   - __PUBLIC_BANNER__  optional banner below <header>
//   - __SHARE_ID__       share/run ID for alternate JSON & raw .md links
//   - __PAYLOAD__        JSON-encoded contract.StepDocument
//   - __BODY_SCRIPTS__   <script> tags (e.g. nav.js + step.js)
const StepPageTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
__HEAD_PRE__
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer">
<link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png">
<link rel="alternate" type="application/json" href="/s/__SHARE_ID__.json">
__AGENT_META__
<title>__PAGE_TITLE__</title>
__SEO_HEAD__
__HEAD_LINKS__
</head>
<body>
<header class="topbar viewer-topbar__HEADER_CLASS__">
  __BRAND__
  __NAV__
  __SHARE_CONTROLS__
  __ACCOUNT__
</header>
__PUBLIC_BANNER__
<main class="wrap viewer-wrap layout">
  __AGENT_HINT__
  <div class="stage-wrap">
    <section id="promptcard" class="prompt-card" hidden>
      <div class="prompt-head">
        <div class="prompt-head-left">
          <h2 id="promptheading">Prompt</h2>
          <span id="sessiongraphmeta" class="session-graph-meta" hidden></span>
        </div>
        <div class="prompt-head-right" data-ui-chrome="1">
          <div id="sessionnav" class="session-nav">
            <a id="prevprompt" class="ghost btn-xs" hidden>← Previous run</a>
            <a id="nextprompt" class="ghost btn-xs" hidden>Next run →</a>
          </div>
          <div id="prompt-share-actions" class="inline-share-group" data-ui-chrome="1">
            <button id="prompt-copy-url" class="ghost btn-xs copy-url-btn" type="button" title="Copy run URL">Copy URL</button>
            <button id="prompt-share-btn" class="ghost btn-xs share-url-btn" type="button" aria-haspopup="dialog" title="Share run">Share</button>
          </div>
        </div>
      </div>
      <div id="sessioncontext" class="chips prompt-chips" hidden></div>
      <div id="sessiongraphwrap" class="session-graph-wrap" hidden>
        <div id="sessiongraph" class="session-graph" role="navigation" aria-label="Session run graph" hidden></div>
        <button id="sessiongraph-fullscreen" class="ghost btn-xs sg-fullscreen-btn" type="button" data-ui-chrome="1" aria-haspopup="dialog" aria-expanded="false" title="Open runs graph in fullscreen"><svg class="sg-fullscreen-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M2.75 6V2.75H6M10 2.75h3.25V6M13.25 10v3.25H10M6 13.25H2.75V10" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Fullscreen</span></button>
      </div>
      <div id="promptbox" class="prompt-box" hidden>
        <div class="prompt-box-head" data-ui-chrome="1">
          <svg class="prompt-box-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M3 3.25h10A1.25 1.25 0 0 1 14.25 4.5v5.75A1.25 1.25 0 0 1 13 11.5H6.6L3.5 14v-2.5H3A1.25 1.25 0 0 1 1.75 10.25V4.5A1.25 1.25 0 0 1 3 3.25Z" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linejoin="round"/></svg>
          <span id="promptboxlabel" class="prompt-box-label">Prompt</span>
        </div>
        <div id="prompttext" class="prompt-text md-body"></div>
        <div id="prompttogglewrap" class="prompt-toggle-wrap" hidden>
          <button id="prompttoggle" class="ghost btn-xs prompt-toggle-btn" type="button" aria-expanded="false" hidden>Show the full prompt</button>
        </div>
        <ul id="promptpins" class="prompt-pins" hidden></ul>
      </div>
      <ol id="sessionline" class="session-line"></ol>
    </section>
    <div id="journey" class="journey" hidden></div>
    <div id="viewbar" class="viewer-mode-bar" hidden>
      <div class="viewer-mode-top">
        <div id="modeseg" class="seg" role="group" aria-label="Run view">
          <button id="mode-context" class="seg-btn is-on" type="button" aria-pressed="true">Context view</button>
          <button id="mode-text" class="seg-btn" type="button" aria-pressed="false">Raw view</button>
          <button id="mode-preview" class="seg-btn" type="button" aria-pressed="false">Preview mode</button>
        </div>
        <div class="viewer-mode-meta">
          <span id="viewstatus" class="chip chip-duration" hidden></span>
          <span id="modesummary" class="mode-summary muted"></span>
          <span class="viewer-meta-actions">
            <button id="copytranscript" class="ghost btn-xs" type="button" hidden>Copy transcript</button>
            <a id="rawmd" class="ghost btn-xs" href="/s/__SHARE_ID__.md" target="_blank" rel="noopener" hidden>Raw .md</a>
          </span>
        </div>
      </div>
      <div id="stepsearchslot" class="viewer-search-slot">
        <div id="stepsearchbox" class="viewer-search" role="search">
          <svg class="viewer-search-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M10.4 10.4L13.5 13.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg>
          <input id="stepsearch" class="viewer-search-input" type="search" placeholder='Search steps, tools, prompts, notes… ("exact", OR, -exclude, tool:…)' title='Supports "exact phrases", case:"Exact", OR, AND, -exclude, (groups), * wildcards, and field filters (prompt:, response:, thought:, tool:, args:, result:, cmd:, url:, host:)' autocomplete="off" aria-label="Search in run">
          <span class="viewer-search-kbd" aria-hidden="true"><kbd>/</kbd><kbd>⌘F</kbd></span>
          <span id="searchcount" class="viewer-search-count" aria-live="polite" hidden></span>
          <button id="searchprev" class="ghost btn-xs viewer-search-btn" type="button" aria-label="Previous match" hidden>↑</button>
          <button id="searchnext" class="ghost btn-xs viewer-search-btn" type="button" aria-label="Next match" hidden>↓</button>
          <button id="searchclear" class="ghost btn-xs viewer-search-btn" type="button" aria-label="Clear search" hidden>×</button>
        </div>
      </div>
    </div>
    <div id="empty" class="card empty empty-step" hidden>
      <h2>No frames yet</h2>
      <p class="muted">When a run is recorded, its screenshots show up here.</p>
    </div>
    <div class="stage" id="stage">
      <img id="frame" alt="">
      <pre id="command" class="terminal command-card" hidden></pre>
      <div id="tracecard" class="terminal trace-card" hidden></div>
      <div id="stageemptyshots" class="stage-empty-shots" hidden>No screenshots in this run</div>
      <canvas id="ink" width="640" height="360"></canvas>
      <div id="pinlayer" class="pinlayer"></div>
      <form id="composer" class="composer" hidden>
        <div id="composer-live-note" class="composer-live-note" hidden><i class="run-dot" aria-hidden="true"></i><span>Running agent will react to this comment</span></div>
        <textarea id="composer-text" maxlength="2000" rows="3" aria-label="Comment" placeholder="Comment"></textarea>
        <div class="inline-pin-actions composer-actions">
          <button id="composer-cancel" type="button" class="ghost btn-xs">Cancel</button>
          <button id="composer-save" type="button" class="btn-xs">Comment</button>
        </div>
      </form>
      <div id="forks" class="forks" hidden role="group" aria-label="Choose a path"></div>
      <button id="stageexpand" class="ghost stage-expand" type="button" aria-expanded="false" aria-controls="stage" hidden>Expand</button>
    </div>
    <div class="transport">
      <div class="play-col">
        <button id="play" type="button" aria-pressed="false" aria-busy="true" disabled>Loading</button>
        <button id="golive" class="ghost go-live-btn" type="button" title="Select the latest step and scroll to the bottom" hidden><svg class="go-live-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 2.75v7.5M4.75 7.25L8 10.5l3.25-3.25M3.5 13.25h9" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/></svg><span>Go live</span></button>
      </div>
      <div class="scrub-col">
        <input id="scrub" type="range" min="0" value="0" aria-label="Timeline">
        <div class="markers" id="markers"></div>
        <div id="markertip" class="marker-tip" role="tooltip" hidden></div>
      </div>
      <div class="transport-end">
        <span id="framecount" class="frame-count">0 / 0</span>
        <div id="transport-share-actions" class="inline-share-group" data-ui-chrome="1">
          <button id="transport-copy-step" class="ghost btn-xs copy-url-btn" type="button" title="Copy URL to selected step">Copy step URL</button>
          <button id="transport-share-step" class="ghost btn-xs share-url-btn" type="button" aria-haspopup="dialog" title="Share selected step">Share</button>
          <button id="transport-flag-step" class="ghost btn-xs flag-step-btn" type="button" aria-haspopup="dialog" title="Flag selected step for Watchtower review" hidden>Flag</button>
        </div>
        <label class="speed-ctrl"><span>Speed</span><select id="speed" aria-label="Speed"><option value="0.5">0.5×</option><option value="1" selected>1×</option><option value="2">2×</option><option value="4">4×</option></select></label>
      </div>
    </div>
    <div class="tools write-control">
      <div class="tool-group" role="group" aria-label="Annotation tools">
        <button type="button" data-tool="select" aria-pressed="true">Select</button>
        <button type="button" data-tool="pen" aria-label="Pen">Pen</button>
        <button type="button" data-tool="arrow" aria-label="Arrow">Arrow</button>
        <button type="button" data-tool="rect" aria-label="Rectangle">Rect</button>
        <button type="button" data-tool="pin" aria-label="Pin">Pin</button>
      </div>
      <span class="tool-sep" aria-hidden="true"></span>
      <div class="swatch-group" role="group" aria-label="Ink color">
        <button type="button" class="swatch" data-color="#ff2a2a" aria-pressed="true" style="background:#ff2a2a" aria-label="Red"></button>
        <button type="button" class="swatch" data-color="#7eb6ff" aria-pressed="false" style="background:#7eb6ff" aria-label="Blue"></button>
        <button type="button" class="swatch" data-color="#f0c14a" aria-pressed="false" style="background:#f0c14a" aria-label="Gold"></button>
        <button type="button" class="swatch" data-color="#ffffff" aria-pressed="false" style="background:#fff" aria-label="White"></button>
      </div>
      <span id="tools-live-hint" class="tools-live-hint" hidden><i class="run-dot" aria-hidden="true"></i><span>Comments cause running agent to react</span></span>
      <div class="tool-actions">
        <button id="undo" class="ghost btn-xs" type="button">Undo</button>
        <button id="delete" class="ghost btn-xs danger-ghost" type="button">Delete</button>
      </div>
    </div>
    <section id="contextview" class="card context-view" aria-label="Context view" hidden>
      <div class="context-toolbar">
        <div class="context-toolbar-head">
          <div class="context-info">
            <strong class="film-title">Context view</strong>
            <span id="contextmeta" class="trace-sub"></span>
          </div>
          <div class="context-actions">
            <button id="ctx-collapse-all" class="ghost btn-xs collapse-all-btn" type="button" data-ui-chrome="1" aria-pressed="false">Collapse all</button>
            <div class="seg" role="group" aria-label="Context zoom">
              <button id="ctx-zoom-fit" class="seg-btn is-on" type="button" aria-pressed="true">Fit width</button>
              <button id="ctx-zoom-1x" class="seg-btn" type="button" aria-pressed="false">1:1 width</button>
            </div>
          </div>
        </div>
        <div id="contextfilters" class="view-filter-bar">
          <div class="view-scope-filters" role="group" aria-label="Step filters">
            <button id="ctx-screenshots-only" class="filter-pill screenshots-toggle" data-step-filter="screenshots" type="button" aria-pressed="false"><svg class="scope-pill-icon" viewBox="0 0 16 16" aria-hidden="true"><rect x="2" y="3.5" width="12" height="9" rx="1.8" fill="none" stroke="currentColor" stroke-width="1.4"/><circle cx="8" cy="8" r="2" fill="none" stroke="currentColor" stroke-width="1.4"/></svg><span>Screenshots</span></button>
            <button id="ctx-interaction-only" class="filter-pill interaction-toggle" data-step-filter="interaction" type="button" aria-pressed="false"><svg class="scope-pill-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M3 3.25h10a1.25 1.25 0 0 1 1.25 1.25v5.5A1.25 1.25 0 0 1 13 11.25H6.6L3.5 13.75v-2.5H3A1.25 1.25 0 0 1 1.75 10V4.5A1.25 1.25 0 0 1 3 3.25Z" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round"/></svg><span>Interaction</span></button>
            <button id="ctx-errors-only" class="filter-pill errors-toggle" data-step-filter="errors" type="button" aria-pressed="false"><svg class="scope-pill-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M8 4.85v3.6" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/><circle cx="8" cy="11.15" r="0.85" fill="currentColor"/></svg><span>Errors</span></button>
          </div>
          <span class="view-filter-sep" data-filter-sep aria-hidden="true" hidden></span>
          <div id="contextkinds" class="text-kinds context-kinds" role="group" aria-label="Context event filter"></div>
        </div>
      </div>
      <div id="contextscroll" class="context-scroll">
        <div id="contextcanvas" class="context-canvas">
          <div id="contextlist" class="context-list"></div>
        </div>
      </div>
    </section>
    <section id="textview" class="card text-view" aria-label="Raw view" hidden>
      <div class="context-toolbar text-toolbar">
        <div class="context-toolbar-head">
          <div class="context-info">
            <strong class="film-title">Raw view</strong>
            <span id="textmeta" class="trace-sub"></span>
          </div>
          <div class="context-actions">
            <button id="text-collapse-all" class="ghost btn-xs collapse-all-btn" type="button" data-ui-chrome="1" aria-pressed="false">Collapse all</button>
          </div>
        </div>
        <div id="textfilters" class="view-filter-bar">
          <div class="view-scope-filters" role="group" aria-label="Step filters">
            <button id="text-screenshots-only" class="filter-pill screenshots-toggle" data-step-filter="screenshots" type="button" aria-pressed="false"><svg class="scope-pill-icon" viewBox="0 0 16 16" aria-hidden="true"><rect x="2" y="3.5" width="12" height="9" rx="1.8" fill="none" stroke="currentColor" stroke-width="1.4"/><circle cx="8" cy="8" r="2" fill="none" stroke="currentColor" stroke-width="1.4"/></svg><span>Screenshots</span></button>
            <button id="text-interaction-only" class="filter-pill interaction-toggle" data-step-filter="interaction" type="button" aria-pressed="false"><svg class="scope-pill-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M3 3.25h10a1.25 1.25 0 0 1 1.25 1.25v5.5A1.25 1.25 0 0 1 13 11.25H6.6L3.5 13.75v-2.5H3A1.25 1.25 0 0 1 1.75 10V4.5A1.25 1.25 0 0 1 3 3.25Z" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round"/></svg><span>Interaction</span></button>
            <button id="text-errors-only" class="filter-pill errors-toggle" data-step-filter="errors" type="button" aria-pressed="false"><svg class="scope-pill-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M8 4.85v3.6" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/><circle cx="8" cy="11.15" r="0.85" fill="currentColor"/></svg><span>Errors</span></button>
          </div>
          <span class="view-filter-sep" data-filter-sep aria-hidden="true" hidden></span>
          <div id="textkinds" class="text-kinds" role="group" aria-label="Entry filter"></div>
        </div>
        <input id="textfilter" class="text-filter" type="search" placeholder="Filter prompts, tools, commands, windows, notes…" autocomplete="off" aria-label="Filter raw view" hidden>
      </div>
      <ol id="textlist" class="text-list"></ol>
    </section>
    <section id="previewview" class="card preview-view" aria-label="Preview mode" hidden>
      <div class="context-toolbar">
        <div class="context-toolbar-head">
          <div class="context-info">
            <strong class="film-title">Preview mode</strong>
            <span id="previewmeta" class="trace-sub"></span>
          </div>
        </div>
      </div>
      <div id="previewlist" class="preview-list"></div>
    </section>
    <section id="step-followup-wrap" class="fu-step-wrap" aria-label="Follow-up prompt" hidden></section>
  </div>
  <aside class="card">
    <div class="inspector-head">
      <span class="kicker">Step</span>
      <div class="inspector-badges">
        <span id="stepstatus" class="chip chip-duration"></span>
        <span id="steptokens" class="chip chip-tokens" hidden></span>
        <div id="inspector-share-actions" class="inline-share-group" data-ui-chrome="1">
          <button id="inspector-copy-step" class="ghost btn-xs copy-url-btn" type="button" title="Copy URL to selected step">Copy URL</button>
          <button id="inspector-share-step" class="ghost btn-xs share-url-btn" type="button" aria-haspopup="dialog" title="Share selected step">Share</button>
          <button id="inspector-flag-step" class="ghost btn-xs flag-step-btn" type="button" aria-haspopup="dialog" title="Flag selected step for Watchtower review" hidden>Flag</button>
        </div>
        <div id="expires-wrap" class="expires-wrap" hidden>
          <button id="expires" class="badge expires-badge" type="button" hidden></button>
          <div id="expires-tip" class="expires-tip" role="tooltip" hidden></div>
          <div id="expires-pop" class="expires-pop" role="dialog" aria-label="Run retention" hidden>
            <div class="expires-pop-head">
              <span class="expires-pop-title">Run retention</span>
              <span class="expires-pop-sub">This run only</span>
            </div>
            <div id="expires-presets" class="expires-presets" role="group" aria-label="Retention presets"></div>
            <form id="expires-custom-form" class="expires-custom-row">
              <label class="expires-custom-label" for="expires-days-input">Custom</label>
              <input id="expires-days-input" type="number" min="1" max="3650" step="1" placeholder="1–30" aria-label="Custom retention days">
              <span class="expires-custom-unit">days</span>
              <button id="expires-custom-apply" class="ghost btn-xs" type="submit">Apply</button>
            </form>
            <div id="expires-confirm" class="expires-confirm" hidden>
              <p id="expires-confirm-msg" class="expires-confirm-msg"></p>
              <div class="expires-confirm-actions">
                <button id="expires-confirm-cancel" class="ghost btn-xs" type="button">Cancel</button>
                <button id="expires-confirm-yes" class="bad btn-xs" type="button">Mark expired</button>
              </div>
            </div>
            <p id="expires-err" class="expires-err" role="alert" hidden></p>
          </div>
        </div>
      </div>
    </div>
    <div id="live-react-banner" class="live-react-banner write-control" role="status" hidden>
      <span class="run-dot" aria-hidden="true"></span>
      <div class="live-react-copy">
        <strong>Agent is running — comments cause it to react</strong>
        <span>Pin a screenshot, highlight text, or leave a comment below to steer the running agent live.</span>
      </div>
    </div>
    <div id="chips" class="chips"></div>
    <dl id="meta"></dl>
    <details id="agent-note-card" class="note-card">
      <summary id="agent-note-summary" class="note-card-head">
        <span class="note-card-title"><span class="note-card-caret" aria-hidden="true">▸</span><span class="section-label">Agent note</span></span>
        <span id="agent-note-badge" class="count-pill">None</span>
      </summary>
      <div id="agent-note-body" class="note-card-body">
        <p id="agent-note-text" class="agent-note-text" hidden></p>
        <p id="agent-note-hint" class="agent-note-hint" hidden>Read-only — updated only from the 23step daemon (<code>23step note</code>) or MCP (<code>annotate_run</code>).</p>
        <p id="agent-note-empty" class="agent-note-empty">No agent note on this step. Agent notes are read-only here and can only be added or updated from the 23step daemon (<code>23step note "…"</code>) or via MCP (<code>annotate_run</code>).</p>
      </div>
    </details>
    <section id="pinsec" class="inspector-sec">
      <div class="sec-head"><h2>Comments &amp; shapes</h2><span id="pincount" class="count-pill">0</span></div>
      <ul id="pinlist"></ul>
    </section>
    <section id="threadsec" class="inspector-sec">
      <div class="sec-head"><h2>Run comments</h2><span id="thread-head-live" class="field-live-pill write-control" hidden><i class="run-dot" aria-hidden="true"></i>Agent reacts live</span></div>
      <ul id="thread"></ul>
      <div class="thread-form write-control">
        <div id="thread-live-note" class="composer-live-note" hidden><i class="run-dot" aria-hidden="true"></i><span>Running agent will react to this comment</span></div>
        <textarea id="threadtext" class="write-control" maxlength="2000" placeholder="Comment on the whole run"></textarea>
        <button id="threadadd" class="write-control" type="button">Add comment</button>
      </div>
    </section>
    <section id="toolgraphsec" class="inspector-sec tool-graph-sec" data-ui-chrome="1" hidden>
      <div class="sec-head tool-graph-head">
        <h2>Network &amp; shell graph</h2>
        <div class="tool-graph-head-meta">
          <span id="toolgrapherr" class="count-pill tool-graph-err-pill" hidden></span>
          <span id="toolgraphcount" class="count-pill">0</span>
        </div>
      </div>
      <div id="toolgraphfilters" class="tool-graph-filters" role="group" aria-label="Surface filter" hidden></div>
      <div id="toolgraph" class="tool-graph" role="region" aria-label="Network and shell tool graph"></div>
      <div id="toolgraphdetail" class="tool-graph-detail" aria-live="polite" hidden></div>
      <ul id="toolgraphlist" class="tool-graph-list"></ul>
    </section>
  </aside>
</main>
<div id="text-sel-pop" class="text-sel-pop write-control" hidden>
  <button id="text-sel-trigger" type="button" class="text-sel-trigger">+ Comment on selection</button>
  <div id="text-sel-form" class="text-sel-form" hidden>
    <div id="text-sel-live-note" class="composer-live-note" hidden><i class="run-dot" aria-hidden="true"></i><span>Running agent will react to this comment</span></div>
    <div id="text-sel-quote" class="text-sel-quote"></div>
    <textarea id="text-sel-input" maxlength="2000" rows="2" placeholder="Comment on selected text…" aria-label="Comment on selected text"></textarea>
    <div class="inline-pin-actions">
      <button id="text-sel-cancel" type="button" class="ghost btn-xs">Cancel</button>
      <button id="text-sel-save" type="button" class="btn-xs">Comment</button>
    </div>
  </div>
</div>
<div id="text-pin-hint" class="text-pin-hint" hidden>Select text in a step to add a comment</div>
<div id="sessiongraph-modal" class="sg-fs-modal" role="dialog" aria-modal="true" aria-label="Session runs graph" data-ui-chrome="1" hidden>
  <div class="sg-fs-header">
    <div class="sg-fs-title-group">
      <strong class="sg-fs-title">Runs graph</strong>
      <span id="sg-fs-meta" class="session-graph-meta" hidden></span>
    </div>
    <div class="sg-fs-controls">
      <div class="sg-fs-zoom-group" role="group" aria-label="Graph zoom controls">
        <button id="sg-zoom-out" class="ghost btn-xs sg-zoom-btn" type="button" title="Zoom out (−)" aria-label="Zoom out">−</button>
        <button id="sg-zoom-reset" class="ghost btn-xs sg-zoom-readout" type="button" title="Reset zoom to 100%" aria-label="Reset zoom">100%</button>
        <button id="sg-zoom-in" class="ghost btn-xs sg-zoom-btn" type="button" title="Zoom in (+)" aria-label="Zoom in">+</button>
        <button id="sg-zoom-fit" class="ghost btn-xs sg-zoom-fit-btn" type="button" title="Zoom out to fit entire graph">Fit</button>
      </div>
      <button id="sg-fs-close" class="ghost btn-xs sg-fs-close" type="button" title="Exit fullscreen (Esc)">Exit fullscreen</button>
    </div>
  </div>
  <div class="sg-fs-body">
    <div id="sg-fs-viewport" class="sg-fs-viewport">
      <div id="sg-fs-sizer" class="sg-fs-sizer"></div>
    </div>
    <div id="sg-fs-minimap" class="sg-fs-minimap" aria-label="Runs graph minimap">
      <div class="sg-fs-minimap-head"><span>Minimap</span></div>
      <svg id="sg-fs-minimap-svg" class="sg-fs-minimap-svg" aria-hidden="true"></svg>
    </div>
  </div>
</div>
<script id="step-data" type="application/json">__PAYLOAD__</script>
__BODY_SCRIPTS__
</body>
</html>
`
