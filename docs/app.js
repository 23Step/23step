(function () {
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
      btn.addEventListener('click', () => select(btn.getAttribute('aria-controls')));
    });

    if (copyBtn) {
      copyBtn.addEventListener('click', async () => {
        const activePanel = panels.find((p) => !p.hidden);
        if (!activePanel) return;
        const text = (activePanel.textContent || '').trim();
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
      btn.addEventListener('click', () => applyFilter(btn.dataset.searchFilter || 'all'));
    });
  }

  document.querySelectorAll('[data-tab-group]').forEach(initTabGroup);
  document.querySelectorAll('[data-hero-prompt]').forEach(initHeroPrompt);
  document.querySelectorAll('[data-search-demo]').forEach(initSearchDemo);
})();
