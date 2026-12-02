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

  document.querySelectorAll('[data-tab-group]').forEach(initTabGroup);
})();
