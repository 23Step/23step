package cdpinput

// pageScript is installed on every page. It reports pointerdown and keydown,
// a screen point, and safe element metadata. click is not reported separately
// because it repeats pointerdown. The script does not send event.key, input
// values, or passwords.
const pageScript = `(function(){
  if (window.__step23Input) return;
  window.__step23Input = true;
  function category(e) {
    var k = e.key || "";
    if (k === "Enter") return "enter";
    if (k === " ") return "space";
    if (k === "Tab") return "tab";
    if (k === "Escape") return "escape";
    if (k === "Backspace") return "backspace";
    if (k === "Shift" || k === "Control" || k === "Alt" || k === "Meta" || k === "CapsLock") return "modifier";
    if (/^F([1-9]|1[0-9]|2[0-4])$/.test(k)) return "function";
    if (k === "ArrowLeft" || k === "ArrowRight" || k === "ArrowUp" || k === "ArrowDown" || k === "Home" || k === "End" || k === "PageUp" || k === "PageDown" || k === "Insert" || k === "Delete") return "navigation";
    if (k.length === 1 && k >= "0" && k <= "9") return "digit";
    if (k.length === 1 && /[A-Za-z]/.test(k)) return "letter";
    if (k.length === 1) return "punctuation";
    return "other";
  }
  function elemRect(el) {
    if (!el || !el.getBoundingClientRect) return null;
    var vw = (window.top && window.top.innerWidth) || window.innerWidth || 0;
    var vh = (window.top && window.top.innerHeight) || window.innerHeight || 0;
    if (!(vw > 0) || !(vh > 0)) return null;
    var r = el.getBoundingClientRect();
    if (!(r.width > 0) || !(r.height > 0)) return null;
    var rx = Math.max(0, Math.min(1, r.left / vw));
    var ry = Math.max(0, Math.min(1, r.top / vh));
    var rw = Math.max(0.001, Math.min(1 - rx, r.width / vw));
    var rh = Math.max(0.001, Math.min(1 - ry, r.height / vh));
    return {
      x: Math.round(rx * 10000) / 10000,
      y: Math.round(ry * 10000) / 10000,
      w: Math.round(rw * 10000) / 10000,
      h: Math.round(rh * 10000) / 10000
    };
  }
  function meta(el) {
    if (!el || !el.tagName) return null;
    var tag = String(el.tagName).toLowerCase();
    var role = el.getAttribute && el.getAttribute("role") || "";
    var rect = elemRect(el);
    var type = "";
    if (tag === "input" || tag === "textarea" || tag === "select") {
      type = (el.getAttribute && el.getAttribute("type") || "").toLowerCase();
      var inp = {tag: tag, role: role, type: type};
      if (rect) inp.rect = rect;
      return inp;
    }
    var name = "";
    if (el.getAttribute) name = el.getAttribute("aria-label") || "";
    if (!name && el.innerText) name = String(el.innerText).replace(/\s+/g, " ").trim().slice(0, 80);
    var out = {tag: tag, role: role, name: name};
    if (rect) out.rect = rect;
    return out;
  }
  function domSnapshot() {
    try {
      var nodes = document.querySelectorAll("h1,h2,h3,[role='dialog'],[role='alert'],[aria-live],button,a,[role='button'],[role='tab'],label");
      var lines = [];
      var vw = window.innerWidth || 1280;
      var vh = window.innerHeight || 720;
      for (var i = 0; i < nodes.length && lines.length < 14; i++) {
        var n = nodes[i];
        if (!n || !n.getBoundingClientRect) continue;
        var br = n.getBoundingClientRect();
        if (!(br.width > 0) || !(br.height > 0) || br.bottom < 0 || br.top > vh || br.right < 0 || br.left > vw) continue;
        var t = String(n.tagName || "").toLowerCase();
        if (t === "input" || t === "textarea" || t === "select") continue;
        var rl = (n.getAttribute && n.getAttribute("role")) || t;
        var lbl = (n.getAttribute && n.getAttribute("aria-label")) || "";
        if (!lbl && n.innerText) lbl = String(n.innerText).replace(/\s+/g, " ").trim().slice(0, 64);
        if (!lbl) continue;
        lines.push("[" + rl + "] " + lbl);
      }
      return lines.join("\n").slice(0, 900);
    } catch (e) {
      return "";
    }
  }
  function screenOrigin() {
    var dpr = window.devicePixelRatio || 1;
    var b = window.__step23Bounds;
    var chromeY = Math.max(0, (window.outerHeight || 0) - (window.innerHeight || 0));
    var originX = window.screenX || 0;
    var originY = window.screenY || 0;
    if (b && typeof b.left === "number" && typeof b.top === "number") {
      var dx = originX - b.left;
      var dy = originY - b.top;
      if (Math.abs(dx) < 4 && Math.abs(dy) < 4) {
        originX = b.left;
        originY = b.top + chromeY;
      }
    } else {
      originY += chromeY;
    }
    return {x: originX, y: originY, dpr: dpr};
  }
  function point(ev) {
    var o = screenOrigin();
    return {
      x: Math.round((o.x + (ev.clientX || 0)) * o.dpr),
      y: Math.round((o.y + (ev.clientY || 0)) * o.dpr)
    };
  }
  function cssBox(el) {
    if (!el || !el.getBoundingClientRect) return null;
    var r = el.getBoundingClientRect();
    if (!(r.width > 0) || !(r.height > 0)) return null;
    var o = screenOrigin();
    return {
      left: r.left, top: r.top, width: r.width, height: r.height,
      originX: o.x, originY: o.y, dpr: o.dpr
    };
  }
  function viewport(ev) {
    var x = ev.clientX || 0;
    var y = ev.clientY || 0;
    var vw = window.innerWidth || 0;
    var vh = window.innerHeight || 0;
    try {
      var w = window;
      while (w !== w.top) {
        var frame = w.frameElement;
        if (!frame || !frame.getBoundingClientRect) break;
        var rect = frame.getBoundingClientRect();
        x += rect.left;
        y += rect.top;
        w = w.parent;
      }
      vw = window.top.innerWidth || vw;
      vh = window.top.innerHeight || vh;
    } catch (err) {}
    return {vx: Math.round(x), vy: Math.round(y), vw: Math.round(vw), vh: Math.round(vh)};
  }
  function elementCenter(el) {
    if (!el || !el.getBoundingClientRect) return null;
    var r = el.getBoundingClientRect();
    if (!(r.width > 0) || !(r.height > 0)) return null;
    return {clientX: r.left + r.width / 2, clientY: r.top + r.height / 2};
  }
  function focusPoint() {
    var el = document.activeElement;
    if (!el || el === document.body || el === document.documentElement || !el.getBoundingClientRect) return null;
    return elementCenter(el);
  }
  function send(ev, kind) {
    var focused = null;
    var pos = ev;
    if (kind === "key") {
      focused = focusPoint();
      if (focused) pos = focused;
    } else if (!ev.isTrusted && !ev.clientX && !ev.clientY && ev.target) {
      var tc = elementCenter(ev.target);
      if (tc) pos = tc;
    }
    var p = point(pos);
    var vp = viewport(pos);
    var button = 1;
    if (ev.button === 1) button = 2;
    else if (ev.button === 2) button = 3;
    var target = ev.target;
    if (kind === "key" && document.activeElement) target = document.activeElement;
    var body = {
      kind: kind, x: p.x, y: p.y,
      vx: vp.vx, vy: vp.vy, vw: vp.vw, vh: vp.vh,
      url: String(location.href || ""), title: String(document.title || ""),
      element: meta(target), dom: domSnapshot()
    };
    var box = cssBox(target);
    if (box) body.box = box;
    if (kind === "click") body.button = button;
    else {
      body.keyCategory = category(ev);
      body.focus = !!focused;
    }
    try { window.step23Input(JSON.stringify(body)); } catch (err) {}
  }
  var lastPointer = 0;
  document.addEventListener("pointerdown", function(ev){ lastPointer = Date.now(); send(ev, "click"); }, true);
  document.addEventListener("pointerup", function(){ lastPointer = Date.now(); }, true);
  document.addEventListener("click", function(ev){ if (!ev.isTrusted && Date.now() - lastPointer > 100) send(ev, "click"); }, true);
  document.addEventListener("keydown", function(ev){ if (!ev.repeat) send(ev, "key"); }, true);
})();`
