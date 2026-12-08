(function () {
  if (window.__step23InitRunsPage) return;
  var liveDurTimer = null;
  function notifySoftNavMutation() {
    if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
      window.__step23SoftNav.clearCache();
    }
  }
  function pad2(n) { return n < 10 ? "0" + n : String(n); }
  function formatStepDuration(ms, running) {
    if (!(ms > 0)) ms = 0;
    if (!running && ms > 0 && ms < 1000) return "<1s";
    var sec = Math.floor(ms / 1000);
    if (sec < 60) return sec + "s";
    if (sec < 3600) return Math.floor(sec / 60) + "m " + pad2(sec % 60) + "s";
    if (sec < 86400) {
      var h = Math.floor(sec / 3600);
      var m = Math.floor((sec % 3600) / 60);
      return running ? (h + "h " + pad2(m) + "m " + pad2(sec % 60) + "s") : (h + "h " + pad2(m) + "m");
    }
    return Math.floor(sec / 86400) + "d " + Math.floor((sec % 86400) / 3600) + "h";
  }

  var CARD_FULL_DWELL_MS = 950;
  var fullDecodedUrls = Object.create(null);
  var fullKeepAlive = [];
  function rememberDecodedProbe(url, probe) {
    fullDecodedUrls[url] = true;
    if (probe) {
      fullKeepAlive.push(probe);
      if (fullKeepAlive.length > 24) fullKeepAlive.shift();
    }
  }
  function isImageWatched(im) {
    if (!im || !im.isConnected || im.hidden) return false;
    if (document.visibilityState === "hidden") return false;
    var r = im.getBoundingClientRect();
    if (r.width <= 0 || r.height <= 0) return false;
    var vh = window.innerHeight || document.documentElement.clientHeight || 0;
    var vw = window.innerWidth || document.documentElement.clientWidth || 0;
    return r.bottom > 0 && r.top < vh && r.right > 0 && r.left < vw;
  }
  function cancelImageUpgrade(im) {
    if (!im) return;
    if (im.__step23WatchTimer) {
      clearTimeout(im.__step23WatchTimer);
      im.__step23WatchTimer = null;
    }
    if (im.__step23FullProbe) {
      im.__step23FullProbe.onload = null;
      im.__step23FullProbe.onerror = null;
      im.__step23FullProbe.src = "";
      im.__step23FullProbe = null;
    }
  }
  function safeCardImgSrc(raw) {
    if (typeof raw !== "string" || !raw) return "";
    if (/^\/(?:s|runs|media|app)\/[A-Za-z0-9._~/?&=%+-]+$/.test(raw) && raw.indexOf("..") === -1) {
      return raw;
    }
    return "";
  }
  function startImageUpgrade(im) {
    if (!im || im.getAttribute("data-upgraded") === "1") return;
    var fullSrc = safeCardImgSrc(im.getAttribute("data-full-src") || "");
    if (!fullSrc || im.getAttribute("src") === fullSrc) return;
    if (im.__step23WatchTimer || im.__step23FullProbe) return;
    if (!isImageWatched(im)) return;
    if (fullDecodedUrls[fullSrc]) {
      im.setAttribute("data-upgraded", "1");
      im.src = fullSrc;
      if (progressiveIO) progressiveIO.unobserve(im);
      return;
    }
    if (!(im.complete && im.naturalWidth > 0)) {
      if (!im.__step23WaitThumb) {
        im.__step23WaitThumb = true;
        im.addEventListener("load", function onThumbLoad() {
          im.removeEventListener("load", onThumbLoad);
          im.__step23WaitThumb = false;
          startImageUpgrade(im);
        });
      }
      return;
    }
    im.__step23WatchTimer = setTimeout(function () {
      im.__step23WatchTimer = null;
      if (!isImageWatched(im) || im.getAttribute("data-upgraded") === "1") return;
      var targetFull = safeCardImgSrc(im.getAttribute("data-full-src") || "");
      if (!targetFull) return;
      var probe = new Image();
      probe.decoding = "async";
      im.__step23FullProbe = probe;
      var applyFull = function () {
        if (im.__step23FullProbe !== probe) return;
        im.__step23FullProbe = null;
        rememberDecodedProbe(targetFull, probe);
        if (!isImageWatched(im)) return;
        im.setAttribute("data-upgraded", "1");
        im.src = targetFull;
        if (progressiveIO) progressiveIO.unobserve(im);
      };
      probe.onload = function () {
        if (probe.decode) probe.decode().then(applyFull, applyFull);
        else applyFull();
      };
      probe.onerror = function () {
        if (im.__step23FullProbe === probe) im.__step23FullProbe = null;
      };
      probe.src = targetFull;
    }, CARD_FULL_DWELL_MS);
  }
  var progressiveIO = typeof IntersectionObserver === "function"
    ? new IntersectionObserver(function (entries) {
      for (var i = 0; i < entries.length; i++) {
        var entry = entries[i];
        if (entry.isIntersecting) startImageUpgrade(entry.target);
        else cancelImageUpgrade(entry.target);
      }
    }, {threshold: 0.15})
    : null;
  function watchProgressiveImage(im) {
    if (!im) return;
    var fullSrc = safeCardImgSrc(im.getAttribute("data-full-src") || "");
    if (!fullSrc) return;
    if (!im.__step23Bound) {
      im.__step23Bound = true;
      im.addEventListener("error", function () {
        var fallback = safeCardImgSrc(im.getAttribute("data-full-src") || "");
        if (fallback && im.getAttribute("src") !== fallback) {
          cancelImageUpgrade(im);
          im.setAttribute("data-upgraded", "1");
          im.src = fallback;
        }
      });
    }
    if (progressiveIO) progressiveIO.observe(im);
    else startImageUpgrade(im);
  }
  window.__step23WatchImage = watchProgressiveImage;
  document.addEventListener("visibilitychange", function () {
    var allImgs = document.querySelectorAll("img[data-full-src]");
    for (var vi = 0; vi < allImgs.length; vi++) {
      if (document.visibilityState === "hidden") cancelImageUpgrade(allImgs[vi]);
      else startImageUpgrade(allImgs[vi]);
    }
  });



  function initRunsPage() {
    if (liveDurTimer) {
      clearInterval(liveDurTimer);
      liveDurTimer = null;
    }
    if (progressiveIO) {
      progressiveIO.disconnect();
    }

    var times = document.querySelectorAll("time.localtime");
    for (var t = 0; t < times.length; t++) {
      if (times[t].getAttribute("data-localtime-ready") === "1") continue;
      var when = new Date(times[t].getAttribute("datetime"));
      if (!isNaN(when.getTime())) {
        times[t].textContent = when.toLocaleString(undefined, {day:"numeric", month:"short", year:"numeric", hour:"2-digit", minute:"2-digit"});
        times[t].setAttribute("data-localtime-ready", "1");
      }
    }

    var liveDurs = document.querySelectorAll("[data-live-start]");
    function tickLiveDurations() {
      if (document.visibilityState === "hidden") return;
      var now = Date.now();
      for (var i = 0; i < liveDurs.length; i++) {
        var start = Number(liveDurs[i].getAttribute("data-live-start"));
        if (start > 0) liveDurs[i].textContent = formatStepDuration(Math.max(0, now - start), true);
      }
    }
    if (liveDurs.length) {
      tickLiveDurations();
      liveDurTimer = setInterval(tickLiveDurations, 1000);
    }

    var bar = document.getElementById("bulk-delete");
    var bulkNoun = (bar && bar.getAttribute("data-bulk-noun")) || "run";
    var status = document.querySelector("[data-bulk-status]");
    var bulkBtn = bar ? bar.querySelector("button.bulk-btn") : null;
    var bulkLaunchBtn = bar ? bar.querySelector("[data-bulk-launch]") : null;
    if (bar && !bulkLaunchBtn && bulkBtn && document.querySelector('header.topbar a[href="/app/launch"]')) {
      bulkLaunchBtn = document.createElement("a");
      bulkLaunchBtn.className = "ghost btn btn-xs bulk-launch-btn";
      bulkLaunchBtn.setAttribute("data-bulk-launch", "1");
      bulkLaunchBtn.hidden = true;
      bulkBtn.parentNode.insertBefore(bulkLaunchBtn, bulkBtn);
    }
    var toggleAllBtn = document.getElementById("bulk-toggle-all");
    var headSelectAll = document.getElementById("list-select-all");
    var boxes = document.querySelectorAll('input[type="checkbox"][form="bulk-delete"]');
    function syncBulk() {
      var n = 0;
      var selectedVals = [];
      for (var i = 0; i < boxes.length; i++) {
        var on = !!boxes[i].checked;
        if (on) {
          n++;
          if (boxes[i].value) selectedVals.push(String(boxes[i].value));
        }
        var item = boxes[i].closest ? boxes[i].closest("li.step-card, tr.step-row, li.session-card") : null;
        if (item) item.classList.toggle("is-selected", on);
      }
      if (bar) bar.setAttribute("data-selected", n > 0 ? "true" : "false");
      if (bulkBtn) bulkBtn.disabled = (n === 0);
      if (bulkLaunchBtn) {
        if (n === 0) {
          bulkLaunchBtn.hidden = true;
          bulkLaunchBtn.removeAttribute("href");
        } else {
          var lp = new URLSearchParams();
          var maxItems = Math.min(selectedVals.length, 25);
          for (var k = 0; k < maxItems; k++) {
            var v = selectedVals[k];
            if (bulkNoun === "session") {
              if (v.indexOf("run:") === 0) lp.append("run", v.slice(4));
              else lp.append("session", v);
            } else {
              lp.append("run", v);
            }
          }
          bulkLaunchBtn.href = "/app/launch?" + lp.toString();
          bulkLaunchBtn.textContent = n === 1 ? "Launch with 1 selected" : ("Launch with " + maxItems + " selected");
          bulkLaunchBtn.hidden = false;
        }
      }
      if (toggleAllBtn) toggleAllBtn.textContent = (boxes.length > 0 && n === boxes.length) ? "Deselect all" : "Select all";
      if (headSelectAll) {
        headSelectAll.checked = boxes.length > 0 && n === boxes.length;
        headSelectAll.indeterminate = n > 0 && n < boxes.length;
      }
      if (status) {
        status.textContent = n === 0
          ? ("Select owned " + bulkNoun + "s to delete in bulk")
          : (n === 1 ? ("1 " + bulkNoun + " selected") : (n + " " + bulkNoun + "s selected"));
      }
    }
    for (var b = 0; b < boxes.length; b++) {
      if (boxes[b].getAttribute("data-runs-bound") !== "1") {
        boxes[b].setAttribute("data-runs-bound", "1");
        boxes[b].addEventListener("change", syncBulk);
      }
    }
    if (toggleAllBtn && toggleAllBtn.getAttribute("data-runs-bound") !== "1") {
      toggleAllBtn.setAttribute("data-runs-bound", "1");
      toggleAllBtn.addEventListener("click", function () {
        var allOn = true;
        for (var i = 0; i < boxes.length; i++) { if (!boxes[i].checked) { allOn = false; break; } }
        for (var j = 0; j < boxes.length; j++) boxes[j].checked = !allOn;
        syncBulk();
      });
    }
    if (headSelectAll && headSelectAll.getAttribute("data-runs-bound") !== "1") {
      headSelectAll.setAttribute("data-runs-bound", "1");
      headSelectAll.addEventListener("change", function () {
        var target = !!headSelectAll.checked;
        for (var j = 0; j < boxes.length; j++) boxes[j].checked = target;
        syncBulk();
      });
    }
    syncBulk();

    var autoSelects = document.querySelectorAll('select[data-autosubmit="1"]');
    for (var s = 0; s < autoSelects.length; s++) {
      if (autoSelects[s].getAttribute("data-runs-bound") === "1") continue;
      autoSelects[s].setAttribute("data-runs-bound", "1");
      autoSelects[s].addEventListener("change", function () {
        if (!this.form) return;
        if (typeof this.form.requestSubmit === "function") this.form.requestSubmit();
        else this.form.submit();
      });
    }



    var initialImgs = document.querySelectorAll("img[data-full-src]");
    for (var pi = 0; pi < initialImgs.length; pi++) {
      watchProgressiveImage(initialImgs[pi]);
    }

    if (window.__step23CloudRuns && typeof window.__step23CloudRuns.init === "function") {
      try { window.__step23CloudRuns.init({ notifySoftNavMutation: notifySoftNavMutation }); } catch (e) {}
    }
  }

  function resolveAbsURL(raw) {
    if (!raw) return location.href;
    try { return new URL(raw, location.origin).href; } catch (e) { return raw; }
  }
  function fallbackCopy(txt) {
    try {
      var ta = document.createElement("textarea");
      ta.value = txt;
      ta.setAttribute("readonly", "");
      ta.style.position = "fixed";
      ta.style.left = "-9999px";
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      ta.remove();
    } catch (e) {}
  }
  function copyText(txt) {
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      return navigator.clipboard.writeText(txt).catch(function () { fallbackCopy(txt); });
    }
    fallbackCopy(txt);
    return Promise.resolve();
  }
  function flashCopied(btn, fallbackLabel) {
    if (!btn) return;
    var orig = btn.getAttribute("data-copy-label") || btn.getAttribute("data-copy-orig") || fallbackLabel || btn.textContent || "Copy URL";
    if (!btn.getAttribute("data-copy-orig")) btn.setAttribute("data-copy-orig", orig);
    btn.textContent = "Copied!";
    btn.classList.add("is-copied");
    clearTimeout(btn.__copyTimer);
    btn.__copyTimer = setTimeout(function () {
      btn.textContent = btn.getAttribute("data-copy-orig") || orig;
      btn.classList.remove("is-copied");
    }, 1400);
  }
  document.addEventListener("click", function (ev) {
    var target = ev.target;
    if (!target || typeof target.closest !== "function") return;
    var copyBtn = target.closest(".js-copy-url");
    if (copyBtn && !window.__step23ShareUI) {
      ev.preventDefault();
      ev.stopPropagation();
      var url = resolveAbsURL(copyBtn.getAttribute("data-copy-url") || "");
      copyText(url);
      flashCopied(copyBtn, copyBtn.getAttribute("data-copy-label") || "Copy URL");
    }
  });

  window.__step23InitRunsPage = initRunsPage;
  initRunsPage();
})();
