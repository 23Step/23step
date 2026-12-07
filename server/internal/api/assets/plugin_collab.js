(function () {
  var NS = "http://www.w3.org/2000/svg";
  var COLORS = [
    { hex: "#ff2a2a", label: "Red" },
    { hex: "#7eb6ff", label: "Blue" },
    { hex: "#f0c14a", label: "Gold" },
    { hex: "#ffffff", label: "White" }
  ];
  var BLOCK_TAGS = {
    ADDRESS: 1, ARTICLE: 1, ASIDE: 1, BLOCKQUOTE: 1, DD: 1, DETAILS: 1,
    DIV: 1, DL: 1, DT: 1, FIELDSET: 1, FIGCAPTION: 1, FIGURE: 1, FOOTER: 1,
    FORM: 1, H1: 1, H2: 1, H3: 1, H4: 1, H5: 1, H6: 1, HEADER: 1, HR: 1,
    LI: 1, MAIN: 1, NAV: 1, OL: 1, P: 1, PRE: 1, SECTION: 1, SUMMARY: 1,
    TABLE: 1, TBODY: 1, TD: 1, TFOOT: 1, TH: 1, THEAD: 1, TR: 1, UL: 1
  };

  function clamp01(v) {
    v = Number(v);
    if (!isFinite(v) || v < 0) return 0;
    if (v > 1) return 1;
    return v;
  }

  function trimStr(s) {
    return String(s == null ? "" : s).replace(/^\s+|\s+$/g, "");
  }

  function newID() {
    var chars = "abcdefghijklmnopqrstuvwxyz0123456789";
    var out = "a";
    for (var i = 0; i < 11; i++) {
      out += chars.charAt(Math.floor(Math.random() * chars.length));
    }
    return out;
  }

  function copyClip(txt, done) {
    if (!txt) return;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(txt).then(done).catch(function () {});
      return;
    }
    var ta = document.createElement("textarea");
    ta.value = txt;
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand("copy"); done(); } catch (e) {}
    document.body.removeChild(ta);
  }

  function isEditableTarget(el) {
    if (!el || !el.tagName) return false;
    var tag = el.tagName.toUpperCase();
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
    return !!el.isContentEditable;
  }

  function elementOfNode(node) {
    if (!node) return null;
    return node.nodeType === 1 ? node : node.parentElement;
  }

  function collectDOMTextMap(root) {
    var vText = "";
    var segs = [];
    function ensureBreak(sep) {
      if (vText.length > 0 && vText.charAt(vText.length - 1) !== "\n" && vText.charAt(vText.length - 1) !== sep) {
        vText += sep;
      }
    }
    function walk(node) {
      if (!node) return;
      if (node.nodeType === 3) {
        var val = node.nodeValue || "";
        if (val.length > 0) {
          var start = vText.length;
          vText += val;
          segs.push({ node: node, start: start, end: vText.length });
        }
        return;
      }
      if (node.nodeType !== 1) return;
      if (node.hasAttribute && node.hasAttribute("data-ui-chrome")) return;
      var tag = node.tagName ? node.tagName.toUpperCase() : "";
      if (tag === "SCRIPT" || tag === "STYLE" || tag === "NOSCRIPT" || tag === "TEXTAREA" || tag === "INPUT" || tag === "SELECT" || tag === "BUTTON" || tag === "SVG" || tag === "DIALOG") {
        return;
      }
      if (node.classList && (node.classList.contains("plugin-ann-bar") || node.classList.contains("plugin-ann-drawer") || node.classList.contains("plugin-comments-block") || node.classList.contains("entry-pins-overlay") || node.classList.contains("inline-pin-pop"))) {
        return;
      }
      if (tag === "BR") { vText += "\n"; return; }
      var isBlock = !!BLOCK_TAGS[tag];
      if (isBlock) ensureBreak("\n");
      var ch = node.firstChild;
      while (ch) {
        var nxt = ch.nextSibling;
        walk(ch);
        if (ch.nodeType === 1) {
          var cTag = ch.tagName ? ch.tagName.toUpperCase() : "";
          if ((cTag === "TH" || cTag === "TD") && nxt) ensureBreak(" ");
        }
        ch = nxt;
      }
      if (isBlock) ensureBreak("\n");
    }
    walk(root);
    return { text: vText, segs: segs };
  }

  function findNormWhitespaceSpan(hay, needle, preferStart) {
    var nClean = trimStr(needle).replace(/\s+/g, " ");
    if (!nClean) return null;
    var normChars = [];
    var normMap = [];
    var prevSpace = true;
    for (var i = 0; i < hay.length; i++) {
      var c = hay.charAt(i);
      if (/\s/.test(c)) {
        if (!prevSpace) {
          normChars.push(" ");
          normMap.push(i);
          prevSpace = true;
        }
      } else {
        normChars.push(c);
        normMap.push(i);
        prevSpace = false;
      }
    }
    var normHay = normChars.join("");
    var best = null;
    var bestDist = Infinity;
    var pos = 0;
    while (pos <= normHay.length - nClean.length) {
      var at = normHay.indexOf(nClean, pos);
      if (at < 0) break;
      var origStart = normMap[at];
      var origEnd = normMap[at + nClean.length - 1] + 1;
      var dist = (preferStart > 0) ? Math.abs(origStart - preferStart) : 0;
      if (dist < bestDist) {
        bestDist = dist;
        best = { start: origStart, end: origEnd };
        if (dist === 0) break;
      }
      pos = at + 1;
    }
    return best;
  }

  function findNoWhitespaceSpan(hay, needle) {
    var nCompact = String(needle || "").replace(/\s+/g, "");
    if (nCompact.length < 3) return null;
    var chars = [];
    var idxMap = [];
    for (var i = 0; i < hay.length; i++) {
      var c = hay.charAt(i);
      if (!/\s/.test(c)) {
        chars.push(c);
        idxMap.push(i);
      }
    }
    var at = chars.join("").indexOf(nCompact);
    if (at < 0) return null;
    return { start: idxMap[at], end: idxMap[at + nCompact.length - 1] + 1 };
  }

  function findQuoteSpan(vText, rawQuote, preferStart) {
    var q = String(rawQuote || "");
    if (!q || !vText) return null;
    var best = null;
    var bestDist = Infinity;
    var pos = 0;
    while (pos <= vText.length - q.length) {
      var at = vText.indexOf(q, pos);
      if (at < 0) break;
      var dist = (preferStart > 0) ? Math.abs(at - preferStart) : 0;
      if (dist < bestDist) {
        bestDist = dist;
        best = { start: at, end: at + q.length };
        if (dist === 0) break;
      }
      pos = at + 1;
    }
    if (best) return best;
    var tq = trimStr(q);
    if (tq && tq !== q) {
      var at2 = vText.indexOf(tq);
      if (at2 >= 0) return { start: at2, end: at2 + tq.length };
    }
    if (tq) {
      var ws = findNormWhitespaceSpan(vText, tq, preferStart || 0);
      if (ws) return ws;
      var nows = findNoWhitespaceSpan(vText, tq);
      if (nows) return nows;
    }
    return null;
  }

  function strokeBox(s) {
    if (!s) return { x: 0, y: 0, w: 0, h: 0 };
    if (s.tool === "pen" && s.points && s.points.length) {
      var minX = 1, minY = 1, maxX = 0, maxY = 0;
      for (var i = 0; i < s.points.length; i++) {
        var pt = s.points[i];
        if (pt[0] < minX) minX = pt[0];
        if (pt[1] < minY) minY = pt[1];
        if (pt[0] > maxX) maxX = pt[0];
        if (pt[1] > maxY) maxY = pt[1];
      }
      return { x: minX, y: minY, w: Math.max(0.01, maxX - minX), h: Math.max(0.01, maxY - minY) };
    }
    if (s.tool === "arrow") {
      var ax1 = Math.min(s.x || 0, s.x2 || 0);
      var ay1 = Math.min(s.y || 0, s.y2 || 0);
      var ax2 = Math.max(s.x || 0, s.x2 || 0);
      var ay2 = Math.max(s.y || 0, s.y2 || 0);
      return { x: ax1, y: ay1, w: Math.max(0.01, ax2 - ax1), h: Math.max(0.01, ay2 - ay1) };
    }
    if (s.tool === "rect") {
      var rx = Math.min(s.x || 0, (s.x || 0) + (s.w || 0));
      var ry = Math.min(s.y || 0, (s.y || 0) + (s.h || 0));
      return { x: rx, y: ry, w: Math.max(0.01, Math.abs(s.w || 0)), h: Math.max(0.01, Math.abs(s.h || 0)) };
    }
    if (s.tool === "text") {
      var sz = s.size || 0.045;
      return { x: s.x || 0, y: Math.max(0, (s.y || 0) - sz), w: Math.min(0.6, Math.max(0.08, (s.text || "").length * sz * 0.55)), h: sz * 1.2 };
    }
    return { x: 0, y: 0, w: 0, h: 0 };
  }

  function translateStroke(s, dx, dy) {
    if (s.points) {
      s.points = s.points.map(function (pt) { return [clamp01(pt[0] + dx), clamp01(pt[1] + dy)]; });
    }
    if (typeof s.x === "number") s.x = clamp01(s.x + dx);
    if (typeof s.y === "number") s.y = clamp01(s.y + dy);
    if (typeof s.x2 === "number") s.x2 = clamp01(s.x2 + dx);
    if (typeof s.y2 === "number") s.y2 = clamp01(s.y2 + dy);
    if (s.tool === "rect") {
      if (s.x + s.w > 1) s.x = clamp01(1 - s.w);
      if (s.y + s.h > 1) s.y = clamp01(1 - s.h);
    }
  }

  function applyResize(origin, handle, p) {
    var s = JSON.parse(JSON.stringify(origin));
    if (s.tool === "arrow") {
      if (handle === "start") { s.x = p[0]; s.y = p[1]; }
      else { s.x2 = p[0]; s.y2 = p[1]; }
      return s;
    }
    var b = strokeBox(origin);
    var x1 = b.x, y1 = b.y, x2 = b.x + b.w, y2 = b.y + b.h;
    if (handle === "nw") { x1 = p[0]; y1 = p[1]; }
    if (handle === "ne") { x2 = p[0]; y1 = p[1]; }
    if (handle === "sw") { x1 = p[0]; y2 = p[1]; }
    if (handle === "se") { x2 = p[0]; y2 = p[1]; }
    var nb = {
      x: Math.min(x1, x2),
      y: Math.min(y1, y2),
      w: Math.max(0.01, Math.abs(x2 - x1)),
      h: Math.max(0.01, Math.abs(y2 - y1))
    };
    if (s.tool === "rect") {
      s.x = clamp01(nb.x);
      s.y = clamp01(nb.y);
      s.w = Math.min(1 - s.x, nb.w);
      s.h = Math.min(1 - s.y, nb.h);
      return s;
    }
    if (s.points) {
      s.points = origin.points.map(function (pt) {
        var nx = b.w ? nb.x + (pt[0] - b.x) / b.w * nb.w : nb.x;
        var ny = b.h ? nb.y + (pt[1] - b.y) / b.h * nb.h : nb.y;
        return [clamp01(nx), clamp01(ny)];
      });
    }
    return s;
  }

  function shapeLabel(s, idx) {
    if (!s) return "Shape #" + (idx + 1);
    if (s.tool === "text") return "Text: \"" + (s.text || "") + "\"";
    if (s.tool === "rect") return "Rectangle #" + (idx + 1);
    if (s.tool === "arrow") return "Arrow #" + (idx + 1);
    if (s.tool === "pen") return "Pen drawing #" + (idx + 1);
    return String(s.tool || "Shape") + " #" + (idx + 1);
  }

  function svgStrokeElement(s, idx, isSelected) {
    var col = s.color || "#ff2a2a";
    var g = document.createElementNS(NS, "g");
    if (idx != null) g.setAttribute("data-stroke-idx", String(idx));
    if (s.tool === "pen" && s.points && s.points.length) {
      var d = s.points.map(function (pt, pi) {
        return (pi === 0 ? "M " : "L ") + (pt[0] * 1000).toFixed(1) + " " + (pt[1] * 1000).toFixed(1);
      }).join(" ");
      var hitPath = document.createElementNS(NS, "path");
      hitPath.setAttribute("d", d);
      hitPath.setAttribute("fill", "none");
      hitPath.setAttribute("stroke", "transparent");
      hitPath.setAttribute("stroke-width", "14");
      hitPath.setAttribute("vector-effect", "non-scaling-stroke");
      if (idx != null) hitPath.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(hitPath);

      var path = document.createElementNS(NS, "path");
      path.setAttribute("d", d);
      path.setAttribute("fill", "none");
      path.setAttribute("stroke", col);
      path.setAttribute("stroke-width", isSelected ? "3.6" : "2.4");
      path.setAttribute("stroke-linecap", "round");
      path.setAttribute("stroke-linejoin", "round");
      path.setAttribute("vector-effect", "non-scaling-stroke");
      if (idx != null) path.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(path);
    } else if (s.tool === "arrow") {
      var x1 = (s.x || 0) * 1000, y1 = (s.y || 0) * 1000;
      var x2 = (s.x2 || 0) * 1000, y2 = (s.y2 || 0) * 1000;
      var hitLn = document.createElementNS(NS, "line");
      hitLn.setAttribute("x1", x1.toFixed(1));
      hitLn.setAttribute("y1", y1.toFixed(1));
      hitLn.setAttribute("x2", x2.toFixed(1));
      hitLn.setAttribute("y2", y2.toFixed(1));
      hitLn.setAttribute("stroke", "transparent");
      hitLn.setAttribute("stroke-width", "14");
      hitLn.setAttribute("vector-effect", "non-scaling-stroke");
      if (idx != null) hitLn.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(hitLn);

      var ln = document.createElementNS(NS, "line");
      ln.setAttribute("x1", x1.toFixed(1));
      ln.setAttribute("y1", y1.toFixed(1));
      ln.setAttribute("x2", x2.toFixed(1));
      ln.setAttribute("y2", y2.toFixed(1));
      ln.setAttribute("stroke", col);
      ln.setAttribute("stroke-width", isSelected ? "3.6" : "2.4");
      ln.setAttribute("stroke-linecap", "round");
      ln.setAttribute("vector-effect", "non-scaling-stroke");
      if (idx != null) ln.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(ln);

      var ang = Math.atan2(y2 - y1, x2 - x1);
      var headLen = 24;
      var poly = document.createElementNS(NS, "polygon");
      poly.setAttribute("points", [
        x2.toFixed(1) + "," + y2.toFixed(1),
        (x2 - headLen * Math.cos(ang - 0.42)).toFixed(1) + "," + (y2 - headLen * Math.sin(ang - 0.42)).toFixed(1),
        (x2 - headLen * Math.cos(ang + 0.42)).toFixed(1) + "," + (y2 - headLen * Math.sin(ang + 0.42)).toFixed(1)
      ].join(" "));
      poly.setAttribute("fill", col);
      if (idx != null) poly.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(poly);
    } else if (s.tool === "rect") {
      var rx = Math.min(s.x || 0, (s.x || 0) + (s.w || 0)) * 1000;
      var ry = Math.min(s.y || 0, (s.y || 0) + (s.h || 0)) * 1000;
      var rw = Math.abs(s.w || 0) * 1000;
      var rh = Math.abs(s.h || 0) * 1000;
      var rc = document.createElementNS(NS, "rect");
      rc.setAttribute("x", rx.toFixed(1));
      rc.setAttribute("y", ry.toFixed(1));
      rc.setAttribute("width", Math.max(2, rw).toFixed(1));
      rc.setAttribute("height", Math.max(2, rh).toFixed(1));
      rc.setAttribute("fill", isSelected ? "rgba(240,193,74,0.10)" : "rgba(0,0,0,0)");
      rc.setAttribute("stroke", col);
      rc.setAttribute("stroke-width", isSelected ? "3.6" : "2.4");
      rc.setAttribute("vector-effect", "non-scaling-stroke");
      if (idx != null) rc.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(rc);
    } else if (s.tool === "text") {
      var tx = document.createElementNS(NS, "text");
      tx.setAttribute("x", ((s.x || 0) * 1000).toFixed(1));
      tx.setAttribute("y", ((s.y || 0) * 1000).toFixed(1));
      tx.setAttribute("fill", col);
      tx.setAttribute("font-size", String(Math.round(Math.max(28, (s.size || 0.045) * 1000))));
      tx.setAttribute("font-family", "sans-serif");
      tx.setAttribute("font-weight", "600");
      if (idx != null) tx.setAttribute("data-stroke-idx", String(idx));
      tx.textContent = s.text || "";
      g.appendChild(tx);
    }

    if (isSelected && idx != null) {
      var sb = strokeBox(s);
      var selRect = document.createElementNS(NS, "rect");
      selRect.setAttribute("x", (sb.x * 1000 - 4).toFixed(1));
      selRect.setAttribute("y", (sb.y * 1000 - 4).toFixed(1));
      selRect.setAttribute("width", (sb.w * 1000 + 8).toFixed(1));
      selRect.setAttribute("height", (sb.h * 1000 + 8).toFixed(1));
      selRect.setAttribute("fill", "none");
      selRect.setAttribute("stroke", "#f0c14a");
      selRect.setAttribute("stroke-width", "1.6");
      selRect.setAttribute("stroke-dasharray", "6 4");
      selRect.setAttribute("vector-effect", "non-scaling-stroke");
      selRect.setAttribute("pointer-events", "none");
      g.appendChild(selRect);

      var handles = s.tool === "arrow"
        ? [{ k: "start", x: s.x || 0, y: s.y || 0 }, { k: "end", x: s.x2 || 0, y: s.y2 || 0 }]
        : [
            { k: "nw", x: sb.x, y: sb.y },
            { k: "ne", x: sb.x + sb.w, y: sb.y },
            { k: "sw", x: sb.x, y: sb.y + sb.h },
            { k: "se", x: sb.x + sb.w, y: sb.y + sb.h }
          ];
      handles.forEach(function (h) {
        var hr = document.createElementNS(NS, "rect");
        hr.setAttribute("x", (h.x * 1000 - 11).toFixed(1));
        hr.setAttribute("y", (h.y * 1000 - 11).toFixed(1));
        hr.setAttribute("width", "22");
        hr.setAttribute("height", "22");
        hr.setAttribute("fill", "#ffffff");
        hr.setAttribute("stroke", "#0f172a");
        hr.setAttribute("stroke-width", "1.6");
        hr.setAttribute("vector-effect", "non-scaling-stroke");
        hr.setAttribute("data-resize-handle", h.k);
        hr.setAttribute("data-stroke-idx", String(idx));
        hr.style.cursor = "grab";
        g.appendChild(hr);
      });
    }
    return g;
  }

  function initPluginCollab() {
    if (typeof window.__step23PluginCollabCleanup === "function") {
      try { window.__step23PluginCollabCleanup(); } catch (e) {}
      window.__step23PluginCollabCleanup = null;
    }

    var root = document.querySelector("[data-plugin-collab]");
    if (!root) {
      window.__step23PluginAnnTool = "select";
      return;
    }

    var cleanups = [];
    function listenGlobal(target, type, fn, opts) {
      target.addEventListener(type, fn, opts);
      cleanups.push(function () { target.removeEventListener(type, fn, opts); });
    }

    var rawDataEl = root.querySelector("[data-plugin-collab-data]");
    var initialData = {};
    if (rawDataEl) {
      try { initialData = JSON.parse(rawDataEl.value || rawDataEl.textContent || "{}") || {}; } catch (e) { initialData = {}; }
    }

    var apiBase = initialData.api_base || root.getAttribute("data-api-base") || "";
    var targetId = initialData.target_id || root.getAttribute("data-target-id") || "";
    var canComment = !!initialData.can_comment;
    var signInHref = initialData.sign_in_href || "/auth/start";

    var comments = Array.isArray(initialData.comments) ? initialData.comments.slice() : [];
    var mediaByKey = {};
    var mediaLabelByKey = {};
    if (Array.isArray(initialData.media_annotations)) {
      initialData.media_annotations.forEach(function (ma) {
        if (!ma || !ma.media_key) return;
        mediaByKey[ma.media_key] = {
          media_key: ma.media_key,
          media_label: ma.media_label || "",
          strokes: Array.isArray(ma.strokes) ? ma.strokes.slice() : [],
          version: Number(ma.version || 0),
          updated_by: ma.updated_by || ""
        };
        if (ma.media_label) mediaLabelByKey[ma.media_key] = ma.media_label;
      });
    }

    var tool = "select";
    var color = "#ff2a2a";
    var selected = null; // { kind: "comment", id: string } | { kind: "stroke", mediaKey: string, idx: number }
    var lastDrawnMediaKey = "";
    var pendingTextSel = null;
    var activeInlinePinPop = null;
    var activeDetailPop = null;
    var drawerOpen = false;
    var saveQueue = [];
    var pumping = false;

    window.__step23PluginAnnTool = tool;

    function clearSoftNavCache() {
      if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
        window.__step23SoftNav.clearCache();
      }
    }

    function ensureMediaEntry(mediaKey, label) {
      if (!mediaByKey[mediaKey]) {
        mediaByKey[mediaKey] = {
          media_key: mediaKey,
          media_label: label || mediaLabelByKey[mediaKey] || mediaKey,
          strokes: [],
          version: 0,
          updated_by: ""
        };
      }
      if (label && !mediaByKey[mediaKey].media_label) {
        mediaByKey[mediaKey].media_label = label;
      }
      if (label) mediaLabelByKey[mediaKey] = label;
      return mediaByKey[mediaKey];
    }

    function totalStrokeCount() {
      var n = 0;
      Object.keys(mediaByKey).forEach(function (k) {
        if (mediaByKey[k] && Array.isArray(mediaByKey[k].strokes)) {
          n += mediaByKey[k].strokes.length;
        }
      });
      return n;
    }

    function pinsForMedia(mediaKey) {
      return comments.filter(function (c) {
        return c && c.anchor_kind === "media" && c.anchor_id === mediaKey;
      });
    }

    function findCommentByID(cid) {
      for (var i = 0; i < comments.length; i++) {
        if (comments[i] && comments[i].id === cid) return comments[i];
      }
      return null;
    }

    function setSectionOpen(el) {
      if (!el) return;
      var sec = el.closest ? el.closest("[data-lastlook-sec]") : null;
      if (sec && sec.classList.contains("is-collapsed")) {
        sec.classList.remove("is-collapsed");
        var head = sec.querySelector("[data-sec-toggle]");
        if (head) head.setAttribute("aria-expanded", "true");
      }
      var diffCard = el.closest ? el.closest("[data-diff-card]") : null;
      if (diffCard) {
        diffCard.hidden = false;
        if (diffCard.classList.contains("is-collapsed")) {
          diffCard.classList.remove("is-collapsed");
          var dHead = diffCard.querySelector("[data-diff-toggle]");
          if (dHead) dHead.setAttribute("aria-expanded", "true");
        }
      }
      var det = el.closest ? el.closest("details") : null;
      if (det) det.open = true;
    }

    // ---- Existing Task Prompt Copy & Task Toggle ----
    root.querySelectorAll(".js-copy-task-prompt").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var src = document.getElementById(btn.getAttribute("data-copy-prompt-id") || "");
        if (!src) return;
        var orig = btn.getAttribute("data-orig") || btn.textContent;
        btn.setAttribute("data-orig", orig);
        copyClip(src.value || src.textContent || "", function () {
          btn.textContent = "Copied!";
          setTimeout(function () { btn.textContent = orig; }, 1600);
        });
      });
    });

    var taskSel = root.querySelector("[data-comment-task-select]");
    var commentInput = root.querySelector("[data-comment-input]");
    root.querySelectorAll(".js-reply-task").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var tid = btn.getAttribute("data-reply-task") || "";
        if (taskSel) taskSel.value = tid;
        if (commentInput) {
          commentInput.focus();
          commentInput.scrollIntoView({ behavior: "smooth", block: "center" });
        }
      });
    });

    root.querySelectorAll("[data-task-toggle]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var tid = btn.getAttribute("data-task-toggle") || "";
        if (!tid || !apiBase || btn.disabled) return;
        var currentlyDone = btn.getAttribute("data-task-done") === "1";
        var nextDone = !currentlyDone;
        btn.disabled = true;
        fetch(apiBase + "/tasks/" + encodeURIComponent(tid), {
          method: "POST",
          headers: { "Content-Type": "application/json", "Accept": "application/json" },
          body: JSON.stringify({ target_id: targetId, done: nextDone })
        }).then(function (r) { return r.json().then(function (d) { return { ok: r.ok, data: d }; }); })
          .then(function (res) {
            btn.disabled = false;
            if (!res.ok || !res.data || !res.data.ok) return;
            clearSoftNavCache();
            var done = !!res.data.done;
            btn.setAttribute("data-task-done", done ? "1" : "0");
            btn.setAttribute("aria-pressed", done ? "true" : "false");
            btn.classList.toggle("is-done", done);
            var card = btn.closest("[data-collab-task]");
            if (card) card.classList.toggle("is-done", done);
            var icon = btn.querySelector(".plugin-task-check-icon");
            if (icon) icon.textContent = done ? "✓" : "○";
            var lbl = btn.querySelector("[data-task-toggle-label]");
            if (lbl) lbl.textContent = done ? "Done" : "Mark done";
            var meta = root.querySelector('[data-task-updated-meta="' + tid + '"]');
            if (meta) {
              if (res.data.updated_label) {
                meta.textContent = res.data.updated_label;
                meta.hidden = false;
              } else {
                meta.textContent = "";
                meta.hidden = true;
              }
            }
            var prog = root.querySelector("[data-collab-progress]");
            if (prog && typeof res.data.done_tasks === "number") {
              prog.textContent = res.data.done_tasks + " / " + res.data.total_tasks + " tasks done";
            }
          }).catch(function () { btn.disabled = false; });
      });
    });

    // ---- Popover Helpers ----
    function closeInlinePinPop() {
      if (activeInlinePinPop && activeInlinePinPop.parentNode) {
        activeInlinePinPop.parentNode.removeChild(activeInlinePinPop);
      }
      activeInlinePinPop = null;
      document.querySelectorAll(".entry-pin-dot.is-draft").forEach(function (d) {
        if (d.parentNode) d.parentNode.removeChild(d);
      });
    }

    function closeDetailPop() {
      if (activeDetailPop && activeDetailPop.parentNode) {
        activeDetailPop.parentNode.removeChild(activeDetailPop);
      }
      activeDetailPop = null;
    }

    // ---- Floating Text Selection Popover (matches Run Viewer #text-sel-pop) ----
    var textSelPopEl = document.createElement("div");
    textSelPopEl.className = "text-sel-pop plugin-text-sel-pop";
    textSelPopEl.setAttribute("data-ui-chrome", "1");
    textSelPopEl.hidden = true;

    var textSelTriggerBtn = document.createElement("button");
    textSelTriggerBtn.type = "button";
    textSelTriggerBtn.className = "text-sel-trigger";
    textSelTriggerBtn.textContent = "+ Comment on selection";
    textSelPopEl.appendChild(textSelTriggerBtn);

    var textSelFormEl = document.createElement("div");
    textSelFormEl.className = "text-sel-form";
    textSelFormEl.hidden = true;

    var textSelMetaEl = document.createElement("div");
    textSelMetaEl.className = "plugin-sel-section-meta";
    textSelFormEl.appendChild(textSelMetaEl);

    var textSelQuoteEl = document.createElement("div");
    textSelQuoteEl.className = "text-sel-quote";
    textSelFormEl.appendChild(textSelQuoteEl);

    var textSelInputEl = document.createElement("textarea");
    textSelInputEl.maxLength = 4000;
    textSelInputEl.rows = 2;
    textSelInputEl.placeholder = "Comment on selected text…";
    textSelInputEl.setAttribute("aria-label", "Comment on selected text");
    textSelFormEl.appendChild(textSelInputEl);

    var textSelErrEl = document.createElement("div");
    textSelErrEl.className = "plugin-sel-err";
    textSelErrEl.hidden = true;
    textSelFormEl.appendChild(textSelErrEl);

    var textSelActs = document.createElement("div");
    textSelActs.className = "inline-pin-actions";
    var textSelCancelBtn = document.createElement("button");
    textSelCancelBtn.type = "button";
    textSelCancelBtn.className = "ghost btn-xs";
    textSelCancelBtn.textContent = "Cancel";
    var textSelSaveBtn = document.createElement("button");
    textSelSaveBtn.type = "button";
    textSelSaveBtn.className = "btn-xs";
    textSelSaveBtn.textContent = "Comment";
    textSelActs.appendChild(textSelCancelBtn);
    textSelActs.appendChild(textSelSaveBtn);
    textSelFormEl.appendChild(textSelActs);
    textSelPopEl.appendChild(textSelFormEl);

    document.body.appendChild(textSelPopEl);
    cleanups.push(function () {
      closeInlinePinPop();
      closeDetailPop();
      if (textSelPopEl.parentNode) textSelPopEl.parentNode.removeChild(textSelPopEl);
      var hint = document.getElementById("plugin-text-pin-hint");
      if (hint && hint.parentNode) hint.parentNode.removeChild(hint);
    });

    var hintTimer = null;
    function flashHint(msg) {
      var hint = document.getElementById("plugin-text-pin-hint");
      if (!hint) {
        hint = document.createElement("div");
        hint.id = "plugin-text-pin-hint";
        hint.className = "text-pin-hint";
        hint.setAttribute("data-ui-chrome", "1");
        document.body.appendChild(hint);
      }
      hint.textContent = msg;
      hint.hidden = false;
      clearTimeout(hintTimer);
      hintTimer = setTimeout(function () { hint.hidden = true; }, 2400);
    }

    function closeTextSelPop() {
      textSelPopEl.hidden = true;
      textSelFormEl.hidden = true;
      textSelTriggerBtn.hidden = false;
      textSelInputEl.value = "";
      textSelErrEl.hidden = true;
      pendingTextSel = null;
    }

    function positionFloatingBox(boxEl, rect, estW, estH) {
      if (!boxEl || !rect) return;
      var vw = window.innerWidth || 1024;
      var vh = window.innerHeight || 768;
      var left = Math.round((rect.left + rect.right) / 2 - estW / 2);
      left = Math.max(10, Math.min(vw - estW - 10, left));
      var top = Math.round(rect.bottom + 8);
      if (top + estH > vh - 10) {
        top = Math.max(10, Math.round(rect.top - estH - 8));
      }
      boxEl.style.left = left + "px";
      boxEl.style.top = top + "px";
    }

    function openTextSelPop(selCtx, expandImmediately) {
      if (!selCtx) return;
      pendingTextSel = selCtx;
      var snippet = selCtx.selectedText.length > 150 ? (selCtx.selectedText.slice(0, 147) + "…") : selCtx.selectedText;
      textSelQuoteEl.textContent = "“" + snippet + "”";
      textSelMetaEl.textContent = selCtx.anchorLabel || "Document";
      textSelErrEl.hidden = true;
      textSelPopEl.hidden = false;
      if (expandImmediately) {
        textSelTriggerBtn.hidden = true;
        textSelFormEl.hidden = false;
        positionFloatingBox(textSelPopEl, selCtx.rect, 316, 178);
        textSelInputEl.value = "";
        textSelInputEl.focus();
      } else {
        textSelFormEl.hidden = true;
        textSelTriggerBtn.hidden = false;
        positionFloatingBox(textSelPopEl, selCtx.rect, 184, 34);
      }
    }

    // ---- Anchor Container Resolution for Text Selections ----
    function anchorInfoForElement(el) {
      var mainEl = document.querySelector("main") || document.body;
      if (!el || !mainEl.contains(el)) return null;

      var diffCard = el.closest && el.closest("[data-diff-card]");
      if (diffCard && mainEl.contains(diffCard)) {
        var file = diffCard.getAttribute("data-diff-file") || "";
        if (file) {
          return { el: diffCard, id: "diff:" + file, label: "Code · " + file };
        }
      }

      var findingCard = el.closest && el.closest(".lastlook-finding-card");
      if (findingCard && mainEl.contains(findingCard)) {
        var allCards = Array.prototype.slice.call(mainEl.querySelectorAll(".lastlook-finding-card"));
        var fIdx = allCards.indexOf(findingCard);
        var fh = findingCard.querySelector("h3");
        var fTitle = fh ? trimStr(fh.textContent) : ("Finding " + (fIdx + 1));
        return {
          el: findingCard,
          id: "finding:" + fIdx,
          label: "Finding · " + (fTitle.length > 48 ? fTitle.slice(0, 45) + "…" : fTitle)
        };
      }

      var slideCaption = el.closest && el.closest(".lastlook-slide-caption");
      if (slideCaption && mainEl.contains(slideCaption)) {
        var fig = slideCaption.closest(".lastlook-slide");
        var mk = fig ? (fig.getAttribute("data-media-key") || "") : "";
        var ml = fig ? (fig.getAttribute("data-slide-label") || "Visual Proof") : "Visual Proof";
        if (mk) {
          return { el: slideCaption, id: "caption:" + mk, label: "Caption · " + ml };
        }
      }

      var taskCard = el.closest && el.closest("[data-collab-task]");
      if (taskCard && mainEl.contains(taskCard)) {
        var tid = taskCard.getAttribute("data-collab-task") || "";
        if (tid) {
          return { el: taskCard, id: "task:" + tid, label: "Task · " + tid };
        }
      }

      var cur = el;
      while (cur && cur !== mainEl && cur !== document.body) {
        if (cur.id && cur.id !== "sec-plugin-collab") {
          var h = cur.querySelector("h1, h2, h3");
          var hText = h ? trimStr(h.textContent) : cur.id;
          return { el: cur, id: cur.id, label: hText.length > 60 ? hText.slice(0, 57) + "…" : hText };
        }
        if (cur.classList && cur.classList.contains("lastlook-hero")) {
          return { el: cur, id: "lastlook-hero", label: "Overview" };
        }
        cur = cur.parentElement;
      }

      return { el: mainEl, id: "doc-body", label: "Document" };
    }

    function resolveAnchorContainer(anchorID) {
      var mainEl = document.querySelector("main") || document.body;
      if (!anchorID || anchorID === "doc-body") return mainEl;
      if (anchorID === "lastlook-hero") {
        return mainEl.querySelector(".lastlook-hero") || mainEl;
      }
      if (anchorID.indexOf("diff:") === 0) {
        var file = anchorID.slice(5);
        var cards = mainEl.querySelectorAll("[data-diff-card]");
        for (var i = 0; i < cards.length; i++) {
          if (cards[i].getAttribute("data-diff-file") === file) return cards[i];
        }
      }
      if (anchorID.indexOf("finding:") === 0) {
        var fIdx = parseInt(anchorID.slice(8), 10);
        var fCards = mainEl.querySelectorAll(".lastlook-finding-card");
        if (!isNaN(fIdx) && fCards[fIdx]) return fCards[fIdx];
      }
      if (anchorID.indexOf("caption:") === 0) {
        var mk = anchorID.slice(8);
        var slides = mainEl.querySelectorAll(".lastlook-slide");
        for (var j = 0; j < slides.length; j++) {
          if (slides[j].getAttribute("data-media-key") === mk) {
            return slides[j].querySelector(".lastlook-slide-caption") || slides[j];
          }
        }
      }
      if (anchorID.indexOf("task:") === 0) {
        var tid = anchorID.slice(5);
        var tCards = mainEl.querySelectorAll("[data-collab-task]");
        for (var k = 0; k < tCards.length; k++) {
          if (tCards[k].getAttribute("data-collab-task") === tid) return tCards[k];
        }
      }
      var byId = document.getElementById(anchorID);
      if (byId && mainEl.contains(byId)) return byId;
      return mainEl;
    }

    function resolveTextSelectionContext() {
      if (!canComment || !window.getSelection) return null;
      var sel = window.getSelection();
      if (!sel || sel.rangeCount === 0 || sel.isCollapsed) return null;
      var rawText = String(sel.toString() || "");
      var cleaned = trimStr(rawText);
      if (!cleaned) return null;
      if (cleaned.length > 4000) cleaned = cleaned.slice(0, 4000);

      var range = sel.getRangeAt(0);
      var startEl = elementOfNode(range.startContainer);
      var endEl = elementOfNode(range.endContainer);
      var commonEl = elementOfNode(range.commonAncestorContainer);
      if (!startEl || !endEl || !commonEl) return null;

      var mainEl = document.querySelector("main");
      if (!mainEl || !mainEl.contains(startEl) || !mainEl.contains(endEl)) return null;

      var forbidden = "textarea, input, select, button, [data-ui-chrome], .plugin-ann-bar, .plugin-ann-drawer, .plugin-ann-popover, .plugin-comment-form, .plugin-comments-block, .text-sel-pop, .inline-pin-pop, .lastlook-toc, .mp-subbar, .lastlook-hero-actions, .lastlook-access-controls, .lastlook-subtoolbar, .lastlook-slider-thumbs, dialog";
      if ((startEl.closest && startEl.closest(forbidden)) || (endEl.closest && endEl.closest(forbidden))) {
        return null;
      }

      var aStart = anchorInfoForElement(startEl);
      var aEnd = anchorInfoForElement(endEl);
      var anchor = (aStart && aEnd && aStart.id === aEnd.id) ? aStart : anchorInfoForElement(commonEl);
      if (!anchor || !anchor.el) return null;

      var selStart = 0;
      var selEnd = 0;
      try {
        var mapped = collectDOMTextMap(anchor.el);
        if (anchor.el.contains(range.startContainer)) {
          var matchedNode = false;
          for (var si = 0; si < mapped.segs.length; si++) {
            if (mapped.segs[si].node === range.startContainer) {
              selStart = mapped.segs[si].start + range.startOffset;
              selEnd = selStart + rawText.length;
              matchedNode = true;
              break;
            }
          }
          if (!matchedNode) {
            var preRange = document.createRange();
            preRange.selectNodeContents(anchor.el);
            preRange.setEnd(range.startContainer, range.startOffset);
            selStart = preRange.toString().length;
            selEnd = selStart + rawText.length;
          }
        }
        if (selEnd <= selStart) {
          var span = findQuoteSpan(mapped.text, cleaned, 0);
          if (span) {
            selStart = span.start;
            selEnd = span.end;
          }
        }
      } catch (e) {
        selStart = 0;
        selEnd = 0;
      }

      var rect = range.getBoundingClientRect();
      if ((!rect || (!rect.width && !rect.height)) && range.getClientRects) {
        var rects = range.getClientRects();
        if (rects && rects.length) rect = rects[0];
      }
      if (!rect || (!rect.width && !rect.height)) {
        rect = anchor.el.getBoundingClientRect();
      }

      return {
        anchorID: anchor.id,
        anchorLabel: anchor.label,
        selectedText: cleaned,
        selectionStart: selStart,
        selectionEnd: selEnd,
        rect: {
          left: rect.left,
          top: rect.top,
          right: rect.right,
          bottom: rect.bottom,
          width: rect.width,
          height: rect.height
        }
      };
    }

    // ---- Apply / Clear DOM Text Highlights ----
    function clearAllTextHighlights() {
      var marks = document.querySelectorAll("mark.pin-quote-mark[data-plugin-comment-id]");
      var parents = [];
      for (var i = 0; i < marks.length; i++) {
        var mk = marks[i];
        var parent = mk.parentNode;
        if (!parent) continue;
        while (mk.firstChild) {
          parent.insertBefore(mk.firstChild, mk);
        }
        parent.removeChild(mk);
        if (parents.indexOf(parent) < 0) parents.push(parent);
      }
      parents.forEach(function (p) { try { p.normalize(); } catch (e) {} });
    }

    function applyAllTextHighlights() {
      clearAllTextHighlights();
      var byAnchor = {};
      comments.forEach(function (c) {
        if (!c || c.anchor_kind !== "text" || !c.selected_text) return;
        var aid = c.anchor_id || "doc-body";
        if (!byAnchor[aid]) byAnchor[aid] = [];
        byAnchor[aid].push(c);
      });

      Object.keys(byAnchor).forEach(function (aid) {
        var list = byAnchor[aid];
        var container = resolveAnchorContainer(aid);
        if (!container) return;
        var mapped = collectDOMTextMap(container);
        if (!mapped.text || !mapped.segs.length) return;

        var vLen = mapped.text.length;
        var tags = new Array(vLen);
        var anyHit = false;

        list.forEach(function (c) {
          var span = findQuoteSpan(mapped.text, c.selected_text, c.selection_start || 0);
          if (!span) return;
          for (var k = span.start; k < span.end && k < vLen; k++) {
            if (!tags[k]) tags[k] = [];
            tags[k].push(c);
            anyHit = true;
          }
        });
        if (!anyHit) return;

        function tagKey(arr) {
          if (!arr || !arr.length) return "";
          return arr.map(function (c) { return c.id; }).join(",");
        }

        mapped.segs.forEach(function (seg) {
          var nStart = seg.start, nEnd = seg.end;
          var touched = false;
          for (var c = nStart; c < nEnd; c++) {
            if (tags[c]) { touched = true; break; }
          }
          if (!touched || !seg.node.parentNode) return;
          var frag = document.createDocumentFragment();
          var txt = seg.node.nodeValue || "";
          var p = nStart;
          while (p < nEnd) {
            var curArr = tags[p] || null;
            var curKey = tagKey(curArr);
            var q = p + 1;
            while (q < nEnd && tagKey(tags[q] || null) === curKey) q++;
            var sliceTxt = txt.slice(p - nStart, q - nStart);
            if (!curArr) {
              frag.appendChild(document.createTextNode(sliceTxt));
            } else {
              var primary = curArr[curArr.length - 1];
              var isSel = !!(selected && selected.kind === "comment" && curArr.some(function (x) { return x.id === selected.id; }));
              var mk = document.createElement("mark");
              mk.className = "pin-quote-mark" + (isSel ? " is-selected" : "");
              mk.setAttribute("data-plugin-comment-id", primary.id);
              mk.setAttribute("data-plugin-comment-ids", curKey);
              mk.title = curArr.map(function (x) { return (x.author || "Reviewer") + ": " + (x.text || ""); }).join("\n");
              mk.textContent = sliceTxt;
              frag.appendChild(mk);
            }
            p = q;
          }
          seg.node.parentNode.replaceChild(frag, seg.node);
        });
      });
    }

    // ---- Media Annotation Save Queue (optimistic concurrency with If-Match) ----
    function enqueueMediaSave(mediaKey) {
      if (!canComment || !apiBase || !mediaKey) return Promise.resolve();
      var entry = ensureMediaEntry(mediaKey);
      var snap = {
        mediaKey: mediaKey,
        entry: entry,
        body: {
          target_id: targetId,
          media_key: mediaKey,
          media_label: entry.media_label || mediaLabelByKey[mediaKey] || "",
          strokes: JSON.parse(JSON.stringify(entry.strokes || []))
        }
      };
      var replaced = false;
      for (var i = 0; i < saveQueue.length; i++) {
        if (saveQueue[i].mediaKey === mediaKey) {
          saveQueue[i] = snap;
          replaced = true;
          break;
        }
      }
      if (!replaced) saveQueue.push(snap);
      if (!pumping) {
        pumping = true;
        return drainMediaQueue(0);
      }
      return Promise.resolve();
    }

    function drainMediaQueue(tries) {
      if (!saveQueue.length) {
        pumping = false;
        return Promise.resolve();
      }
      var snap = saveQueue.shift();
      var ver = snap.entry.version || 0;
      snap.body.version = ver;
      return fetch(apiBase + "/media-annotations", {
        method: "PUT",
        headers: {
          "Content-Type": "application/json",
          "Accept": "application/json",
          "If-Match": String(ver)
        },
        body: JSON.stringify(snap.body)
      }).then(function (res) {
        if (res.status === 412 && tries < 3) {
          return res.json().catch(function () { return {}; }).then(function (cur) {
            if (cur && typeof cur.version === "number") {
              snap.entry.version = cur.version;
            }
            var hasNewer = saveQueue.some(function (q) { return q.mediaKey === snap.mediaKey; });
            if (!hasNewer) saveQueue.unshift(snap);
            return drainMediaQueue(tries + 1);
          });
        }
        if (!res.ok) {
          pumping = false;
          return null;
        }
        return res.json().then(function (saved) {
          clearSoftNavCache();
          if (saved && saved.annotation) {
            snap.entry.version = saved.annotation.version || (ver + 1);
          } else {
            snap.entry.version = ver + 1;
          }
          return drainMediaQueue(0);
        });
      }).catch(function () {
        pumping = false;
      });
    }

    // ---- Comment API Helpers ----
    function postCommentRequest(payload) {
      return fetch(apiBase + "/comments", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Accept": "application/json" },
        body: JSON.stringify(payload)
      }).then(function (r) {
        return r.json().catch(function () { return {}; }).then(function (d) {
          return { ok: r.ok, status: r.status, data: d };
        });
      });
    }

    function normalizeCommentFromAPI(resData) {
      var c = resData.comment || {};
      return {
        id: c.id || "",
        org_id: c.org_id || "",
        plugin_id: c.plugin_id || "",
        target_id: c.target_id || targetId,
        task_id: c.task_id || "",
        anchor_kind: c.anchor_kind || "",
        anchor_id: c.anchor_id || "",
        anchor_label: c.anchor_label || "",
        selected_text: c.selected_text || "",
        selection_start: c.selection_start || 0,
        selection_end: c.selection_end || 0,
        x: typeof c.x === "number" ? c.x : 0,
        y: typeof c.y === "number" ? c.y : 0,
        author: c.author || "",
        author_kind: c.author_kind || "human",
        author_badge: resData.author_badge || (c.author_kind === "mcp" ? "MCP" : "Human"),
        author_pill_cls: resData.author_pill_cls || (c.author_kind === "mcp" ? "is-mcp" : "is-human"),
        text: c.text || "",
        created_at: c.created_at || "",
        created_display: resData.created_display || "just now",
        can_delete: resData.can_delete !== false
      };
    }

    function deleteCommentByID(cid) {
      if (!cid || !apiBase) return Promise.resolve(false);
      var url = apiBase + "/comments/" + encodeURIComponent(cid) + "?target_id=" + encodeURIComponent(targetId);
      return fetch(url, { method: "DELETE", headers: { "Accept": "application/json" } })
        .then(function (r) {
          if (!r.ok) return false;
          clearSoftNavCache();
          var prev = findCommentByID(cid);
          comments = comments.filter(function (c) { return c && c.id !== cid; });
          if (selected && selected.kind === "comment" && selected.id === cid) {
            selected = null;
          }
          closeDetailPop();
          renderCommentsThread();
          applyAllTextHighlights();
          if (prev && prev.anchor_kind === "media" && prev.anchor_id) {
            renderMediaKey(prev.anchor_id);
          }
          syncAllCountersAndUI();
          return true;
        }).catch(function () { return false; });
    }

    // ---- Detail Popover on Click (for Text Highlights & Image Pins) ----
    function openDetailPopoverForComments(anchorRect, itemList, replyAnchor) {
      closeDetailPop();
      if (!itemList || !itemList.length) return;
      var pop = document.createElement("div");
      pop.className = "plugin-ann-popover";
      pop.setAttribute("data-ui-chrome", "1");

      var head = document.createElement("div");
      head.className = "plugin-ann-popover-head";
      var headTitle = document.createElement("strong");
      var first = itemList[0];
      headTitle.textContent = first.anchor_label || (first.anchor_kind === "media" ? "Pinned Comment" : "Text Comment");
      head.appendChild(headTitle);

      var closeBtn = document.createElement("button");
      closeBtn.type = "button";
      closeBtn.className = "ghost btn-2xs";
      closeBtn.textContent = "✕";
      closeBtn.setAttribute("aria-label", "Close comment popover");
      closeBtn.addEventListener("click", function (ev) { ev.stopPropagation(); closeDetailPop(); });
      head.appendChild(closeBtn);
      pop.appendChild(head);

      if (first.anchor_kind === "text" && first.selected_text) {
        var qEl = document.createElement("div");
        qEl.className = "pin-quote-chip";
        var qTxt = first.selected_text.length > 140 ? (first.selected_text.slice(0, 137) + "…") : first.selected_text;
        qEl.textContent = "“" + qTxt + "”";
        pop.appendChild(qEl);
      }

      var bodyList = document.createElement("div");
      bodyList.className = "plugin-ann-popover-list";
      itemList.forEach(function (c) {
        var row = document.createElement("div");
        row.className = "plugin-ann-popover-item";
        var meta = document.createElement("div");
        meta.className = "plugin-ann-popover-meta";
        var left = document.createElement("span");
        left.className = "plugin-comment-author-row";
        var auth = document.createElement("strong");
        auth.textContent = c.author || "";
        left.appendChild(auth);
        var pill = document.createElement("span");
        pill.className = "plugin-author-pill " + (c.author_pill_cls || (c.author_kind === "mcp" ? "is-mcp" : "is-human"));
        pill.textContent = c.author_badge || (c.author_kind === "mcp" ? "MCP" : "Human");
        left.appendChild(pill);
        if (c.created_display) {
          var dt = document.createElement("span");
          dt.className = "muted";
          dt.textContent = c.created_display;
          left.appendChild(dt);
        }
        meta.appendChild(left);
        if (c.can_delete) {
          var del = document.createElement("button");
          del.type = "button";
          del.className = "ghost btn-2xs danger-ghost";
          del.textContent = "Delete";
          del.addEventListener("click", function (ev) {
            ev.stopPropagation();
            del.disabled = true;
            deleteCommentByID(c.id);
          });
          meta.appendChild(del);
        }
        row.appendChild(meta);
        var txt = document.createElement("p");
        txt.className = "plugin-comment-body";
        txt.textContent = c.text || "";
        row.appendChild(txt);
        bodyList.appendChild(row);
      });
      pop.appendChild(bodyList);

      if (canComment && replyAnchor) {
        var replyForm = document.createElement("form");
        replyForm.className = "plugin-ann-reply-form";
        var replyIn = document.createElement("textarea");
        replyIn.rows = 2;
        replyIn.maxLength = 4000;
        replyIn.placeholder = "Reply on this annotation…";
        replyIn.setAttribute("aria-label", "Reply on this annotation");
        var replyActs = document.createElement("div");
        replyActs.className = "inline-pin-actions";
        var threadLink = document.createElement("button");
        threadLink.type = "button";
        threadLink.className = "ghost btn-xs";
        threadLink.textContent = "View in thread";
        threadLink.addEventListener("click", function (ev) {
          ev.stopPropagation();
          closeDetailPop();
          scrollToThreadComment(first.id);
        });
        var replyBtn = document.createElement("button");
        replyBtn.type = "submit";
        replyBtn.className = "btn-xs";
        replyBtn.textContent = "Reply";
        replyActs.appendChild(threadLink);
        replyActs.appendChild(replyBtn);
        replyForm.appendChild(replyIn);
        replyForm.appendChild(replyActs);

        function doReply() {
          var val = trimStr(replyIn.value);
          if (!val || replyBtn.disabled) return;
          replyBtn.disabled = true;
          var payload = {
            target_id: targetId,
            text: val,
            anchor_kind: replyAnchor.anchor_kind,
            anchor_id: replyAnchor.anchor_id,
            anchor_label: replyAnchor.anchor_label,
            selected_text: replyAnchor.selected_text || "",
            selection_start: replyAnchor.selection_start || 0,
            selection_end: replyAnchor.selection_end || 0,
            x: replyAnchor.x || 0,
            y: replyAnchor.y || 0
          };
          postCommentRequest(payload).then(function (res) {
            replyBtn.disabled = false;
            if (!res.ok || !res.data || !res.data.comment) return;
            clearSoftNavCache();
            var saved = normalizeCommentFromAPI(res.data);
            comments.push(saved);
            selected = { kind: "comment", id: saved.id };
            renderCommentsThread();
            if (saved.anchor_kind === "text") applyAllTextHighlights();
            if (saved.anchor_kind === "media") renderMediaKey(saved.anchor_id);
            syncAllCountersAndUI();
            var nextList = itemList.concat([saved]);
            openDetailPopoverForComments(anchorRect, nextList, replyAnchor);
          }).catch(function () { replyBtn.disabled = false; });
        }
        replyForm.addEventListener("submit", function (ev) { ev.preventDefault(); doReply(); });
        replyIn.addEventListener("keydown", function (ke) {
          if (ke.key === "Escape") { ke.preventDefault(); closeDetailPop(); }
          else if (ke.key === "Enter" && !ke.shiftKey) { ke.preventDefault(); doReply(); }
        });
        pop.appendChild(replyForm);
      }

      pop.addEventListener("click", function (ev) { ev.stopPropagation(); });
      var openDlg = document.querySelector("dialog[open]");
      (openDlg || document.body).appendChild(pop);
      positionFloatingBox(pop, anchorRect, 320, 230);
      activeDetailPop = pop;
    }

    function scrollToThreadComment(cid) {
      var item = root.querySelector('.plugin-comment-item[data-comment-id="' + cid + '"]');
      if (item) {
        item.scrollIntoView({ behavior: "smooth", block: "center" });
        item.classList.add("is-highlighted");
        setTimeout(function () { item.classList.remove("is-highlighted"); }, 1600);
      } else {
        root.scrollIntoView({ behavior: "smooth", block: "start" });
      }
    }

    // ---- Jump to any Text Comment, Media Pin, or Drawn Shape ----
    function jumpToComment(c) {
      if (!c) return;
      selected = { kind: "comment", id: c.id };
      syncAllCountersAndUI();
      if (c.anchor_kind === "text") {
        applyAllTextHighlights();
        var container = resolveAnchorContainer(c.anchor_id || "doc-body");
        if (container) setSectionOpen(container);
        var mk = document.querySelector('mark.pin-quote-mark[data-plugin-comment-id="' + c.id + '"]');
        if (!mk) {
          var allMks = document.querySelectorAll("mark.pin-quote-mark[data-plugin-comment-ids]");
          for (var i = 0; i < allMks.length; i++) {
            var ids = (allMks[i].getAttribute("data-plugin-comment-ids") || "").split(",");
            if (ids.indexOf(c.id) >= 0) { mk = allMks[i]; break; }
          }
        }
        if (mk) {
          setSectionOpen(mk);
          mk.scrollIntoView({ behavior: "smooth", block: "center" });
          setTimeout(function () {
            openDetailPopoverForComments(mk.getBoundingClientRect(), [c], c);
          }, 260);
        } else if (container) {
          container.scrollIntoView({ behavior: "smooth", block: "center" });
        }
        return;
      }
      if (c.anchor_kind === "media" && c.anchor_id) {
        jumpToMedia(c.anchor_id, function (stage) {
          renderMediaKey(c.anchor_id);
          var dot = stage ? stage.querySelector('.entry-pin-dot[data-comment-id="' + c.id + '"]') : null;
          if (dot) {
            setTimeout(function () {
              openDetailPopoverForComments(dot.getBoundingClientRect(), [c], c);
            }, 260);
          }
        });
        return;
      }
      scrollToThreadComment(c.id);
    }

    function jumpToMedia(mediaKey, onReady) {
      var stage = null;
      if (window.__step23LastLookVisual && typeof window.__step23LastLookVisual.goToMediaKey === "function") {
        window.__step23LastLookVisual.goToMediaKey(mediaKey);
      }
      var stages = document.querySelectorAll('.plugin-media-stage[data-media-stage-key]');
      for (var i = 0; i < stages.length; i++) {
        if (stages[i].getAttribute("data-media-stage-key") !== mediaKey) continue;
        if (stages[i].closest("dialog")) continue;
        var parentPane = stages[i].closest("[data-visual-pane]");
        if (parentPane && parentPane.hidden) continue;
        stage = stages[i];
        break;
      }
      if (!stage) {
        for (var j = 0; j < stages.length; j++) {
          if (stages[j].getAttribute("data-media-stage-key") === mediaKey && !stages[j].closest("dialog")) {
            stage = stages[j];
            break;
          }
        }
      }
      if (stage) {
        setSectionOpen(stage);
        stage.scrollIntoView({ behavior: "smooth", block: "center" });
      }
      if (typeof onReady === "function") onReady(stage);
    }

    // ---- Media Surfaces (Images, Diagrams, Lightbox) ----
    function deriveMediaKeyForElement(el, idx) {
      if (!el) return "img:" + idx;
      var explicit = el.getAttribute("data-media-key");
      if (explicit) return explicit;
      var carrier = el.closest && el.closest("[data-media-key]");
      if (carrier) return carrier.getAttribute("data-media-key");
      if (el.classList && el.classList.contains("lastlook-diagram-inner")) {
        return idx === 0 ? "diagram" : ("diagram:" + idx);
      }
      var src = el.getAttribute("data-full-src") || el.getAttribute("data-raw-src") || el.getAttribute("src") || "";
      if (src) {
        var clean = src.split("?")[0].replace(/^https?:\/\/[^/]+/, "");
        if (clean.length > 120) clean = clean.slice(clean.length - 120);
        return "img:" + clean;
      }
      return "img:" + idx;
    }

    function deriveMediaLabelForElement(el, fallback) {
      if (!el) return fallback || "Image";
      var lbl = el.getAttribute("data-media-label") || el.getAttribute("alt") || "";
      if (!lbl && el.closest) {
        var c = el.closest("[data-media-label], [data-slide-label]");
        if (c) lbl = c.getAttribute("data-media-label") || c.getAttribute("data-slide-label") || "";
      }
      if (!lbl && el.classList && el.classList.contains("lastlook-diagram-inner")) {
        lbl = "Diagram";
      }
      return trimStr(lbl) || fallback || "Image";
    }

    function wrapInMediaStage(el, mediaKey, mediaLabel) {
      if (!el || !el.parentNode) return null;
      var stage = el.parentElement;
      if (!stage || !stage.classList.contains("plugin-media-stage")) {
        stage = document.createElement("div");
        stage.className = "plugin-media-stage entry-surface";
        if (el.tagName && el.tagName.toUpperCase() === "SVG") {
          stage.classList.add("is-diagram-stage");
        }
        el.parentNode.insertBefore(stage, el);
        stage.appendChild(el);
      }
      stage.setAttribute("data-media-stage-key", mediaKey);
      stage.setAttribute("data-media-stage-label", mediaLabel);
      if (mediaLabel) mediaLabelByKey[mediaKey] = mediaLabel;
      bindMediaStage(stage);
      return stage;
    }

    function discoverMediaSurfaces() {
      var mainEl = document.querySelector("main") || document.body;
      var diagIdx = 0;
      mainEl.querySelectorAll(".lastlook-diagram-inner").forEach(function (inner) {
        var svg = inner.querySelector("svg");
        if (!svg) return;
        var key = inner.getAttribute("data-media-key") || (diagIdx === 0 ? "diagram" : ("diagram:" + diagIdx));
        var label = deriveMediaLabelForElement(inner, "Diagram");
        diagIdx++;
        wrapInMediaStage(svg, key, label);
      });

      var imgIdx = 0;
      mainEl.querySelectorAll("img").forEach(function (im) {
        if (im.closest(".lastlook-slider-thumbs, .lastlook-compare-stage, .topbar, .mp-subbar, [data-ui-chrome], dialog")) return;
        if (im.classList && (im.classList.contains("avatar") || im.classList.contains("brand-mark"))) return;
        if (im.hasAttribute("data-lb-img") || im.id === "lore-lb-img" || im.id === "tf-visual-lightbox-img") return;
        var key = deriveMediaKeyForElement(im, imgIdx);
        var label = deriveMediaLabelForElement(im, "Screenshot " + (imgIdx + 1));
        imgIdx++;
        wrapInMediaStage(im, key, label);
      });

      // LastLook Lightbox image surface (dynamically bound to active slide)
      var lbImg = document.querySelector("#lastlook-lightbox [data-lb-img]");
      if (lbImg) {
        var firstSlide = document.querySelector(".lastlook-slide.is-active") || document.querySelector(".lastlook-slide");
        var lbKey = firstSlide ? (firstSlide.getAttribute("data-media-key") || "vp:0") : "vp:0";
        var lbLabel = firstSlide ? (firstSlide.getAttribute("data-slide-label") || "Visual Proof") : "Visual Proof";
        var lbStage = wrapInMediaStage(lbImg, lbKey, lbLabel);
        if (lbStage) lbStage.setAttribute("data-lightbox-stage", "1");
      }

      // Mount synchronized toolbar inside LastLook Lightbox
      var lbToolsSlot = document.querySelector("#lastlook-lightbox [data-lb-tools]");
      if (lbToolsSlot && !lbToolsSlot.hasAttribute("data-lb-tools-mounted")) {
        lbToolsSlot.setAttribute("data-lb-tools-mounted", "1");
        lbToolsSlot.appendChild(buildToolsStrip(true));
      }

      renderAllMediaSurfaces();
    }

    function bindMediaStage(stage) {
      if (!stage || stage._pluginAnnBound) return;
      stage._pluginAnnBound = true;

      var draft = null;
      var draftEl = null;
      var dragState = null;

      function stageKey() { return stage.getAttribute("data-media-stage-key") || ""; }
      function stageLabel() { return stage.getAttribute("data-media-stage-label") || "Image"; }
      function relPos(ev) {
        var r = stage.getBoundingClientRect();
        return [
          clamp01((ev.clientX - r.left) / (r.width || 1)),
          clamp01((ev.clientY - r.top) / (r.height || 1))
        ];
      }

      stage.addEventListener("pointerdown", function (ev) {
        if (!canComment) return;
        if (ev.button && ev.button !== 0) return;
        if (ev.target && ev.target.closest && ev.target.closest("button, a, textarea, input, .inline-pin-pop, .plugin-ann-popover")) return;

        var mk = stageKey();
        if (!mk) return;

        // Handle stroke drag / resize in Select mode
        if (tool === "select") {
          var handleEl = ev.target && ev.target.closest ? ev.target.closest("[data-resize-handle]") : null;
          var strokeEl = ev.target && ev.target.closest ? ev.target.closest("[data-stroke-idx]") : null;
          if (handleEl || strokeEl) {
            var sIdx = Number((handleEl || strokeEl).getAttribute("data-stroke-idx"));
            var entry = ensureMediaEntry(mk, stageLabel());
            if (!isNaN(sIdx) && entry.strokes[sIdx]) {
              ev.preventDefault();
              ev.stopPropagation();
              closeDetailPop();
              closeInlinePinPop();
              selected = { kind: "stroke", mediaKey: mk, idx: sIdx };
              lastDrawnMediaKey = mk;
              var p0 = relPos(ev);
              dragState = {
                mode: handleEl ? "resize" : "move",
                handle: handleEl ? handleEl.getAttribute("data-resize-handle") : "",
                mediaKey: mk,
                idx: sIdx,
                origin: JSON.parse(JSON.stringify(entry.strokes[sIdx])),
                p0: p0,
                moved: false
              };
              try { stage.setPointerCapture(ev.pointerId); } catch (e) {}
              renderMediaKey(mk);
              syncAllCountersAndUI();
              return;
            }
          }
          // Clicking empty space on the fullscreen lightbox image opens the pin composer, just like the run viewer stage.
          if (stage.getAttribute("data-lightbox-stage") === "1") {
            ev.preventDefault();
            ev.stopPropagation();
            openInlinePinComposer(stage, mk, stageLabel(), relPos(ev));
          }
          return;
        }

        ev.preventDefault();
        ev.stopPropagation();
        closeDetailPop();

        var p = relPos(ev);
        if (tool === "pin") {
          openInlinePinComposer(stage, mk, stageLabel(), p);
          return;
        }

        closeInlinePinPop();
        try { stage.setPointerCapture(ev.pointerId); } catch (e) {}
        if (tool === "pen") {
          draft = { tool: "pen", color: color, points: [p, p] };
        } else {
          draft = { tool: tool, color: color, x: p[0], y: p[1], x2: p[0], y2: p[1], w: 0, h: 0 };
        }
        var svg = stage.querySelector(".entry-ink-svg");
        if (svg) {
          draftEl = svgStrokeElement(draft, null, false);
          svg.appendChild(draftEl);
        }
      });

      stage.addEventListener("pointermove", function (ev) {
        if (dragState) {
          var entry = ensureMediaEntry(dragState.mediaKey);
          if (!entry.strokes[dragState.idx]) return;
          var curP = relPos(ev);
          var dx = curP[0] - dragState.p0[0];
          var dy = curP[1] - dragState.p0[1];
          if (Math.abs(dx) > 0.002 || Math.abs(dy) > 0.002) dragState.moved = true;
          if (dragState.mode === "resize") {
            entry.strokes[dragState.idx] = applyResize(dragState.origin, dragState.handle, curP);
          } else {
            var copy = JSON.parse(JSON.stringify(dragState.origin));
            translateStroke(copy, dx, dy);
            entry.strokes[dragState.idx] = copy;
          }
          renderMediaKey(dragState.mediaKey);
          return;
        }
        if (!draft) return;
        var q = relPos(ev);
        if (draft.tool === "pen") {
          var lastPt = draft.points[draft.points.length - 1];
          if (!lastPt || Math.abs(q[0] - lastPt[0]) > 0.0015 || Math.abs(q[1] - lastPt[1]) > 0.0015) {
            if (draft.points.length < 3990) draft.points.push(q);
          }
        } else if (draft.tool === "rect") {
          draft.w = q[0] - draft.x;
          draft.h = q[1] - draft.y;
        } else {
          draft.x2 = q[0];
          draft.y2 = q[1];
        }
        var svg = stage.querySelector(".entry-ink-svg");
        if (svg) {
          if (draftEl && draftEl.parentNode === svg) svg.removeChild(draftEl);
          draftEl = svgStrokeElement(draft, null, false);
          svg.appendChild(draftEl);
        }
      });

      stage.addEventListener("pointerup", function (ev) {
        if (dragState) {
          var ds = dragState;
          dragState = null;
          if (ds.moved) {
            enqueueMediaSave(ds.mediaKey);
          }
          return;
        }
        if (!draft) return;
        ev.stopPropagation();
        var committed = draft;
        draft = null;
        if (draftEl && draftEl.parentNode) draftEl.parentNode.removeChild(draftEl);
        draftEl = null;

        if (committed.tool === "rect") {
          if (committed.w < 0) { committed.x += committed.w; committed.w = -committed.w; }
          if (committed.h < 0) { committed.y += committed.h; committed.h = -committed.h; }
          if (committed.w < 0.004 && committed.h < 0.004) return;
        } else if (committed.tool === "arrow") {
          if (Math.abs(committed.x2 - committed.x) < 0.004 && Math.abs(committed.y2 - committed.y) < 0.004) return;
        }

        committed.id = newID();
        var mk = stageKey();
        var lbl = stageLabel();
        var entry = ensureMediaEntry(mk, lbl);
        entry.strokes.push(committed);
        lastDrawnMediaKey = mk;
        selected = { kind: "stroke", mediaKey: mk, idx: entry.strokes.length - 1 };
        renderMediaKey(mk);
        syncAllCountersAndUI();
        enqueueMediaSave(mk);
      });

      stage.addEventListener("pointercancel", function () {
        dragState = null;
        draft = null;
        if (draftEl && draftEl.parentNode) draftEl.parentNode.removeChild(draftEl);
        draftEl = null;
      });
    }

    function openInlinePinComposer(stage, mediaKey, mediaLabel, p) {
      closeInlinePinPop();
      closeDetailPop();

      var pinWrap = stage.querySelector(".entry-pins-overlay");
      var existingCount = pinsForMedia(mediaKey).length;
      if (pinWrap) {
        var draftDot = document.createElement("span");
        draftDot.className = "entry-pin-dot is-draft";
        draftDot.style.left = (clamp01(p[0]) * 100) + "%";
        draftDot.style.top = (clamp01(p[1]) * 100) + "%";
        draftDot.textContent = String(existingCount + 1);
        pinWrap.appendChild(draftDot);
      }

      var pop = document.createElement("div");
      pop.className = "inline-pin-pop";
      pop.setAttribute("data-ui-chrome", "1");

      var ta = document.createElement("textarea");
      ta.placeholder = "Add pinned comment…";
      ta.maxLength = 4000;
      ta.rows = 2;
      ta.setAttribute("aria-label", "Pinned comment");

      var errEl = document.createElement("div");
      errEl.className = "plugin-sel-err";
      errEl.hidden = true;

      var acts = document.createElement("div");
      acts.className = "inline-pin-actions";
      var cancelBtn = document.createElement("button");
      cancelBtn.type = "button";
      cancelBtn.className = "ghost btn-xs";
      cancelBtn.textContent = "Cancel";
      var saveBtn = document.createElement("button");
      saveBtn.type = "button";
      saveBtn.className = "btn-xs";
      saveBtn.setAttribute("data-inline-pin-save", "1");
      saveBtn.textContent = "Pin";

      function submitPin() {
        var val = trimStr(ta.value);
        if (!val) { closeInlinePinPop(); return; }
        if (saveBtn.disabled) return;
        saveBtn.disabled = true;
        errEl.hidden = true;
        postCommentRequest({
          target_id: targetId,
          text: val,
          anchor_kind: "media",
          anchor_id: mediaKey,
          anchor_label: mediaLabel,
          x: clamp01(p[0]),
          y: clamp01(p[1])
        }).then(function (res) {
          saveBtn.disabled = false;
          if (!res.ok || !res.data || !res.data.comment) {
            errEl.textContent = (res.data && res.data.error) ? res.data.error : "Could not save pin.";
            errEl.hidden = false;
            return;
          }
          clearSoftNavCache();
          var saved = normalizeCommentFromAPI(res.data);
          comments.push(saved);
          selected = { kind: "comment", id: saved.id };
          closeInlinePinPop();
          renderMediaKey(mediaKey);
          renderCommentsThread();
          syncAllCountersAndUI();
        }).catch(function () {
          saveBtn.disabled = false;
          errEl.textContent = "Network error saving pin.";
          errEl.hidden = false;
        });
      }

      cancelBtn.addEventListener("click", function (ev) { ev.stopPropagation(); closeInlinePinPop(); });
      saveBtn.addEventListener("click", function (ev) { ev.stopPropagation(); submitPin(); });
      ta.addEventListener("keydown", function (ke) {
        if (ke.key === "Escape") { ke.preventDefault(); closeInlinePinPop(); }
        else if (ke.key === "Enter" && !ke.shiftKey) { ke.preventDefault(); submitPin(); }
      });

      acts.appendChild(cancelBtn);
      acts.appendChild(saveBtn);
      pop.appendChild(ta);
      pop.appendChild(errEl);
      pop.appendChild(acts);
      pop.addEventListener("click", function (ev) { ev.stopPropagation(); });
      pop.addEventListener("pointerdown", function (ev) { ev.stopPropagation(); });

      stage.appendChild(pop);
      var surfW = stage.clientWidth || 320;
      var surfH = stage.clientHeight || 220;
      var popW = pop.offsetWidth || 244;
      var popH = pop.offsetHeight || 120;
      var maxLeft = Math.max(4, surfW - popW - 4);
      var maxTop = Math.max(4, surfH - popH - 4);
      pop.style.left = Math.round(Math.max(4, Math.min(maxLeft, p[0] * surfW))) + "px";
      pop.style.top = Math.round(Math.max(4, Math.min(maxTop, (p[1] + 0.04) * surfH))) + "px";
      activeInlinePinPop = pop;
      ta.focus();
    }

    function renderStage(stage) {
      if (!stage) return;
      var mk = stage.getAttribute("data-media-stage-key") || "";
      if (!mk) return;
      stage.classList.toggle("is-drawing-tool", !!(canComment && tool !== "select"));

      var svg = stage.querySelector(".entry-ink-svg");
      if (!svg) {
        svg = document.createElementNS(NS, "svg");
        svg.setAttribute("viewBox", "0 0 1000 1000");
        svg.setAttribute("preserveAspectRatio", "none");
        stage.appendChild(svg);
      }
      svg.setAttribute("class", "entry-ink-svg" + (tool === "select" ? " is-selectable" : ""));
      while (svg.firstChild) svg.removeChild(svg.firstChild);

      var entry = mediaByKey[mk];
      var strokes = (entry && Array.isArray(entry.strokes)) ? entry.strokes : [];
      strokes.forEach(function (s, si) {
        var isSel = !!(selected && selected.kind === "stroke" && selected.mediaKey === mk && selected.idx === si);
        svg.appendChild(svgStrokeElement(s, si, isSel));
      });

      var pinWrap = stage.querySelector(".entry-pins-overlay");
      if (!pinWrap) {
        pinWrap = document.createElement("div");
        pinWrap.className = "entry-pins-overlay";
        stage.appendChild(pinWrap);
      }
      pinWrap.textContent = "";
      var mediaPins = pinsForMedia(mk);
      mediaPins.forEach(function (pin, pi) {
        var btn = document.createElement("button");
        btn.type = "button";
        var isSel = !!(selected && selected.kind === "comment" && selected.id === pin.id);
        btn.className = "entry-pin-dot" + (isSel ? " is-selected" : "");
        btn.setAttribute("data-comment-id", pin.id);
        btn.setAttribute("data-pin-idx", String(pi));
        btn.style.left = (clamp01(pin.x) * 100) + "%";
        btn.style.top = (clamp01(pin.y) * 100) + "%";
        btn.title = "#" + (pi + 1) + " · " + (pin.author || "Reviewer") + ": " + (pin.text || "");
        btn.textContent = String(pi + 1);
        btn.addEventListener("click", function (ev) {
          ev.stopPropagation();
          ev.preventDefault();
          selected = { kind: "comment", id: pin.id };
          renderMediaKey(mk);
          syncAllCountersAndUI();
          openDetailPopoverForComments(btn.getBoundingClientRect(), [pin], pin);
        });
        pinWrap.appendChild(btn);
      });
    }

    function renderMediaKey(mediaKey) {
      document.querySelectorAll('.plugin-media-stage[data-media-stage-key]').forEach(function (st) {
        if (st.getAttribute("data-media-stage-key") === mediaKey) {
          renderStage(st);
        }
      });
      syncThumbnailBadges();
    }

    function renderAllMediaSurfaces() {
      document.querySelectorAll('.plugin-media-stage[data-media-stage-key]').forEach(renderStage);
      syncThumbnailBadges();
    }

    function syncThumbnailBadges() {
      document.querySelectorAll("[data-thumb-media-key]").forEach(function (tb) {
        var mk = tb.getAttribute("data-thumb-media-key") || "";
        var pinCnt = pinsForMedia(mk).length;
        var strokeCnt = (mediaByKey[mk] && mediaByKey[mk].strokes) ? mediaByKey[mk].strokes.length : 0;
        var total = pinCnt + strokeCnt;
        var badge = tb.querySelector(".lastlook-thumb-ann-badge");
        if (total > 0) {
          if (!badge) {
            badge = document.createElement("em");
            badge.className = "lastlook-thumb-ann-badge";
            tb.appendChild(badge);
          }
          badge.textContent = String(total);
          badge.title = pinCnt + " pin(s), " + strokeCnt + " drawing(s)";
        } else if (badge && badge.parentNode) {
          badge.parentNode.removeChild(badge);
        }
      });
    }

    // ---- Annotation Studio Toolbar & Comments/Shapes Drawer ----
    var allToolStrips = [];
    var drawerEl = null;
    var drawerListEl = null;

    function setTool(nextTool) {
      tool = nextTool || "select";
      window.__step23PluginAnnTool = tool;
      closeInlinePinPop();
      allToolStrips.forEach(function (strip) {
        strip.querySelectorAll("[data-tool]").forEach(function (b) {
          b.setAttribute("aria-pressed", b.getAttribute("data-tool") === tool ? "true" : "false");
        });
      });
      renderAllMediaSurfaces();
      if (tool === "pin" && canComment) {
        var curSel = resolveTextSelectionContext() || pendingTextSel;
        if (curSel) {
          openTextSelPop(curSel, true);
        } else {
          flashHint("Click any image or diagram to pin, or highlight any text to comment");
        }
      }
    }

    function setColor(nextColor) {
      color = nextColor || "#ff2a2a";
      allToolStrips.forEach(function (strip) {
        strip.querySelectorAll(".swatch").forEach(function (s) {
          s.setAttribute("aria-pressed", s.getAttribute("data-color") === color ? "true" : "false");
        });
      });
    }

    function undoLastStroke() {
      if (!canComment) return;
      var mk = "";
      if (selected && selected.kind === "stroke" && mediaByKey[selected.mediaKey] && mediaByKey[selected.mediaKey].strokes.length) {
        mk = selected.mediaKey;
      } else if (lastDrawnMediaKey && mediaByKey[lastDrawnMediaKey] && mediaByKey[lastDrawnMediaKey].strokes.length) {
        mk = lastDrawnMediaKey;
      } else {
        var keys = Object.keys(mediaByKey);
        for (var i = keys.length - 1; i >= 0; i--) {
          if (mediaByKey[keys[i]] && mediaByKey[keys[i]].strokes.length) {
            mk = keys[i];
            break;
          }
        }
      }
      if (!mk) return;
      var entry = mediaByKey[mk];
      entry.strokes.pop();
      if (selected && selected.kind === "stroke" && selected.mediaKey === mk && selected.idx >= entry.strokes.length) {
        selected = null;
      }
      renderMediaKey(mk);
      syncAllCountersAndUI();
      enqueueMediaSave(mk);
    }

    function deleteSelectedItem() {
      if (!canComment || !selected) return;
      if (selected.kind === "stroke") {
        var mk = selected.mediaKey;
        var entry = mediaByKey[mk];
        if (!entry || selected.idx < 0 || selected.idx >= entry.strokes.length) return;
        entry.strokes.splice(selected.idx, 1);
        selected = null;
        renderMediaKey(mk);
        syncAllCountersAndUI();
        enqueueMediaSave(mk);
        return;
      }
      if (selected.kind === "comment") {
        var c = findCommentByID(selected.id);
        if (c && c.can_delete) {
          deleteCommentByID(c.id);
        }
      }
    }

    function buildToolsStrip(isLightbox) {
      var wrap = document.createElement("div");
      wrap.className = "tools plugin-ann-tools" + (isLightbox ? " is-lightbox" : "");
      wrap.setAttribute("data-ui-chrome", "1");

      if (canComment) {
        var tg = document.createElement("div");
        tg.className = "tool-group";
        tg.setAttribute("role", "group");
        tg.setAttribute("aria-label", "Annotation tools");
        [
          { id: "select", label: "Select" },
          { id: "pen", label: "Pen" },
          { id: "arrow", label: "Arrow" },
          { id: "rect", label: "Rect" },
          { id: "pin", label: "Pin" }
        ].forEach(function (t) {
          var b = document.createElement("button");
          b.type = "button";
          b.setAttribute("data-tool", t.id);
          b.setAttribute("aria-pressed", t.id === tool ? "true" : "false");
          b.textContent = t.label;
          b.addEventListener("click", function () { setTool(t.id); });
          tg.appendChild(b);
        });
        wrap.appendChild(tg);

        var sep = document.createElement("span");
        sep.className = "tool-sep";
        sep.setAttribute("aria-hidden", "true");
        wrap.appendChild(sep);

        var sg = document.createElement("div");
        sg.className = "swatch-group";
        sg.setAttribute("role", "group");
        sg.setAttribute("aria-label", "Ink color");
        COLORS.forEach(function (c) {
          var sb = document.createElement("button");
          sb.type = "button";
          sb.className = "swatch";
          sb.setAttribute("data-color", c.hex);
          sb.setAttribute("aria-pressed", c.hex === color ? "true" : "false");
          sb.setAttribute("aria-label", c.label);
          sb.style.background = c.hex;
          sb.addEventListener("click", function () { setColor(c.hex); });
          sg.appendChild(sb);
        });
        wrap.appendChild(sg);

        var acts = document.createElement("div");
        acts.className = "tool-actions";
        var undoBtn = document.createElement("button");
        undoBtn.type = "button";
        undoBtn.className = "ghost btn-xs";
        undoBtn.setAttribute("data-ann-undo", "1");
        undoBtn.textContent = "Undo";
        undoBtn.addEventListener("click", undoLastStroke);

        var delBtn = document.createElement("button");
        delBtn.type = "button";
        delBtn.className = "ghost btn-xs danger-ghost";
        delBtn.setAttribute("data-ann-delete", "1");
        delBtn.textContent = "Delete";
        delBtn.addEventListener("click", deleteSelectedItem);

        acts.appendChild(undoBtn);
        acts.appendChild(delBtn);

        if (!isLightbox) {
          var listBtn = document.createElement("button");
          listBtn.type = "button";
          listBtn.className = "ghost btn-xs plugin-ann-summary-btn";
          listBtn.setAttribute("data-ann-drawer-toggle", "1");
          listBtn.setAttribute("aria-expanded", "false");
          listBtn.textContent = "Comments & shapes (0)";
          listBtn.addEventListener("click", function () {
            drawerOpen = !drawerOpen;
            if (drawerEl) drawerEl.hidden = !drawerOpen;
            listBtn.setAttribute("aria-expanded", drawerOpen ? "true" : "false");
            if (drawerOpen) renderInspectorDrawer();
          });
          acts.appendChild(listBtn);
        }
        wrap.appendChild(acts);
      } else {
        var roMsg = document.createElement("span");
        roMsg.className = "muted plugin-ann-readonly-msg";
        roMsg.innerHTML = 'Highlighting &amp; drawings visible read-only · <a href="' + signInHref + '">Sign in</a> to comment on text or draw on images.';
        wrap.appendChild(roMsg);
        if (!isLightbox) {
          var roListBtn = document.createElement("button");
          roListBtn.type = "button";
          roListBtn.className = "ghost btn-xs plugin-ann-summary-btn";
          roListBtn.setAttribute("data-ann-drawer-toggle", "1");
          roListBtn.setAttribute("aria-expanded", "false");
          roListBtn.style.marginLeft = "auto";
          roListBtn.textContent = "Comments & shapes (0)";
          roListBtn.addEventListener("click", function () {
            drawerOpen = !drawerOpen;
            if (drawerEl) drawerEl.hidden = !drawerOpen;
            roListBtn.setAttribute("aria-expanded", drawerOpen ? "true" : "false");
            if (drawerOpen) renderInspectorDrawer();
          });
          wrap.appendChild(roListBtn);
        }
      }

      allToolStrips.push(wrap);
      return wrap;
    }

    function mountStudioBar() {
      var existing = document.querySelector(".plugin-ann-bar");
      if (existing && existing.parentNode) existing.parentNode.removeChild(existing);

      var bar = document.createElement("div");
      bar.className = "plugin-ann-bar";
      bar.setAttribute("data-ui-chrome", "1");
      bar.appendChild(buildToolsStrip(false));

      if (canComment) {
        var subHint = document.createElement("div");
        subHint.className = "plugin-ann-subhint";
        subHint.textContent = "Select any text to comment · Pick Pen, Arrow, Rect, or Pin to annotate any image or diagram";
        bar.appendChild(subHint);
      }

      drawerEl = document.createElement("div");
      drawerEl.className = "plugin-ann-drawer";
      drawerEl.setAttribute("data-ui-chrome", "1");
      drawerEl.hidden = true;
      var dHead = document.createElement("div");
      dHead.className = "plugin-ann-drawer-head";
      var dTitle = document.createElement("strong");
      dTitle.textContent = "Comments & shapes";
      dHead.appendChild(dTitle);
      var dJumpThread = document.createElement("a");
      dJumpThread.className = "ghost btn-2xs";
      dJumpThread.href = "#sec-plugin-collab";
      dJumpThread.textContent = "Discussion thread ↓";
      dJumpThread.addEventListener("click", function () {
        drawerOpen = false;
        drawerEl.hidden = true;
      });
      dHead.appendChild(dJumpThread);
      drawerEl.appendChild(dHead);

      drawerListEl = document.createElement("ul");
      drawerListEl.className = "plugin-ann-drawer-list";
      drawerEl.appendChild(drawerListEl);
      bar.appendChild(drawerEl);

      var mountHost = document.querySelector(".lastlook-sections") || document.querySelector(".lore-main");
      if (mountHost && mountHost.firstChild) {
        mountHost.insertBefore(bar, mountHost.firstChild);
      } else if (root.parentNode) {
        root.parentNode.insertBefore(bar, root);
      }
      cleanups.push(function () {
        if (bar.parentNode) bar.parentNode.removeChild(bar);
      });
    }

    function renderInspectorDrawer() {
      if (!drawerListEl) return;
      drawerListEl.textContent = "";
      var items = [];
      comments.forEach(function (c) {
        items.push({ kind: "comment", comment: c });
      });
      Object.keys(mediaByKey).forEach(function (mk) {
        var ma = mediaByKey[mk];
        if (!ma || !Array.isArray(ma.strokes)) return;
        ma.strokes.forEach(function (s, si) {
          items.push({ kind: "stroke", mediaKey: mk, mediaLabel: ma.media_label || mediaLabelByKey[mk] || mk, stroke: s, idx: si });
        });
      });

      if (!items.length) {
        var empty = document.createElement("li");
        empty.className = "empty-row";
        empty.textContent = "No comments or drawings yet. Highlight any text or use Pen, Arrow, Rect, or Pin on an image.";
        drawerListEl.appendChild(empty);
        return;
      }

      items.forEach(function (item) {
        var li = document.createElement("li");
        li.className = "plugin-ann-drawer-row";
        var isSel = false;
        if (item.kind === "comment") {
          isSel = !!(selected && selected.kind === "comment" && selected.id === item.comment.id);
        } else {
          isSel = !!(selected && selected.kind === "stroke" && selected.mediaKey === item.mediaKey && selected.idx === item.idx);
        }
        if (isSel) li.classList.add("is-selected");

        var btn = document.createElement("button");
        btn.type = "button";
        btn.className = "ann-select plugin-ann-drawer-btn";

        if (item.kind === "stroke") {
          var sw = document.createElement("span");
          sw.className = "ann-swatch";
          sw.style.background = (item.stroke && item.stroke.color) || "#ff2a2a";
          btn.appendChild(sw);
          var tag = document.createElement("span");
          tag.className = "ann-kind-tag";
          tag.textContent = item.mediaLabel + " · Shape";
          btn.appendChild(tag);
          var txt = document.createElement("span");
          txt.textContent = shapeLabel(item.stroke, item.idx);
          btn.appendChild(txt);
          btn.addEventListener("click", function () {
            selected = { kind: "stroke", mediaKey: item.mediaKey, idx: item.idx };
            lastDrawnMediaKey = item.mediaKey;
            jumpToMedia(item.mediaKey, function () {
              renderMediaKey(item.mediaKey);
              syncAllCountersAndUI();
            });
          });
        } else {
          var c = item.comment;
          var cTag = document.createElement("span");
          cTag.className = "ann-kind-tag";
          if (c.anchor_kind === "text") cTag.textContent = "Text · " + (c.anchor_label || "Document");
          else if (c.anchor_kind === "media") cTag.textContent = "Pin · " + (c.anchor_label || c.anchor_id || "Image");
          else if (c.task_id) cTag.textContent = "#" + c.task_id;
          else cTag.textContent = "Thread";
          btn.appendChild(cTag);

          var col = document.createElement("span");
          col.className = "plugin-ann-drawer-copy";
          if (c.selected_text) {
            var qLine = document.createElement("em");
            qLine.className = "plugin-ann-drawer-quote";
            var snip = c.selected_text.length > 72 ? (c.selected_text.slice(0, 69) + "…") : c.selected_text;
            qLine.textContent = "“" + snip + "”";
            col.appendChild(qLine);
          }
          var bodySpan = document.createElement("span");
          bodySpan.textContent = c.text || "";
          col.appendChild(bodySpan);
          btn.appendChild(col);
          btn.addEventListener("click", function () { jumpToComment(c); });
        }

        li.appendChild(btn);

        if (canComment) {
          var canDel = item.kind === "stroke" || (item.comment && item.comment.can_delete);
          if (canDel) {
            var dBtn = document.createElement("button");
            dBtn.type = "button";
            dBtn.className = "ghost btn-2xs danger-ghost";
            dBtn.textContent = "Delete";
            dBtn.addEventListener("click", function (ev) {
              ev.stopPropagation();
              if (item.kind === "stroke") {
                var e2 = mediaByKey[item.mediaKey];
                if (!e2) return;
                e2.strokes.splice(item.idx, 1);
                if (selected && selected.kind === "stroke" && selected.mediaKey === item.mediaKey && selected.idx === item.idx) {
                  selected = null;
                }
                renderMediaKey(item.mediaKey);
                syncAllCountersAndUI();
                enqueueMediaSave(item.mediaKey);
              } else {
                deleteCommentByID(item.comment.id);
              }
            });
            li.appendChild(dBtn);
          }
        }
        drawerListEl.appendChild(li);
      });
    }

    // ---- Discussion Thread Rendering (#sec-plugin-collab) ----
    function buildCommentRowDOM(c) {
      var row = document.createElement("div");
      row.className = "plugin-comment-item";
      row.setAttribute("data-comment-id", c.id);
      if (c.anchor_kind) row.setAttribute("data-anchor-kind", c.anchor_kind);

      var head = document.createElement("div");
      head.className = "plugin-comment-head";
      var left = document.createElement("div");
      left.className = "plugin-comment-author-row";

      var strong = document.createElement("strong");
      strong.textContent = c.author || "";
      left.appendChild(strong);

      var pill = document.createElement("span");
      pill.className = "plugin-author-pill " + (c.author_pill_cls || (c.author_kind === "mcp" ? "is-mcp" : "is-human"));
      pill.textContent = c.author_badge || (c.author_kind === "mcp" ? "MCP" : "Human");
      left.appendChild(pill);

      if (c.task_id) {
        var tref = document.createElement("span");
        tref.className = "plugin-comment-task-ref";
        tref.textContent = "#" + c.task_id;
        left.appendChild(tref);
      }

      if (c.anchor_kind === "text" || c.anchor_kind === "media") {
        var abtn = document.createElement("button");
        abtn.type = "button";
        abtn.className = "plugin-comment-anchor-pill";
        if (c.anchor_kind === "text") {
          abtn.textContent = "¶ " + (c.anchor_label || "Text selection") + " ↗";
        } else {
          var px = Math.round(clamp01(c.x) * 100);
          var py = Math.round(clamp01(c.y) * 100);
          abtn.textContent = "📍 " + (c.anchor_label || c.anchor_id || "Image") + " (" + px + "%, " + py + "%) ↗";
        }
        abtn.addEventListener("click", function () { jumpToComment(c); });
        left.appendChild(abtn);
      }

      var dt = document.createElement("span");
      dt.className = "muted";
      dt.textContent = c.created_display || "just now";
      left.appendChild(dt);
      head.appendChild(left);

      if (c.can_delete) {
        var del = document.createElement("button");
        del.type = "button";
        del.className = "ghost btn btn-xs js-delete-plugin-comment";
        del.setAttribute("data-delete-comment", c.id);
        del.textContent = "Delete";
        del.addEventListener("click", function () {
          del.disabled = true;
          deleteCommentByID(c.id);
        });
        head.appendChild(del);
      }
      row.appendChild(head);

      if (c.anchor_kind === "text" && c.selected_text) {
        var qChip = document.createElement("button");
        qChip.type = "button";
        qChip.className = "pin-quote-chip plugin-comment-quote-btn";
        var qSnip = c.selected_text.length > 220 ? (c.selected_text.slice(0, 217) + "…") : c.selected_text;
        qChip.textContent = "“" + qSnip + "”";
        qChip.title = "Jump to highlighted text";
        qChip.addEventListener("click", function () { jumpToComment(c); });
        row.appendChild(qChip);
      }

      var bodyP = document.createElement("p");
      bodyP.className = "plugin-comment-body";
      bodyP.textContent = c.text || "";
      row.appendChild(bodyP);
      return row;
    }

    function renderCommentsThread() {
      var list = root.querySelector("[data-collab-comments-list]");
      if (!list) return;
      list.textContent = "";
      if (!comments.length) {
        var empty = document.createElement("p");
        empty.className = "muted plugin-comments-empty";
        empty.setAttribute("data-collab-comments-empty", "");
        empty.style.margin = "0";
        empty.style.fontSize = "0.84rem";
        empty.innerHTML = 'No comments yet. Highlight any text, pin or draw on any image or diagram, or leave a note below (also shared with MCP via <code>comment_plugin</code>).';
        list.appendChild(empty);
        return;
      }
      comments.forEach(function (c) {
        list.appendChild(buildCommentRowDOM(c));
      });
    }

    function syncAllCountersAndUI() {
      var cCount = comments.length;
      var sCount = totalStrokeCount();
      var total = cCount + sCount;

      var cBadge = root.querySelector("[data-collab-comment-count]");
      if (cBadge) cBadge.textContent = cCount + " comments";

      var sBadge = root.querySelector("[data-collab-shape-count]");
      if (sBadge) {
        sBadge.textContent = sCount + " drawings";
        sBadge.hidden = sCount === 0;
      }

      var tocBadge = document.querySelector("[data-toc-collab-count]");
      if (tocBadge) tocBadge.textContent = String(total);

      var hasSel = !!selected;
      var canDelSel = false;
      if (selected) {
        if (selected.kind === "stroke") canDelSel = canComment;
        else if (selected.kind === "comment") {
          var c = findCommentByID(selected.id);
          canDelSel = !!(c && c.can_delete);
        }
      }

      allToolStrips.forEach(function (strip) {
        var sumBtn = strip.querySelector("[data-ann-drawer-toggle]");
        if (sumBtn) {
          sumBtn.textContent = "Comments & shapes (" + total + ")";
        }
        var delBtn = strip.querySelector("[data-ann-delete]");
        if (delBtn) {
          delBtn.classList.toggle("has-selection", hasSel && canDelSel);
          delBtn.disabled = !(hasSel && canDelSel);
        }
        var undoBtn = strip.querySelector("[data-ann-undo]");
        if (undoBtn) {
          undoBtn.disabled = sCount === 0;
        }
      });

      if (drawerOpen) renderInspectorDrawer();
    }

    // ---- Submit Handlers for Text Selection & Thread Form ----
    function commitTextSelectionComment() {
      var selCtx = pendingTextSel || resolveTextSelectionContext();
      if (!canComment || !selCtx || !trimStr(selCtx.selectedText)) return;
      var val = trimStr(textSelInputEl.value);
      if (!val || textSelSaveBtn.disabled) return;
      textSelSaveBtn.disabled = true;
      textSelErrEl.hidden = true;
      postCommentRequest({
        target_id: targetId,
        text: val,
        anchor_kind: "text",
        anchor_id: selCtx.anchorID,
        anchor_label: selCtx.anchorLabel,
        selected_text: selCtx.selectedText,
        selection_start: selCtx.selectionStart || 0,
        selection_end: selCtx.selectionEnd || 0
      }).then(function (res) {
        textSelSaveBtn.disabled = false;
        if (!res.ok || !res.data || !res.data.comment) {
          textSelErrEl.textContent = (res.data && res.data.error) ? res.data.error : "Could not save comment.";
          textSelErrEl.hidden = false;
          return;
        }
        clearSoftNavCache();
        var saved = normalizeCommentFromAPI(res.data);
        comments.push(saved);
        selected = { kind: "comment", id: saved.id };
        closeTextSelPop();
        try { if (window.getSelection) window.getSelection().removeAllRanges(); } catch (e) {}
        applyAllTextHighlights();
        renderCommentsThread();
        syncAllCountersAndUI();
      }).catch(function () {
        textSelSaveBtn.disabled = false;
        textSelErrEl.textContent = "Network error posting comment.";
        textSelErrEl.hidden = false;
      });
    }

    textSelTriggerBtn.addEventListener("pointerdown", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
    });
    textSelTriggerBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      if (!pendingTextSel) {
        var cur = resolveTextSelectionContext();
        if (!cur) { closeTextSelPop(); return; }
        pendingTextSel = cur;
      }
      openTextSelPop(pendingTextSel, true);
    });
    textSelCancelBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      closeTextSelPop();
    });
    textSelSaveBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      commitTextSelectionComment();
    });
    textSelInputEl.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape") { ev.preventDefault(); closeTextSelPop(); }
      else if (ev.key === "Enter" && !ev.shiftKey) { ev.preventDefault(); commitTextSelectionComment(); }
    });

    var form = root.querySelector("[data-plugin-comment-form]");
    if (form) {
      form.addEventListener("submit", function (ev) {
        ev.preventDefault();
        if (!commentInput || !apiBase) return;
        var text = trimStr(commentInput.value);
        if (!text) return;
        var submitBtn = root.querySelector("[data-comment-submit]");
        var statusEl = root.querySelector("[data-comment-status]");
        if (submitBtn) submitBtn.disabled = true;
        postCommentRequest({
          target_id: targetId,
          task_id: taskSel ? taskSel.value : "",
          text: text
        }).then(function (res) {
          if (submitBtn) submitBtn.disabled = false;
          if (!res.ok || !res.data || !res.data.comment) {
            if (statusEl) statusEl.textContent = (res.data && res.data.error) ? res.data.error : "Could not post comment.";
            return;
          }
          clearSoftNavCache();
          var saved = normalizeCommentFromAPI(res.data);
          comments.push(saved);
          renderCommentsThread();
          syncAllCountersAndUI();
          commentInput.value = "";
          if (statusEl) statusEl.textContent = "Comment posted.";
        }).catch(function () {
          if (submitBtn) submitBtn.disabled = false;
          if (statusEl) statusEl.textContent = "Network error posting comment.";
        });
      });
    }

    // ---- Global Selection, Highlight Click, Lightbox Sync, and Keyboard Shortcuts ----
    function handleSelectionGesture(ev) {
      if (!canComment) return;
      if (ev && ev.target && textSelPopEl.contains(ev.target)) return;
      setTimeout(function () {
        if (!textSelPopEl.hidden && !textSelFormEl.hidden && document.activeElement === textSelInputEl) {
          return;
        }
        var selCtx = resolveTextSelectionContext();
        if (selCtx) {
          openTextSelPop(selCtx, tool === "pin");
        } else if (!textSelPopEl.hidden && textSelFormEl.hidden) {
          closeTextSelPop();
        }
      }, 10);
    }

    listenGlobal(document, "mouseup", handleSelectionGesture);
    listenGlobal(document, "touchend", handleSelectionGesture, { passive: true });
    var selChangeTimer = null;
    listenGlobal(document, "selectionchange", function () {
      if (!canComment || (window.innerWidth || 1024) > 960) return;
      if (selChangeTimer) clearTimeout(selChangeTimer);
      selChangeTimer = setTimeout(function () { handleSelectionGesture(null); }, 180);
    });

    listenGlobal(document, "pointerdown", function (ev) {
      if (!textSelPopEl.hidden && !textSelPopEl.contains(ev.target)) {
        if (!(ev.target && ev.target.closest && ev.target.closest("[data-tool='pin']"))) {
          if (!textSelFormEl.hidden) closeTextSelPop();
        }
      }
      if (activeDetailPop && !activeDetailPop.contains(ev.target)) {
        if (!(ev.target && ev.target.closest && ev.target.closest("mark.pin-quote-mark, .entry-pin-dot"))) {
          closeDetailPop();
        }
      }
    });

    listenGlobal(document, "click", function (ev) {
      var mk = ev.target && ev.target.closest ? ev.target.closest("mark.pin-quote-mark[data-plugin-comment-id]") : null;
      if (!mk) return;
      if (window.getSelection) {
        var curSel = window.getSelection();
        if (curSel && !curSel.isCollapsed && trimStr(curSel.toString())) return;
      }
      ev.stopPropagation();
      var idsRaw = mk.getAttribute("data-plugin-comment-ids") || mk.getAttribute("data-plugin-comment-id") || "";
      var ids = idsRaw.split(",").filter(Boolean);
      var matched = [];
      ids.forEach(function (id) {
        var c = findCommentByID(id);
        if (c) matched.push(c);
      });
      if (!matched.length) return;
      selected = { kind: "comment", id: matched[matched.length - 1].id };
      applyAllTextHighlights();
      syncAllCountersAndUI();
      var freshMk = document.querySelector('mark.pin-quote-mark[data-plugin-comment-id="' + matched[matched.length - 1].id + '"]') || mk;
      openDetailPopoverForComments(freshMk.getBoundingClientRect(), matched, matched[0]);
    });

    listenGlobal(document, "keydown", function (ev) {
      if (ev.key === "Escape") {
        if (!textSelPopEl.hidden) closeTextSelPop();
        if (activeInlinePinPop) closeInlinePinPop();
        if (activeDetailPop) closeDetailPop();
        if (selected) {
          selected = null;
          applyAllTextHighlights();
          renderAllMediaSurfaces();
          syncAllCountersAndUI();
        }
        return;
      }
      if (isEditableTarget(ev.target)) return;
      if ((ev.key === "Delete" || ev.key === "Backspace") && selected && canComment) {
        ev.preventDefault();
        deleteSelectedItem();
        return;
      }
      if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === "z" && !ev.shiftKey && canComment) {
        if (totalStrokeCount() > 0) {
          ev.preventDefault();
          undoLastStroke();
        }
      }
    });

    listenGlobal(document, "keyup", function (ev) {
      if (!canComment || isEditableTarget(ev.target)) return;
      if (ev.shiftKey || ev.key === "ArrowLeft" || ev.key === "ArrowRight" || ev.key === "ArrowUp" || ev.key === "ArrowDown") {
        handleSelectionGesture(ev);
      }
    });

    listenGlobal(window, "step23:lastlook-media-sync", function (ev) {
      var detail = ev && ev.detail;
      if (!detail || !detail.mediaKey) return;
      var lbStage = document.querySelector('#lastlook-lightbox [data-lightbox-stage="1"]');
      if (lbStage) {
        lbStage.setAttribute("data-media-stage-key", detail.mediaKey);
        lbStage.setAttribute("data-media-stage-label", detail.mediaLabel || "Visual Proof");
        if (detail.mediaLabel) mediaLabelByKey[detail.mediaKey] = detail.mediaLabel;
        renderStage(lbStage);
      }
    });

    // ---- Boot ----
    mountStudioBar();
    discoverMediaSurfaces();
    applyAllTextHighlights();
    renderCommentsThread();
    syncAllCountersAndUI();

    window.__step23PluginCollabCleanup = function () {
      cleanups.forEach(function (fn) { try { fn(); } catch (e) {} });
      cleanups = [];
      clearAllTextHighlights();
      window.__step23PluginAnnTool = "select";
    };
  }

  window.__step23InitPluginCollab = initPluginCollab;
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initPluginCollab, { once: true });
  } else {
    initPluginCollab();
  }
})();
