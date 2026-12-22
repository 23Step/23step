(function () {
  function trackEvent(name, props) {
    if (!name) return;
    const clean = { transport_type: 'beacon' };
    if (props && typeof props === 'object') {
      for (const [key, val] of Object.entries(props)) {
        if (val === undefined || val === null) continue;
        if (typeof val === 'string') clean[key] = val.slice(0, 100);
        else if (typeof val === 'number' && Number.isFinite(val)) clean[key] = val;
        else if (typeof val === 'boolean') clean[key] = val;
      }
    }
    try {
      if (window.__step23OpenGa4Enabled && typeof window.gtag === 'function') {
        window.gtag('event', String(name).slice(0, 40), clean);
      }
    } catch (_) {}
    try {
      window.dispatchEvent(new CustomEvent('step23open:track', { detail: { name: String(name), params: clean } }));
    } catch (_) {}
  }

  window.__step23OpenTrack = trackEvent;

  function initTabGroup(groupEl) {
    const buttons = Array.from(groupEl.querySelectorAll('[role="tab"]'));
    const panels = Array.from(groupEl.querySelectorAll('[role="tabpanel"]'));
    const copyBtn = groupEl.querySelector('[data-copy-active]');

    function select(id) {
      buttons.forEach((b) => {
        const active = b.getAttribute('aria-controls') === id;
        b.setAttribute('aria-selected', active ? 'true' : 'false');
      });
      panels.forEach((p) => {
        p.hidden = p.id !== id;
      });
    }

    buttons.forEach((btn) => {
      btn.addEventListener('click', () => {
        const id = btn.getAttribute('aria-controls');
        select(id);
        if (id) trackEvent('install_tab_select', { tab: id });
      });
    });

    if (copyBtn) {
      copyBtn.addEventListener('click', async () => {
        const activePanel = panels.find((p) => !p.hidden);
        if (!activePanel) return;
        const text = (activePanel.textContent || '').trim();
        trackEvent('install_tab_copy', { tab: activePanel.id || '' });
        try {
          await navigator.clipboard.writeText(text);
          const prev = copyBtn.textContent;
          copyBtn.textContent = 'Copied';
          setTimeout(() => {
            copyBtn.textContent = prev;
          }, 1600);
        } catch (_) {}
      });
    }
  }

  function initHeroPrompt(promptBox) {
    const tabs = Array.from(promptBox.querySelectorAll('[data-hero-agent]'));
    const prefixEl = promptBox.querySelector('[data-hero-prompt-prefix]');
    const urlEl = promptBox.querySelector('[data-hero-prompt-url]');
    const suffixEl = promptBox.querySelector('[data-hero-prompt-suffix]');
    const copyBtn = promptBox.querySelector('[data-hero-copy]');
    const copyLabel = copyBtn ? copyBtn.querySelector('[data-hero-copy-label]') : null;
    let resetTimer;

    function resetCopyState() {
      window.clearTimeout(resetTimer);
      if (copyLabel) copyLabel.textContent = 'Copy prompt';
      if (copyBtn) copyBtn.classList.remove('is-done');
    }

    function selectTab(next, focus) {
      tabs.forEach((tab) => {
        const active = tab === next;
        tab.setAttribute('aria-selected', active ? 'true' : 'false');
        tab.tabIndex = active ? 0 : -1;
      });
      if (prefixEl) prefixEl.textContent = next.dataset.promptPrefix || '';
      if (urlEl) urlEl.textContent = next.dataset.promptUrl || '';
      if (suffixEl) suffixEl.textContent = next.dataset.promptSuffix || '';
      resetCopyState();
      trackEvent('hero_agent_tab', { agent: next.dataset.heroAgent || '' });
      if (focus) next.focus();
    }

    tabs.forEach((tab, idx) => {
      tab.addEventListener('click', () => selectTab(tab, false));
      tab.addEventListener('keydown', (event) => {
        if (event.key === 'ArrowRight') {
          event.preventDefault();
          selectTab(tabs[(idx + 1) % tabs.length], true);
        } else if (event.key === 'ArrowLeft') {
          event.preventDefault();
          selectTab(tabs[(idx - 1 + tabs.length) % tabs.length], true);
        } else if (event.key === 'Home') {
          event.preventDefault();
          selectTab(tabs[0], true);
        } else if (event.key === 'End') {
          event.preventDefault();
          selectTab(tabs[tabs.length - 1], true);
        }
      });
    });

    if (copyBtn) {
      copyBtn.addEventListener('click', async () => {
        const source = promptBox.querySelector('[data-hero-copy-text]');
        const text = (source && source.textContent ? source.textContent : '').trim();
        if (!text) return;
        const activeTab = tabs.find((t) => t.getAttribute('aria-selected') === 'true');
        trackEvent('hero_prompt_copy', { agent: (activeTab && activeTab.dataset.heroAgent) || '' });
        try {
          await navigator.clipboard.writeText(text);
          if (copyLabel) copyLabel.textContent = 'Copied';
        } catch (_) {
          if (copyLabel) copyLabel.textContent = 'Press ⌘C';
          if (source) {
            const range = document.createRange();
            range.selectNodeContents(source);
            const sel = window.getSelection();
            if (sel) {
              sel.removeAllRanges();
              sel.addRange(range);
            }
          }
        }
        copyBtn.classList.add('is-done');
        window.clearTimeout(resetTimer);
        resetTimer = window.setTimeout(resetCopyState, 1800);
      });
    }
  }

  function initSearchDemo(demoEl) {
    const buttons = Array.from(demoEl.querySelectorAll('[data-search-filter]'));
    const cards = Array.from(demoEl.querySelectorAll('[data-harness]'));
    const countEl = demoEl.querySelector('[data-search-count]');
    if (!buttons.length || !cards.length) return;

    function applyFilter(harness) {
      let visible = 0;
      const seen = new Set();
      cards.forEach((card) => {
        const match = harness === 'all' || card.dataset.harness === harness;
        card.hidden = !match;
        if (match) {
          visible += 1;
          if (card.dataset.harness) seen.add(card.dataset.harness);
        }
      });
      buttons.forEach((btn) => {
        btn.setAttribute('aria-pressed', btn.dataset.searchFilter === harness ? 'true' : 'false');
      });
      if (countEl) {
        if (harness === 'all') {
          countEl.textContent = `${visible} matches across ${seen.size} harnesses`;
        } else {
          const activeBtn = buttons.find((b) => b.dataset.searchFilter === harness);
          const label = activeBtn ? activeBtn.textContent.replace(/\s+\d+\s*$/, '').trim() : harness;
          countEl.textContent = `${visible} ${visible === 1 ? 'match' : 'matches'} in ${label}`;
        }
      }
    }

    buttons.forEach((btn) => {
      btn.addEventListener('click', () => {
        const harness = btn.dataset.searchFilter || 'all';
        applyFilter(harness);
        trackEvent('search_filter_select', { harness });
      });
    });
  }

  function initHeroVideo(shell) {
    const video = shell.querySelector('[data-hero-video]');
    const coverBtn = shell.querySelector('[data-video-play-cover]');
    const toggleBtn = shell.querySelector('[data-video-toggle]');
    const muteBtn = shell.querySelector('[data-video-mute]');
    const volumeSlider = shell.querySelector('[data-video-volume]');
    const scrub = shell.querySelector('[data-video-scrub]');
    const timeEl = shell.querySelector('[data-video-time]');
    const fsBtn = shell.querySelector('[data-video-fs]');
    if (!video) return;

    const FALLBACK_DUR = 165;
    let scrubbing = false;
    let pendingSeekSec = null;
    let lastVolume = video.volume > 0 ? video.volume : 1;

    function fmt(sec) {
      if (!Number.isFinite(sec) || sec < 0) return '0:00';
      const s = Math.floor(sec);
      return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
    }

    function syncUI() {
      const playing = !video.paused && !video.ended;
      const muted = video.muted || video.volume === 0;
      shell.dataset.playing = playing ? 'true' : 'false';
      shell.dataset.muted = muted ? 'true' : 'false';
      if (playing && video.readyState >= 2) {
        shell.dataset.started = 'true';
      }
      if (muteBtn) {
        muteBtn.setAttribute('aria-label', muted ? 'Unmute video' : 'Mute video');
      }
      const volPct = muted ? 0 : Math.round(video.volume * 100);
      if (volumeSlider) {
        volumeSlider.value = String(volPct);
        volumeSlider.style.setProperty('--vol-pct', `${volPct}%`);
        volumeSlider.setAttribute('aria-valuetext', muted ? 'Muted' : `${volPct}%`);
      }
      const dur = Number.isFinite(video.duration) && video.duration > 0 ? video.duration : FALLBACK_DUR;
      if (timeEl) timeEl.textContent = `${fmt(video.currentTime)} / ${fmt(dur)}`;
      if (scrub && !scrubbing) {
        scrub.value = String(Math.round((video.currentTime / dur) * 1000));
      }
    }

    function safePlay() {
      if (video.preload === 'none') video.preload = 'auto';
      const p = video.play();
      if (p && typeof p.catch === 'function') {
        p.catch(() => {
          if (!video.muted) {
            video.muted = true;
            video.play().catch(() => {});
          }
        });
      }
    }

    if (coverBtn) {
      coverBtn.addEventListener('click', () => {
        safePlay();
      });
    }

    function togglePlay() {
      if (video.paused || video.ended) {
        safePlay();
      } else {
        video.pause();
      }
    }

    if (toggleBtn) toggleBtn.addEventListener('click', togglePlay);
    video.addEventListener('click', togglePlay);

    if (muteBtn) {
      muteBtn.addEventListener('click', () => {
        const currentlyMuted = video.muted || video.volume === 0;
        if (currentlyMuted) {
          video.volume = lastVolume > 0 ? lastVolume : 1;
          video.muted = false;
        } else {
          if (video.volume > 0) lastVolume = video.volume;
          video.muted = true;
        }
        syncUI();
      });
    }

    if (volumeSlider) {
      volumeSlider.addEventListener('input', () => {
        const pct = Math.max(0, Math.min(100, Number(volumeSlider.value)));
        const nextVol = pct / 100;
        if (nextVol <= 0) {
          video.muted = true;
          video.volume = 0;
        } else {
          video.volume = nextVol;
          video.muted = false;
        }
        syncUI();
      });
      volumeSlider.addEventListener('change', () => {
        const pct = Math.max(0, Math.min(100, Number(volumeSlider.value)));
        if (pct > 0) {
          lastVolume = pct / 100;
        }
        syncUI();
      });
    }

    if (scrub) {
      scrub.addEventListener('input', () => {
        scrubbing = true;
        const dur = Number.isFinite(video.duration) && video.duration > 0 ? video.duration : FALLBACK_DUR;
        const targetSec = (Number(scrub.value) / 1000) * dur;
        if (video.readyState === 0) {
          pendingSeekSec = targetSec;
          video.preload = 'auto';
          video.load();
        } else {
          video.currentTime = targetSec;
        }
        syncUI();
      });
      scrub.addEventListener('change', () => {
        scrubbing = false;
        syncUI();
      });
    }

    if (fsBtn) {
      fsBtn.addEventListener('click', () => {
        if (document.fullscreenElement) {
          document.exitFullscreen().catch(() => {});
        } else if (shell.requestFullscreen) {
          shell.requestFullscreen().catch(() => {});
        } else if (typeof video.webkitEnterFullscreen === 'function') {
          video.webkitEnterFullscreen();
        }
      });
    }

    let trackedPlay = false;
    const reachedMilestones = new Set();

    video.addEventListener('playing', () => {
      shell.dataset.started = 'true';
      if (!trackedPlay) {
        trackedPlay = true;
        trackEvent('hero_video_play', { muted: Boolean(video.muted || video.volume === 0) });
      }
      syncUI();
    });
    video.addEventListener('timeupdate', () => {
      const dur = Number.isFinite(video.duration) && video.duration > 0 ? video.duration : 0;
      if (!dur) return;
      const pct = (video.currentTime / dur) * 100;
      for (const m of [25, 50, 75, 95]) {
        if (pct >= m && !reachedMilestones.has(m)) {
          reachedMilestones.add(m);
          trackEvent('hero_video_progress', { percent: m === 95 ? 100 : m });
        }
      }
    });
    video.addEventListener('loadedmetadata', () => {
      if (pendingSeekSec !== null) {
        video.currentTime = Math.min(pendingSeekSec, Number.isFinite(video.duration) ? video.duration : pendingSeekSec);
        pendingSeekSec = null;
      }
      syncUI();
    });
    ['play', 'pause', 'ended', 'volumechange', 'timeupdate'].forEach((ev) => {
      video.addEventListener(ev, syncUI);
    });

    syncUI();
  }

  function initMobileNav() {
    const toggle = document.querySelector('[data-nav-toggle]');
    const drawer = document.querySelector('[data-mobile-nav]');
    const primary = document.querySelector('.site-header .nav');
    if (!toggle || !drawer || !primary) return;

    const list = document.createElement('div');
    list.className = 'wrap mobile-nav-list';
    primary.querySelectorAll('a').forEach((link) => {
      const clone = link.cloneNode(true);
      clone.removeAttribute('class');
      if (link.classList.contains('cloud-subtle')) {
        clone.className = 'mobile-nav-cloud';
      }
      clone.addEventListener('click', () => setOpen(false));
      list.appendChild(clone);
    });
    drawer.textContent = '';
    drawer.appendChild(list);

    function setOpen(next) {
      toggle.setAttribute('aria-expanded', next ? 'true' : 'false');
      toggle.setAttribute('aria-label', next ? 'Close navigation menu' : 'Open navigation menu');
      drawer.hidden = !next;
    }

    toggle.addEventListener('click', () => {
      const expanded = toggle.getAttribute('aria-expanded') === 'true';
      setOpen(!expanded);
    });

    document.addEventListener('keydown', (ev) => {
      if (ev.key === 'Escape' && !drawer.hidden) {
        setOpen(false);
        toggle.focus();
      }
    });

    document.addEventListener('click', (ev) => {
      if (drawer.hidden) return;
      const target = ev.target;
      if (target instanceof Node && !drawer.contains(target) && !toggle.contains(target)) {
        setOpen(false);
      }
    });

    const mq = window.matchMedia('(min-width: 921px)');
    const onMq = (e) => { if (e.matches) setOpen(false); };
    if (typeof mq.addEventListener === 'function') mq.addEventListener('change', onMq);
  }

  function initHeroSandbox(stageEl) {
    const presetButtons = Array.from(document.querySelectorAll('[data-hero-preset]'));
    const viewButtons = Array.from(stageEl.querySelectorAll('[data-hero-view]'));
    const sandboxPanel = stageEl.querySelector('[data-hero-sandbox]');
    const videoPanel = stageEl.querySelector('[data-hero-video-panel]');
    const videoEl = stageEl.querySelector('[data-hero-video]');
    const presetReadout = stageEl.querySelector('[data-hero-preset-readout]');
    if (!presetButtons.length || !sandboxPanel || !videoPanel) return;

    const matrix = {
      off: {
        shell: { action: 'PASSIVE', tone: 'passive', note: 'Passive inventory only (zero blocking)' },
        'mcp-dlp': { action: 'PASSIVE', tone: 'passive', note: 'Recorded in timeline; secrets redacted on save' },
        'mcp-pin': { action: 'PASSIVE', tone: 'passive', note: 'SHA-256 hash inventoried silently' },
        domain: { action: 'PASSIVE', tone: 'passive', note: 'No proxy block while preset is off' },
      },
      relaxed: {
        shell: { action: 'ASK', tone: 'ask', note: 'Overlay red ! — Approve / Deny / Downvote' },
        'mcp-dlp': { action: 'ASK', tone: 'ask', note: 'Built-in secret DLP asks before send' },
        'mcp-pin': { action: 'ASK', tone: 'ask', note: 'Rug-pull SHA-256 mismatch alert' },
        domain: { action: 'ASK', tone: 'ask', note: 'Remote script pipe asks user' },
      },
      balanced: {
        shell: { action: 'ASK', tone: 'ask', note: 'Overlay red ! — Approve / Deny / Downvote (4)' },
        'mcp-dlp': { action: 'DENY', tone: 'deny', note: 'Blocked by network/dlp.yaml · Upvote → ASK (7)' },
        'mcp-pin': { action: 'ASK', tone: 'ask', note: 'mcp-wrap rug-pull pin mismatch gate' },
        domain: { action: 'DENY', tone: 'deny', note: 'Blocked remote pipe + risky domain' },
      },
      strict: {
        shell: { action: 'DENY', tone: 'deny', note: 'Hard-denied on protected branches · Upvote → ASK' },
        'mcp-dlp': { action: 'DENY', tone: 'deny', note: 'Hard-denied + response entropy redaction' },
        'mcp-pin': { action: 'DENY', tone: 'deny', note: 'Strict SHA-256 pin enforcement + npx block' },
        domain: { action: 'DENY', tone: 'deny', note: 'Default-ask domains + hard taint deny' },
      },
    };

    function setView(mode) {
      const showVideo = mode === 'video';
      sandboxPanel.hidden = showVideo;
      videoPanel.hidden = !showVideo;
      viewButtons.forEach((btn) => {
        const active = btn.getAttribute('data-hero-view') === mode;
        btn.classList.toggle('is-active', active);
        btn.setAttribute('aria-selected', active ? 'true' : 'false');
      });
      if (!showVideo && videoEl && !videoEl.paused) {
        videoEl.pause();
      }
    }

    function setPreset(preset) {
      const rules = matrix[preset];
      if (!rules) return;
      if (presetReadout) presetReadout.textContent = preset;
      presetButtons.forEach((btn) => {
        const active = btn.getAttribute('data-hero-preset') === preset;
        btn.classList.toggle('is-active', active);
        btn.setAttribute('aria-pressed', active ? 'true' : 'false');
      });
      sandboxPanel.querySelectorAll('[data-sandbox-row]').forEach((row) => {
        const key = row.getAttribute('data-sandbox-row') || '';
        const rule = rules[key];
        if (!rule) return;
        const badge = row.querySelector('[data-sandbox-badge]');
        const note = row.querySelector('[data-sandbox-note]');
        if (badge) {
          badge.textContent = rule.action;
          badge.className = 'hero-sandbox-badge is-' + rule.tone;
        }
        if (note) note.textContent = rule.note;
      });
      setView('sandbox');
    }

    presetButtons.forEach((btn) => {
      btn.addEventListener('click', () => {
        const preset = btn.getAttribute('data-hero-preset');
        if (preset) {
          setPreset(preset);
          trackEvent('hero_preset_select', { preset });
        }
      });
    });

    viewButtons.forEach((btn) => {
      btn.addEventListener('click', () => {
        const mode = btn.getAttribute('data-hero-view') === 'video' ? 'video' : 'sandbox';
        setView(mode);
        trackEvent('hero_view_switch', { view: mode });
      });
    });
  }

  function initScenarioStrip(stripEl) {
    const tabs = Array.from(stripEl.querySelectorAll('[data-scenario-tab]'));
    const panels = Array.from(stripEl.querySelectorAll('[data-scenario-panel]'));
    if (!tabs.length || !panels.length) return;

    function select(nextTab, focus) {
      const id = nextTab.getAttribute('data-scenario-tab');
      tabs.forEach((tab) => {
        const active = tab === nextTab;
        tab.classList.toggle('is-active', active);
        tab.setAttribute('aria-selected', active ? 'true' : 'false');
        tab.tabIndex = active ? 0 : -1;
      });
      panels.forEach((panel) => {
        panel.hidden = panel.getAttribute('data-scenario-panel') !== id;
      });
      if (id) trackEvent('scenario_tab_select', { scenario: id });
      if (focus) nextTab.focus();
    }

    tabs.forEach((tab, idx) => {
      tab.addEventListener('click', () => select(tab, false));
      tab.addEventListener('keydown', (event) => {
        if (event.key === 'ArrowRight') {
          event.preventDefault();
          select(tabs[(idx + 1) % tabs.length], true);
        } else if (event.key === 'ArrowLeft') {
          event.preventDefault();
          select(tabs[(idx - 1 + tabs.length) % tabs.length], true);
        } else if (event.key === 'Home') {
          event.preventDefault();
          select(tabs[0], true);
        } else if (event.key === 'End') {
          event.preventDefault();
          select(tabs[tabs.length - 1], true);
        }
      });
    });
  }

  function initLinkTracking() {
    document.addEventListener('click', (ev) => {
      const target = ev.target;
      if (!target || typeof target.closest !== 'function') return;
      const link = target.closest('a[href]');
      if (!link) return;
      let parsed;
      try {
        parsed = new URL(link.href, location.origin);
      } catch (_) {
        return;
      }
      const host = parsed.hostname.toLowerCase();
      const label = (link.textContent || '').trim().slice(0, 80);
      if (host === '23step.com' || host === 'www.23step.com') {
        trackEvent('cloud_cta_click', { href: parsed.pathname || '/', label });
      } else if (host === 'github.com') {
        trackEvent('github_cta_click', { href: parsed.pathname || '/', label });
      }
    }, true);
  }

  initMobileNav();
  initLinkTracking();
  document.querySelectorAll('[data-tab-group]').forEach(initTabGroup);
  document.querySelectorAll('[data-hero-prompt]').forEach(initHeroPrompt);
  document.querySelectorAll('[data-search-demo]').forEach(initSearchDemo);
  document.querySelectorAll('[data-hero-video-shell]').forEach(initHeroVideo);
  document.querySelectorAll('[data-hero-media-stage]').forEach(initHeroSandbox);
  document.querySelectorAll('[data-scenario-strip]').forEach(initScenarioStrip);
})();
