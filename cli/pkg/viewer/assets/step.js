(function () {
  if (window.__step23InitStepPage) {
    window.__step23InitStepPage();
    return;
  }
  var activeStepCleanup = null;
  var mountedStepDataEl = null;

  function teardownActiveStep() {
    if (activeStepCleanup) {
      var fn = activeStepCleanup;
      activeStepCleanup = null;
      mountedStepDataEl = null;
      try { fn(); } catch (e) {}
    }
  }

  function mountStepInstance(stepDataEl) {
  var doc = JSON.parse(stepDataEl.textContent);
  var stepDisposed = false;
  var globalCleanups = [];
  var observerCleanups = [];
  var stopStepLiveSyncFn = null;
  function listenGlobal(target, type, fn, opts) {
    if (!target || !target.addEventListener) return;
    target.addEventListener(type, fn, opts);
    globalCleanups.push(function () {
      target.removeEventListener(type, fn, opts);
    });
  }
  function trackObserver(obs) {
    if (obs && typeof obs.disconnect === "function") {
      observerCleanups.push(obs);
    }
    return obs;
  }
  function notifyStepMutation() {
    if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
      window.__step23SoftNav.clearCache();
    }
  }
  function localStepURL(raw) {
    if (typeof raw !== "string" || !raw) return "";
    var cand = raw;
    if (/^https?:\/\//i.test(raw)) {
      try {
        var u = new URL(raw, location.origin);
        if (u.origin !== location.origin) return "";
        cand = u.pathname + u.search;
      } catch (e) { return ""; }
    }
    if (/^\/(?:s|runs)\/[A-Za-z0-9._~/?&=%+-]+$/.test(cand) && cand.indexOf("..") === -1) {
      return cand;
    }
    return "";
  }
  function safeSameOriginImgURL(raw) {
    if (typeof raw !== "string" || !raw) return "";
    var cand = raw;
    if (/^https?:\/\//i.test(raw)) {
      try {
        var u = new URL(raw, location.origin);
        if (u.origin !== location.origin) return "";
        cand = u.pathname + u.search;
      } catch (e) { return ""; }
    }
    if (/^\/(?:s|runs|media|app)\/[A-Za-z0-9._~/?&=%+-]+$/.test(cand) && cand.indexOf("..") === -1) {
      return cand;
    }
    return "";
  }
  function safeUpgradeHref(raw) {
    if (typeof raw !== "string" || !raw) return "";
    if (/^\/[A-Za-z0-9._~/?&=%+-]+$/.test(raw) && raw.indexOf("..") === -1) return raw;
    if (/^https:\/\/[A-Za-z0-9.-]+(?:\/[A-Za-z0-9._~/?&=%+#-]*)?$/.test(raw)) return raw;
    return "";
  }
  function trimStr(s) { return String(s || "").replace(/^\s+|\s+$/g, ""); }
  function escapeText(s) {
    return String(s == null ? "" : s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }
  function escapeAttr(s) { return escapeText(s); }
  var BT = "\x60";
  function isWordChar(ch) { return !!ch && /[A-Za-z0-9]/.test(ch); }
  function parseJSONPayload(raw) {
    var t = trimStr(raw);
    if (t.length < 2 || t.length > 262144) return {isJSON: false};
    var first = t.charAt(0), last = t.charAt(t.length - 1);
    if ((first === "{" && last === "}") || (first === "[" && last === "]")) {
      try {
        var parsed = JSON.parse(t);
        return {
          isJSON: true,
          lang: "json",
          formatted: JSON.stringify(parsed, null, 2),
          wasCompact: t.indexOf("\n") < 0 && t.length > 20
        };
      } catch (e) {}
    }
    if (t.indexOf("\n") >= 0) {
      var rawLines = t.split(/\r?\n/);
      var nonEmpty = [];
      for (var li = 0; li < rawLines.length; li++) {
        var lt = trimStr(rawLines[li]);
        if (lt) nonEmpty.push(lt);
      }
      if (nonEmpty.length >= 2) {
        var allObj = true;
        var prettyObjs = [];
        for (var oi = 0; oi < nonEmpty.length; oi++) {
          var s = nonEmpty[oi];
          if (s.charAt(0) !== "{" || s.charAt(s.length - 1) !== "}") { allObj = false; break; }
          try {
            prettyObjs.push(JSON.stringify(JSON.parse(s), null, 2));
          } catch (e2) { allObj = false; break; }
        }
        if (allObj) {
          return {isJSON: true, lang: "jsonl", formatted: prettyObjs.join("\n"), wasCompact: true};
        }
      }
    }
    return {isJSON: false};
  }
  function isJSONBlock(raw) {
    return parseJSONPayload(raw).isJSON;
  }
  function isStandaloneJSONParagraph(raw) {
    var t = trimStr(raw);
    if (t.length < 2) return false;
    var jp = parseJSONPayload(t);
    if (!jp.isJSON) return false;
    if (t.charAt(0) === "{") return true;
    return t.indexOf("{") >= 0 || t.indexOf("\"") >= 0 || t.indexOf(",") >= 0;
  }
  function normalizeCodeLang(rawLang) {
    var l = trimStr(rawLang || "").toLowerCase();
    if (!l) return "";
    if (l === "javascript" || l === "mjs" || l === "cjs" || l === "jsx") return "js";
    if (l === "typescript" || l === "tsx") return "ts";
    if (l === "py" || l === "python3") return "python";
    if (l === "golang") return "go";
    if (l === "bash" || l === "zsh" || l === "shell" || l === "console") return "sh";
    if (l === "yml") return "yaml";
    if (l === "rs") return "rust";
    if (l === "rb") return "ruby";
    if (l === "htm" || l === "xml" || l === "svg" || l === "astro") return "html";
    if (l === "jsonc" || l === "json5") return "json";
    if (l === "ndjson") return "jsonl";
    if (l === "patch" || l === "udiff") return "diff";
    return l;
  }
  function detectRawSourceLang(raw) {
    var s = trimStr(raw);
    if (!s) return "";
    if (s.length > 8192) s = s.slice(0, 8192);
    if (/^diff --git\s/m.test(s) || (/^---\s+\S+/m.test(s) && /^\+\+\+\s+\S+/m.test(s)) || /^(?:@@\s+-\d+(?:,\d+)?\s+\+\d+(?:,\d+)?\s+@@.*(?:\r?\n|$)){1,}/m.test(s)) {
      return "diff";
    }
    if (/^(?:<!DOCTYPE\s+html|<html[\s>]|<svg[\s>]|<\?xml[\s>])/i.test(s)) return "html";
    if (/^#!\s*\/.*\b(?:sh|bash|zsh)\b/.test(s)) return "sh";
    if (/^#!\s*\/.*\bpython/.test(s)) return "python";
    if (/^\s*#{1,6}\s+\S/m.test(s) || /^\s*>\s*\[!/m.test(s) || /\[[^\]]+\]\(https?:\/\//.test(s)) return "";
    if (/^package\s+[A-Za-z_][A-Za-z0-9_]*\s*(?:\r?\n|$)/.test(s)) return "go";
    if (/^\s*(?:SELECT\s+[\s\S]+?\s+FROM|INSERT\s+INTO\s+\S+|CREATE\s+(?:TABLE|INDEX)|ALTER\s+TABLE)\b/i.test(s)) return "sql";
    var lns = s.split(/\r?\n/);
    var codeHits = 0;
    var goHits = 0, pyHits = 0, jsHits = 0;
    for (var i = 0; i < lns.length && i < 40; i++) {
      var ln = lns[i];
      if (/^\s*(?:func\s+(?:\([^)]+\)\s*)?[A-Za-z_]|type\s+[A-Za-z_]\w*\s+(?:struct|interface)\b|import\s+\()/.test(ln)) { goHits++; codeHits++; }
      else if (/^\s*(?:def\s+[A-Za-z_]\w*\s*\(|class\s+[A-Za-z_]\w*[\s(:]|from\s+[A-Za-z0-9_.]+\s+import\s+)/.test(ln)) { pyHits++; codeHits++; }
      else if (/^\s*(?:(?:export\s+)?(?:async\s+)?function\s+[A-Za-z_$]|(?:export\s+)?(?:const|let|var)\s+[A-Za-z_${[]\S*\s*=|import\s+.+\s+from\s+['"])/.test(ln)) { jsHits++; codeHits++; }
      else if (/^\s*(?:pub\s+fn\s+|fn\s+[A-Za-z_]\w*\s*\(|impl\b|struct\s+[A-Za-z_])/.test(ln)) { codeHits++; }
      else if (/[{};]\s*$/.test(ln) && /^\s{2,}\S/.test(ln)) { codeHits++; }
    }
    if (goHits >= 1 && codeHits >= 2) return "go";
    if (pyHits >= 1 && codeHits >= 2) return "python";
    if (jsHits >= 1 && codeHits >= 2) return "js";
    if (codeHits >= 3) return "code";
    return "";
  }
  function detectNumberedFileOutput(raw) {
    var norm = String(raw == null ? "" : raw).replace(/\r\n?/g, "\n");
    var lns = norm.split("\n");
    if (lns.length < 2) return null;
    var idx = 0;
    while (idx < lns.length && idx < 6) {
      var t = trimStr(lns[idx]);
      if (!t) { idx++; continue; }
      if (/^(?:Created At:|Completed At:|Showing lines\b|File:|Path:)/i.test(t)) { idx++; continue; }
      break;
    }
    var numRe = /^\s*\d{1,6}\s*(?::|→)\s?/;
    var matched = 0;
    var strippedSample = [];
    for (var k = idx; k < lns.length; k++) {
      if (!trimStr(lns[k]) && k === lns.length - 1) continue;
      var m = numRe.exec(lns[k]);
      if (!m) return null;
      matched++;
      if (strippedSample.length < 40) strippedSample.push(lns[k].slice(m[0].length));
    }
    if (matched < 2) return null;
    var subLang = detectRawSourceLang(strippedSample.join("\n")) || "code";
    return {headerEndLine: idx, subLang: subLang, code: norm};
  }
  function detectStructuredBlock(raw, forceCode) {
    var s = String(raw == null ? "" : raw);
    if (!trimStr(s)) return {isCode: false};
    var jp = parseJSONPayload(s);
    if (jp.isJSON) {
      return {isCode: true, lang: jp.lang, displayLang: jp.lang, code: jp.formatted, meta: jp.wasCompact ? "formatted" : ""};
    }
    var numOut = detectNumberedFileOutput(s);
    if (numOut) {
      return {isCode: true, lang: numOut.subLang, displayLang: numOut.subLang, code: numOut.code, numbered: true, headerEndLine: numOut.headerEndLine, meta: "numbered"};
    }
    var rawLang = detectRawSourceLang(s);
    if (rawLang) {
      return {isCode: true, lang: rawLang, displayLang: rawLang, code: s.replace(/\r\n?/g, "\n"), meta: ""};
    }
    if (forceCode) {
      return {isCode: true, lang: "code", displayLang: "code", code: s.replace(/\r\n?/g, "\n"), meta: ""};
    }
    return {isCode: false};
  }
  function renderJSONStringToken(rawStr, cls) {
    var out = "<span class=\"" + cls + "\">";
    var i = 0;
    while (i < rawStr.length) {
      var ch = rawStr.charAt(i);
      if (ch === "\\") {
        if (i + 1 < rawStr.length) {
          var escLen = 2;
          if (rawStr.charAt(i + 1) === "u" && /^[0-9a-fA-F]{4}/.test(rawStr.slice(i + 2, i + 6))) {
            escLen = 6;
          }
          out += "<span class=\"tok-esc\">" + escapeText(rawStr.slice(i, i + escLen)) + "</span>";
          i += escLen;
        } else {
          out += escapeText(ch);
          i++;
        }
        continue;
      }
      var nextSlash = rawStr.indexOf("\\", i);
      if (nextSlash < 0) {
        out += escapeText(rawStr.slice(i));
        break;
      }
      out += escapeText(rawStr.slice(i, nextSlash));
      i = nextSlash;
    }
    out += "</span>";
    return out;
  }
  function highlightJSONTokens(s) {
    var out = "";
    var i = 0;
    var n = s.length;
    while (i < n) {
      var ch = s.charAt(i);
      if (/\s/.test(ch)) {
        var ws = i + 1;
        while (ws < n && /\s/.test(s.charAt(ws))) ws++;
        out += escapeText(s.slice(i, ws));
        i = ws;
        continue;
      }
      if (ch === "/" && s.charAt(i + 1) === "/") {
        var nl = s.indexOf("\n", i + 2);
        if (nl < 0) nl = n;
        out += "<span class=\"tok-cmt\">" + escapeText(s.slice(i, nl)) + "</span>";
        i = nl;
        continue;
      }
      if (ch === "/" && s.charAt(i + 1) === "*") {
        var ce = s.indexOf("*/", i + 2);
        ce = ce < 0 ? n : ce + 2;
        out += "<span class=\"tok-cmt\">" + escapeText(s.slice(i, ce)) + "</span>";
        i = ce;
        continue;
      }
      if (ch === "\"") {
        var j = i + 1;
        while (j < n) {
          if (s.charAt(j) === "\\") { j += 2; continue; }
          if (s.charAt(j) === "\"") { j++; break; }
          j++;
        }
        var k = j;
        while (k < n && (s.charAt(k) === " " || s.charAt(k) === "\t" || s.charAt(k) === "\r" || s.charAt(k) === "\n")) k++;
        var isKey = k < n && s.charAt(k) === ":";
        out += renderJSONStringToken(s.slice(i, j), isKey ? "tok-key" : "tok-str");
        i = j;
        continue;
      }
      if (ch === "-" || (ch >= "0" && ch <= "9")) {
        var nm = /^-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/.exec(s.slice(i));
        if (nm) {
          out += "<span class=\"tok-num\">" + escapeText(nm[0]) + "</span>";
          i += nm[0].length;
          continue;
        }
      }
      if (s.slice(i, i + 4) === "true" && !/[A-Za-z0-9_$]/.test(s.charAt(i + 4))) {
        out += "<span class=\"tok-bool\">true</span>";
        i += 4;
        continue;
      }
      if (s.slice(i, i + 5) === "false" && !/[A-Za-z0-9_$]/.test(s.charAt(i + 5))) {
        out += "<span class=\"tok-bool\">false</span>";
        i += 5;
        continue;
      }
      if (s.slice(i, i + 4) === "null" && !/[A-Za-z0-9_$]/.test(s.charAt(i + 4))) {
        out += "<span class=\"tok-null\">null</span>";
        i += 4;
        continue;
      }
      if ("{}[]:,".indexOf(ch) >= 0) {
        out += "<span class=\"tok-punc\">" + escapeText(ch) + "</span>";
        i++;
        continue;
      }
      out += escapeText(ch);
      i++;
    }
    return out;
  }
  function highlightDiffTokens(s) {
    return s.split("\n").map(function (ln) {
      if (/^(?:diff --git |index [0-9a-f]+|\+\+\+ |--- )/.test(ln)) {
        return "<span class=\"tok-meta\">" + escapeText(ln) + "</span>";
      }
      if (/^@@\s/.test(ln)) {
        return "<span class=\"tok-hunk\">" + escapeText(ln) + "</span>";
      }
      if (ln.charAt(0) === "+") {
        return "<span class=\"tok-add\">" + escapeText(ln) + "</span>";
      }
      if (ln.charAt(0) === "-") {
        return "<span class=\"tok-del\">" + escapeText(ln) + "</span>";
      }
      return escapeText(ln);
    }).join("\n");
  }
  function highlightShellTokens(s) {
    var out = "";
    var i = 0;
    var n = s.length;
    var atCmd = true;
    while (i < n) {
      var ch = s.charAt(i);
      if (/\s/.test(ch)) {
        var ws = i;
        while (ws < n && /\s/.test(s.charAt(ws))) {
          if (s.charAt(ws) === "\n") atCmd = true;
          ws++;
        }
        out += escapeText(s.slice(i, ws));
        i = ws;
        continue;
      }
      if (ch === "#" && (i === 0 || /\s/.test(s.charAt(i - 1)))) {
        var nl = s.indexOf("\n", i);
        if (nl < 0) nl = n;
        out += "<span class=\"tok-cmt\">" + escapeText(s.slice(i, nl)) + "</span>";
        i = nl;
        continue;
      }
      if (ch === "'") {
        var sq = s.indexOf("'", i + 1);
        var sqEnd = sq < 0 ? n : sq + 1;
        var innerSq = sq >= 0 ? s.slice(i + 1, sq) : "";
        if (sq >= 0 && innerSq.length >= 2 && isJSONBlock(innerSq)) {
          out += "<span class=\"tok-str\">'</span>" + highlightJSONTokens(innerSq) + "<span class=\"tok-str\">'</span>";
        } else {
          out += "<span class=\"tok-str\">" + escapeText(s.slice(i, sqEnd)) + "</span>";
        }
        atCmd = false;
        i = sqEnd;
        continue;
      }
      if (ch === "\"" || ch === BT) {
        var qCh = ch;
        var dq = i + 1;
        while (dq < n) {
          if (s.charAt(dq) === "\\") { dq += 2; continue; }
          if (s.charAt(dq) === qCh) { dq++; break; }
          dq++;
        }
        var rawDq = s.slice(i, dq);
        var innerDq = (dq <= n && rawDq.length >= 2 && rawDq.charAt(rawDq.length - 1) === qCh) ? rawDq.slice(1, -1) : "";
        if (qCh === "\"" && innerDq.length >= 2 && isJSONBlock(innerDq)) {
          out += "<span class=\"tok-str\">\"</span>" + highlightJSONTokens(innerDq) + "<span class=\"tok-str\">\"</span>";
        } else {
          out += renderJSONStringToken(rawDq, "tok-str");
        }
        atCmd = false;
        i = dq;
        continue;
      }
      var opM = /^(?:2>&1|&&|\|\||>>|<<|[|;&<>()])/.exec(s.slice(i));
      if (opM) {
        out += "<span class=\"tok-op\">" + escapeText(opM[0]) + "</span>";
        if (/^(?:&&|\|\||[|;(])$/.test(opM[0])) atCmd = true;
        i += opM[0].length;
        continue;
      }
      if (ch === "$") {
        var vm = /^\$(?:\{[^}\n]+\}|[A-Za-z_][A-Za-z0-9_]*|[0-9?#@*!$-])/.exec(s.slice(i));
        if (vm) {
          out += "<span class=\"tok-var\">" + escapeText(vm[0]) + "</span>";
          atCmd = false;
          i += vm[0].length;
          continue;
        }
      }
      if (atCmd) {
        var envM = /^([A-Za-z_][A-Za-z0-9_]*)(=)/.exec(s.slice(i));
        if (envM) {
          out += "<span class=\"tok-var\">" + escapeText(envM[1]) + "</span><span class=\"tok-op\">=</span>";
          i += envM[0].length;
          if (i < n && /\s/.test(s.charAt(i))) atCmd = true;
          else atCmd = false;
          continue;
        }
      }
      if (ch === "-" && (i === 0 || /[\s=(]/.test(s.charAt(i - 1))) && /[A-Za-z0-9-]/.test(s.charAt(i + 1) || "")) {
        var flM = /^--?[A-Za-z0-9][A-Za-z0-9_-]*(?:=[^\s'"\x60|;&<>()]+)?/.exec(s.slice(i));
        if (flM) {
          out += "<span class=\"tok-attr\">" + escapeText(flM[0]) + "</span>";
          atCmd = false;
          i += flM[0].length;
          continue;
        }
      }
      var wdM = /^[^\s'"\x60|;&<>()]+/.exec(s.slice(i));
      if (wdM) {
        var wd = wdM[0];
        if (atCmd) {
          out += "<span class=\"tok-fn\">" + escapeText(wd) + "</span>";
          atCmd = false;
        } else if (/^-?\d+(?:\.\d+)?$/.test(wd)) {
          out += "<span class=\"tok-num\">" + escapeText(wd) + "</span>";
        } else {
          out += escapeText(wd);
        }
        i += wd.length;
        continue;
      }
      out += escapeText(ch);
      i++;
    }
    return out;
  }
  function highlightMarkupTokens(s) {
    var out = "";
    var i = 0;
    var n = s.length;
    while (i < n) {
      if (s.slice(i, i + 4) === "<!--") {
        var ce = s.indexOf("-->", i + 4);
        ce = ce < 0 ? n : ce + 3;
        out += "<span class=\"tok-cmt\">" + escapeText(s.slice(i, ce)) + "</span>";
        i = ce;
        continue;
      }
      if (/^<!DOCTYPE/i.test(s.slice(i, i + 9))) {
        var de = s.indexOf(">", i + 2);
        de = de < 0 ? n : de + 1;
        out += "<span class=\"tok-meta\">" + escapeText(s.slice(i, de)) + "</span>";
        i = de;
        continue;
      }
      if (s.charAt(i) === "<" && /^<\/?[A-Za-z][A-Za-z0-9:_-]*/.test(s.slice(i))) {
        var tm = /^(<\/?)([A-Za-z][A-Za-z0-9:_-]*)/.exec(s.slice(i));
        out += "<span class=\"tok-punc\">" + escapeText(tm[1]) + "</span><span class=\"tok-tag\">" + escapeText(tm[2]) + "</span>";
        i += tm[0].length;
        while (i < n) {
          var tc = s.charAt(i);
          if (tc === ">") {
            out += "<span class=\"tok-punc\">&gt;</span>";
            i++;
            break;
          }
          if (tc === "/" && s.charAt(i + 1) === ">") {
            out += "<span class=\"tok-punc\">/&gt;</span>";
            i += 2;
            break;
          }
          if (/\s/.test(tc)) {
            var tw = i + 1;
            while (tw < n && /\s/.test(s.charAt(tw))) tw++;
            out += escapeText(s.slice(i, tw));
            i = tw;
            continue;
          }
          if (tc === "\"" || tc === "'") {
            var tq = tc;
            var qe = s.indexOf(tq, i + 1);
            qe = qe < 0 ? n : qe + 1;
            out += "<span class=\"tok-str\">" + escapeText(s.slice(i, qe)) + "</span>";
            i = qe;
            continue;
          }
          if (tc === "=") {
            out += "<span class=\"tok-punc\">=</span>";
            i++;
            continue;
          }
          var am = /^[^\s"'=<>\/]+/.exec(s.slice(i));
          if (am) {
            out += "<span class=\"tok-attr\">" + escapeText(am[0]) + "</span>";
            i += am[0].length;
            continue;
          }
          out += escapeText(tc);
          i++;
        }
        continue;
      }
      var nextLt = s.indexOf("<", i + 1);
      if (nextLt < 0) {
        out += escapeText(s.slice(i));
        break;
      }
      out += escapeText(s.slice(i, nextLt));
      i = nextLt;
    }
    return out;
  }
  function highlightYAMLTokens(s) {
    return s.split("\n").map(function (ln) {
      if (/^\s*#/.test(ln)) return "<span class=\"tok-cmt\">" + escapeText(ln) + "</span>";
      var km = /^(\s*(?:-\s+)?)([A-Za-z0-9_."'-]+)(\s*[:=])(.*)$/.exec(ln);
      if (!km) return highlightJSONTokens(ln);
      return escapeText(km[1]) + "<span class=\"tok-key\">" + escapeText(km[2]) + "</span><span class=\"tok-punc\">" + escapeText(km[3]) + "</span>" + highlightJSONTokens(km[4]);
    }).join("\n");
  }
  var CODE_KW_MAP = (function () {
    var m = Object.create(null);
    ("func,function,return,if,else,elif,for,while,do,switch,case,default,break,continue," +
     "var,let,const,type,struct,interface,class,extends,implements,import,from,export,package," +
     "defer,go,chan,select,range,map,async,await,try,catch,except,finally,throw,raise,new,delete," +
     "typeof,instanceof,in,of,with,as,yield,lambda,pass,global,nonlocal,pub,fn,mut,impl,match," +
     "use,mod,trait,enum,where,static,public,private,protected,readonly,override,final").split(",").forEach(function (w) { m[w] = 1; });
    return m;
  })();
  var SQL_KW_MAP = (function () {
    var m = Object.create(null);
    ("select,from,where,insert,into,values,update,set,delete,join,left,right,inner,outer,on,as," +
     "and,or,not,is,in,exists,between,like,ilike,group,order,by,having,limit,offset,union,all," +
     "distinct,create,alter,drop,table,index,view,primary,key,foreign,references,constraint," +
     "default,with,returning,case,when,then,else,end,asc,desc,count,sum,avg,min,max,coalesce").split(",").forEach(function (w) { m[w] = 1; });
    return m;
  })();
  var CODE_TYPE_MAP = (function () {
    var m = Object.create(null);
    ("string,int,int8,int16,int32,int64,uint,uint8,uint16,uint32,uint64,uintptr,float32,float64," +
     "bool,byte,rune,error,any,void,number,boolean,bigint,symbol,never,unknown,object,dict,list," +
     "tuple,set,str,bytes,Self,Option,Result,Vec,Box,String,Promise,Map,Set,Array,Error,Context").split(",").forEach(function (w) { m[w] = 1; });
    return m;
  })();
  function highlightGeneralCodeTokens(s, lang) {
    var out = "";
    var i = 0;
    var n = s.length;
    var hashComments = (lang === "python" || lang === "ruby" || lang === "toml" || lang === "r" || lang === "perl");
    var isSQL = (lang === "sql");
    while (i < n) {
      var ch = s.charAt(i);
      if (/\s/.test(ch)) {
        var ws = i + 1;
        while (ws < n && /\s/.test(s.charAt(ws))) ws++;
        out += escapeText(s.slice(i, ws));
        i = ws;
        continue;
      }
      if (ch === "/" && s.charAt(i + 1) === "/") {
        var nl = s.indexOf("\n", i + 2);
        if (nl < 0) nl = n;
        out += "<span class=\"tok-cmt\">" + escapeText(s.slice(i, nl)) + "</span>";
        i = nl;
        continue;
      }
      if (ch === "/" && s.charAt(i + 1) === "*") {
        var ce = s.indexOf("*/", i + 2);
        ce = ce < 0 ? n : ce + 2;
        out += "<span class=\"tok-cmt\">" + escapeText(s.slice(i, ce)) + "</span>";
        i = ce;
        continue;
      }
      if (isSQL && ch === "-" && s.charAt(i + 1) === "-") {
        var snl = s.indexOf("\n", i + 2);
        if (snl < 0) snl = n;
        out += "<span class=\"tok-cmt\">" + escapeText(s.slice(i, snl)) + "</span>";
        i = snl;
        continue;
      }
      if (hashComments && ch === "#") {
        var hnl = s.indexOf("\n", i + 1);
        if (hnl < 0) hnl = n;
        out += "<span class=\"tok-cmt\">" + escapeText(s.slice(i, hnl)) + "</span>";
        i = hnl;
        continue;
      }
      if ((ch === "\"" || ch === "'") && s.slice(i, i + 3) === ch + ch + ch) {
        var tq = ch + ch + ch;
        var te = s.indexOf(tq, i + 3);
        te = te < 0 ? n : te + 3;
        out += "<span class=\"tok-str\">" + escapeText(s.slice(i, te)) + "</span>";
        i = te;
        continue;
      }
      if (ch === "\"" || ch === "'" || ch === BT) {
        var qCh = ch;
        var j = i + 1;
        while (j < n) {
          if (s.charAt(j) === "\\" && qCh !== BT) { j += 2; continue; }
          if (s.charAt(j) === "\n" && qCh !== BT) break;
          if (s.charAt(j) === qCh) { j++; break; }
          j++;
        }
        out += renderJSONStringToken(s.slice(i, j), "tok-str");
        i = j;
        continue;
      }
      if (ch === "@" && /[A-Za-z_]/.test(s.charAt(i + 1) || "")) {
        var dm = /^@[A-Za-z_][A-Za-z0-9_.]*/.exec(s.slice(i));
        if (dm) {
          out += "<span class=\"tok-meta\">" + escapeText(dm[0]) + "</span>";
          i += dm[0].length;
          continue;
        }
      }
      if (ch >= "0" && ch <= "9") {
        var nm = /^(?:0[xX][0-9a-fA-F_]+|0[bB][01_]+|0[oO][0-7_]+|\d[\d_]*(?:\.[\d_]+)?(?:[eE][+-]?\d+)?)/.exec(s.slice(i));
        if (nm) {
          out += "<span class=\"tok-num\">" + escapeText(nm[0]) + "</span>";
          i += nm[0].length;
          continue;
        }
      }
      if (/[A-Za-z_$]/.test(ch)) {
        var im = /^[A-Za-z_$][A-Za-z0-9_$]*/.exec(s.slice(i));
        var word = im[0];
        var nextPos = i + word.length;
        var look = nextPos;
        while (look < n && (s.charAt(look) === " " || s.charAt(look) === "\t")) look++;
        var nextNonWs = s.charAt(look);
        if (word === "true" || word === "false" || word === "True" || word === "False") {
          out += "<span class=\"tok-bool\">" + escapeText(word) + "</span>";
        } else if (word === "null" || word === "nil" || word === "None" || word === "undefined" || (isSQL && word.toLowerCase() === "null")) {
          out += "<span class=\"tok-null\">" + escapeText(word) + "</span>";
        } else if ((isSQL && SQL_KW_MAP[word.toLowerCase()]) || (!isSQL && CODE_KW_MAP[word])) {
          out += "<span class=\"tok-kw\">" + escapeText(word) + "</span>";
        } else if (CODE_TYPE_MAP[word]) {
          out += "<span class=\"tok-type\">" + escapeText(word) + "</span>";
        } else if (nextNonWs === "(") {
          out += "<span class=\"tok-fn\">" + escapeText(word) + "</span>";
        } else if (/^[A-Z][A-Za-z0-9_]*$/.test(word) && /[a-z]/.test(word)) {
          out += "<span class=\"tok-type\">" + escapeText(word) + "</span>";
        } else {
          out += escapeText(word);
        }
        i = nextPos;
        continue;
      }
      if ("{}()[];,.:+-*/%=<>!&|^~?".indexOf(ch) >= 0) {
        out += "<span class=\"tok-punc\">" + escapeText(ch) + "</span>";
        i++;
        continue;
      }
      out += escapeText(ch);
      i++;
    }
    return out;
  }
  function highlightCodeHTML(rawCode, rawLang, opts) {
    var s = String(rawCode == null ? "" : rawCode);
    if (!s) return "";
    var cap = 120000;
    var tail = "";
    if (s.length > cap) {
      tail = escapeText(s.slice(cap));
      s = s.slice(0, cap);
    }
    var lang = normalizeCodeLang(rawLang);
    if (opts && opts.numbered) {
      var hEnd = opts.headerEndLine || 0;
      var numRe = /^(\s*\d{1,6}\s*(?::|→)\s?)(.*)$/;
      var outNum = s.split("\n").map(function (ln, idx) {
        if (idx < hEnd) return "<span class=\"tok-meta\">" + escapeText(ln) + "</span>";
        var m = numRe.exec(ln);
        if (!m) return escapeText(ln);
        return "<span class=\"tok-ln\">" + escapeText(m[1]) + "</span>" + highlightCodeHTML(m[2], lang);
      }).join("\n");
      return outNum + tail;
    }
    var body = "";
    if (lang === "json" || lang === "jsonl") body = highlightJSONTokens(s);
    else if (lang === "diff") body = highlightDiffTokens(s);
    else if (lang === "sh") body = highlightShellTokens(s);
    else if (lang === "html") body = highlightMarkupTokens(s);
    else if (lang === "yaml" || lang === "toml" || lang === "ini" || lang === "env") body = highlightYAMLTokens(s);
    else body = highlightGeneralCodeTokens(s, lang);
    return body + tail;
  }
  function buildCodeBlockHTML(rawCode, rawLang) {
    var codeStr = String(rawCode == null ? "" : rawCode);
    var explicitLang = trimStr(rawLang || "");
    var normLang = normalizeCodeLang(explicitLang);
    var metaLbl = "";
    if (!normLang || normLang === "json" || normLang === "jsonl") {
      var jp = parseJSONPayload(codeStr);
      if (jp.isJSON) {
        codeStr = jp.formatted;
        if (!normLang) normLang = jp.lang;
        if (!explicitLang) explicitLang = jp.lang;
        if (jp.wasCompact) metaLbl = "formatted";
      }
    }
    if (!normLang) {
      normLang = detectRawSourceLang(codeStr) || "code";
    }
    var badgeText = explicitLang || normLang || "code";
    var highlighted = highlightCodeHTML(codeStr, normLang);
    var metaHTML = metaLbl ? ("<span class=\"code-meta-pill\">" + escapeText(metaLbl) + "</span>") : "";
    return "<div class=\"md-codeblock\" data-code-lang=\"" + escapeAttr(normLang) + "\">" +
      "<div class=\"md-codehead\" data-ui-chrome=\"1\"><span class=\"md-codelang\">" + escapeText(badgeText) + "</span>" + metaHTML +
      "<button type=\"button\" class=\"code-copy-btn\" data-copy-code=\"1\">Copy</button></div>" +
      "<pre class=\"code-hl\"><code>" + highlighted + "</code></pre></div>";
  }
  function safeMarkdownHref(rawUrl) {
    var u = trimStr(rawUrl);
    if (!u) return "";
    if (u.charAt(0) === "#" || (u.charAt(0) === "/" && u.charAt(1) !== "/" && u.charAt(1) !== "\\")) return u;
    if (/^(https?:|mailto:)/i.test(u)) return u;
    return "";
  }
  function parseMdLinkAt(s, bracketIdx) {
    if (s.charAt(bracketIdx) !== "[") return null;
    var depth = 0;
    var closeBracket = -1;
    for (var k = bracketIdx; k < s.length; k++) {
      var c = s.charAt(k);
      if (c === "\\") { k++; continue; }
      if (c === "[") depth++;
      else if (c === "]") {
        depth--;
        if (depth === 0) { closeBracket = k; break; }
      }
    }
    if (closeBracket < 0 || s.charAt(closeBracket + 1) !== "(") return null;
    var pDepth = 1;
    var pIdx = closeBracket + 2;
    var closeParen = -1;
    while (pIdx < s.length) {
      var pc = s.charAt(pIdx);
      if (pc === "\\") { pIdx += 2; continue; }
      if (pc === "(") pDepth++;
      else if (pc === ")") {
        pDepth--;
        if (pDepth === 0) { closeParen = pIdx; break; }
      }
      pIdx++;
    }
    if (closeParen < 0) return null;
    var inner = trimStr(s.slice(closeBracket + 2, closeParen));
    var urlPart = inner;
    var titleMatch = /^(\S+)\s+(?:"[^"]*"|'[^']*')$/.exec(inner);
    if (titleMatch) urlPart = titleMatch[1];
    if (urlPart.charAt(0) === "<" && urlPart.charAt(urlPart.length - 1) === ">") {
      urlPart = urlPart.slice(1, -1);
    }
    if (/\s/.test(urlPart)) return null;
    return {
      label: s.slice(bracketIdx + 1, closeBracket),
      url: urlPart,
      end: closeParen + 1
    };
  }
  function findClosingDelim(s, fromIdx, delim, wordBound) {
    var dLen = delim.length;
    var dCh = delim.charAt(0);
    for (var pos = fromIdx; pos <= s.length - dLen; pos++) {
      if (s.charAt(pos) === "\\") { pos++; continue; }
      if (s.charAt(pos) === BT) {
        var tk = pos;
        while (tk < s.length && s.charAt(tk) === BT) tk++;
        var tLen = tk - pos;
        var closeTk = s.indexOf(s.slice(pos, tk), tk);
        if (closeTk >= 0) { pos = closeTk + tLen - 1; continue; }
      }
      if (s.slice(pos, pos + dLen) !== delim) continue;
      if (dLen === 1 && s.charAt(pos + 1) === dCh) {
        while (pos + 1 < s.length && s.charAt(pos + 1) === dCh) pos++;
        continue;
      }
      if (pos === fromIdx || /\s/.test(s.charAt(pos - 1))) continue;
      if (wordBound && pos + dLen < s.length && isWordChar(s.charAt(pos + dLen))) continue;
      return pos;
    }
    return -1;
  }
  function parseInlineMarkdown(raw) {
    var s = String(raw == null ? "" : raw);
    var out = "";
    var i = 0;
    while (i < s.length) {
      var ch = s.charAt(i);
      if (ch === "\\" && i + 1 < s.length && /^[\\*_{}\[\]()#+\-.!~|<>\x60]$/.test(s.charAt(i + 1))) {
        out += escapeText(s.charAt(i + 1));
        i += 2;
        continue;
      }
      if (ch === BT) {
        var tEnd = i;
        while (tEnd < s.length && s.charAt(tEnd) === BT) tEnd++;
        var ticks = s.slice(i, tEnd);
        var tLen = ticks.length;
        var searchAt = tEnd;
        var foundTick = -1;
        while (searchAt <= s.length - tLen) {
          var cand = s.indexOf(ticks, searchAt);
          if (cand < 0) break;
          var beforeOk = cand === 0 || s.charAt(cand - 1) !== BT;
          var afterOk = cand + tLen >= s.length || s.charAt(cand + tLen) !== BT;
          if (beforeOk && afterOk) { foundTick = cand; break; }
          while (cand < s.length && s.charAt(cand) === BT) cand++;
          searchAt = cand;
        }
        if (foundTick >= 0) {
          var codeInner = s.slice(tEnd, foundTick);
          if (codeInner.length >= 2 && codeInner.charAt(0) === " " && codeInner.charAt(codeInner.length - 1) === " " && /\S/.test(codeInner)) {
            codeInner = codeInner.slice(1, -1);
          }
          out += "<code>" + escapeText(codeInner) + "</code>";
          i = foundTick + tLen;
          continue;
        }
        out += escapeText(ticks);
        i = tEnd;
        continue;
      }
      if (ch === "!" && s.charAt(i + 1) === "[") {
        var imgLink = parseMdLinkAt(s, i + 1);
        if (imgLink) {
          var safeImg = safeMarkdownHref(imgLink.url);
          if (safeImg && safeImg.charAt(0) === "/") {
            var mdThumb = safeImg.replace(/\/(s|runs)\/([^/?#]+)\/frames\/(\d+)/, "/$1/$2/thumb/$3");
            if (mdThumb !== safeImg) {
              out += "<img class=\"md-img\" loading=\"lazy\" decoding=\"async\" src=\"" + escapeAttr(mdThumb) + "\" data-thumb-src=\"" + escapeAttr(mdThumb) + "\" data-full-src=\"" + escapeAttr(safeImg) + "\" alt=\"" + escapeAttr(imgLink.label) + "\">";
            } else {
              out += "<img class=\"md-img\" src=\"" + escapeAttr(safeImg) + "\" alt=\"" + escapeAttr(imgLink.label) + "\">";
            }
          } else if (safeImg) {
            out += "<a class=\"md-link\" href=\"" + escapeAttr(safeImg) + "\" target=\"_blank\" rel=\"noopener noreferrer\">" + escapeText(imgLink.label || imgLink.url) + "</a>";
          } else {
            out += escapeText(s.slice(i, imgLink.end));
          }
          i = imgLink.end;
          continue;
        }
      }
      if (ch === "[") {
        var mdLink = parseMdLinkAt(s, i);
        if (mdLink) {
          var safeHref = safeMarkdownHref(mdLink.url);
          if (safeHref) {
            var extAttr = /^https?:/i.test(safeHref) ? " target=\"_blank\" rel=\"noopener noreferrer\"" : "";
            out += "<a class=\"md-link\" href=\"" + escapeAttr(safeHref) + "\"" + extAttr + ">" + parseInlineMarkdown(mdLink.label) + "</a>";
          } else {
            out += parseInlineMarkdown(mdLink.label) + " (" + escapeText(mdLink.url) + ")";
          }
          i = mdLink.end;
          continue;
        }
      }
      if (ch === "<") {
        var autoM = /^<(https?:\/\/[^\s<>]+)>/i.exec(s.slice(i));
        if (autoM) {
          out += "<a class=\"md-link\" href=\"" + escapeAttr(autoM[1]) + "\" target=\"_blank\" rel=\"noopener noreferrer\">" + escapeText(autoM[1]) + "</a>";
          i += autoM[0].length;
          continue;
        }
      }
      if ((ch === "h" || ch === "H") && (i === 0 || !/[A-Za-z0-9]/.test(s.charAt(i - 1))) && /^https?:\/\/\S/i.test(s.slice(i))) {
        var rawUrlM = /^https?:\/\/[^\s<>"\x60]+/i.exec(s.slice(i));
        if (rawUrlM) {
          var uStr = rawUrlM[0];
          while (uStr.length > 8 && /[.,;:!?]$/.test(uStr)) uStr = uStr.slice(0, -1);
          while (uStr.charAt(uStr.length - 1) === ")") {
            var opens = (uStr.match(/\(/g) || []).length;
            var closes = (uStr.match(/\)/g) || []).length;
            if (closes > opens) uStr = uStr.slice(0, -1);
            else break;
          }
          out += "<a class=\"md-link\" href=\"" + escapeAttr(uStr) + "\" target=\"_blank\" rel=\"noopener noreferrer\">" + escapeText(uStr) + "</a>";
          i += uStr.length;
          continue;
        }
      }
      if (s.slice(i, i + 3) === "***" && i + 3 < s.length && !/\s/.test(s.charAt(i + 3))) {
        var c3 = findClosingDelim(s, i + 3, "***", false);
        if (c3 >= 0) {
          out += "<strong><em>" + parseInlineMarkdown(s.slice(i + 3, c3)) + "</em></strong>";
          i = c3 + 3;
          continue;
        }
      }
      if (s.slice(i, i + 2) === "**" && i + 2 < s.length && !/\s/.test(s.charAt(i + 2))) {
        var c2 = findClosingDelim(s, i + 2, "**", false);
        if (c2 >= 0) {
          out += "<strong>" + parseInlineMarkdown(s.slice(i + 2, c2)) + "</strong>";
          i = c2 + 2;
          continue;
        }
      }
      if (s.slice(i, i + 2) === "__" && (i === 0 || !isWordChar(s.charAt(i - 1))) && i + 2 < s.length && !/\s/.test(s.charAt(i + 2))) {
        var cu2 = findClosingDelim(s, i + 2, "__", true);
        if (cu2 >= 0) {
          out += "<strong>" + parseInlineMarkdown(s.slice(i + 2, cu2)) + "</strong>";
          i = cu2 + 2;
          continue;
        }
      }
      if (s.slice(i, i + 2) === "~~" && i + 2 < s.length && !/\s/.test(s.charAt(i + 2))) {
        var cs2 = findClosingDelim(s, i + 2, "~~", false);
        if (cs2 >= 0) {
          out += "<del>" + parseInlineMarkdown(s.slice(i + 2, cs2)) + "</del>";
          i = cs2 + 2;
          continue;
        }
      }
      if (ch === "*" && s.charAt(i + 1) !== "*" && i + 1 < s.length && !/\s/.test(s.charAt(i + 1))) {
        var c1 = findClosingDelim(s, i + 1, "*", false);
        if (c1 >= 0) {
          out += "<em>" + parseInlineMarkdown(s.slice(i + 1, c1)) + "</em>";
          i = c1 + 1;
          continue;
        }
      }
      if (ch === "_" && (i === 0 || !isWordChar(s.charAt(i - 1))) && s.charAt(i + 1) !== "_" && i + 1 < s.length && !/\s/.test(s.charAt(i + 1))) {
        var cu1 = findClosingDelim(s, i + 1, "_", true);
        if (cu1 >= 0) {
          out += "<em>" + parseInlineMarkdown(s.slice(i + 1, cu1)) + "</em>";
          i = cu1 + 1;
          continue;
        }
      }
      out += escapeText(ch);
      i++;
    }
    return out;
  }
  function isMdFenceOpen(ln) { return /^\s{0,3}(\x60{3,}|~{3,})(.*)$/.exec(ln); }
  function isMdRuleLine(ln) { return /^\s{0,3}(?:(?:-\s*){3,}|(?:\*\s*){3,}|(?:_\s*){3,})\s*$/.test(ln); }
  function matchMdHeading(ln) { return /^\s{0,3}(#{1,6})\s+(.*?)(?:\s+#+\s*)?$/.exec(ln); }
  function isMdTableSep(ln) {
    var t = trimStr(ln);
    if (!t || t.indexOf("-") < 0 || t.indexOf("|") < 0) return false;
    return /^\|?\s*:?-{2,}:?\s*(?:\|\s*:?-{2,}:?\s*)*\|?$/.test(t);
  }
  function splitMdTableCells(ln) {
    var s = trimStr(ln);
    if (s.charAt(0) === "|") s = s.slice(1);
    if (s.length > 0 && s.charAt(s.length - 1) === "|" && s.charAt(s.length - 2) !== "\\") s = s.slice(0, -1);
    var cells = [];
    var cur = "";
    for (var i = 0; i < s.length; i++) {
      if (s.charAt(i) === "\\" && s.charAt(i + 1) === "|") { cur += "|"; i++; continue; }
      if (s.charAt(i) === BT) {
        var tk = i;
        while (tk < s.length && s.charAt(tk) === BT) tk++;
        var close = s.indexOf(s.slice(i, tk), tk);
        if (close >= 0) { cur += s.slice(i, close + (tk - i)); i = close + (tk - i) - 1; continue; }
      }
      if (s.charAt(i) === "|") { cells.push(trimStr(cur)); cur = ""; continue; }
      cur += s.charAt(i);
    }
    cells.push(trimStr(cur));
    return cells;
  }
  function matchMdListLine(ln) {
    var um = /^(\s*)([-*+])\s+(.*)$/.exec(ln);
    if (um) return {ordered: false, indent: um[1].replace(/\t/g, "    ").length, start: 1, content: um[3]};
    var om = /^(\s*)(\d{1,9})[.)]\s+(.*)$/.exec(ln);
    if (om) return {ordered: true, indent: om[1].replace(/\t/g, "    ").length, start: Number(om[2]) || 1, content: om[3]};
    return null;
  }
  function renderMdListBlock(lines, startIdx, depth) {
    var first = matchMdListLine(lines[startIdx]);
    if (!first) return {html: "", nextIdx: startIdx + 1};
    var baseIndent = first.indent;
    var ordered = first.ordered;
    var tag = ordered ? "ol" : "ul";
    var startAttr = (ordered && first.start !== 1) ? (" start=\"" + String(first.start) + "\"") : "";
    var html = "<" + tag + startAttr + ">";
    var idx = startIdx;
    while (idx < lines.length) {
      var curLine = lines[idx];
      if (!trimStr(curLine)) {
        if (idx + 1 < lines.length) {
          var afterBlank = matchMdListLine(lines[idx + 1]);
          if (afterBlank && afterBlank.indent === baseIndent && afterBlank.ordered === ordered) {
            idx++;
            continue;
          }
        }
        break;
      }
      if (isMdFenceOpen(curLine) || isMdRuleLine(curLine) || matchMdHeading(curLine)) break;
      var item = matchMdListLine(curLine);
      if (!item || item.indent < baseIndent) break;
      if (item.indent > baseIndent) {
        var orphanSub = renderMdListBlock(lines, idx, depth + 1);
        html += orphanSub.html;
        idx = orphanSub.nextIdx;
        continue;
      }
      if (item.ordered !== ordered) break;
      var itemTextLines = [item.content];
      var subBlocksHTML = "";
      idx++;
      while (idx < lines.length) {
        var nextLn = lines[idx];
        if (!trimStr(nextLn)) break;
        if (isMdFenceOpen(nextLn) || isMdRuleLine(nextLn) || matchMdHeading(nextLn)) break;
        var nextItem = matchMdListLine(nextLn);
        if (nextItem) {
          if (nextItem.indent >= baseIndent + 2 && depth < 6) {
            var subRes = renderMdListBlock(lines, idx, depth + 1);
            subBlocksHTML += subRes.html;
            idx = subRes.nextIdx;
            continue;
          }
          break;
        }
        var leadSpaces = (/^(\s*)/.exec(nextLn)[1] || "").replace(/\t/g, "    ").length;
        if (leadSpaces >= baseIndent + 2 && !subBlocksHTML) {
          itemTextLines.push(trimStr(nextLn));
          idx++;
        } else {
          break;
        }
      }
      var firstLineTxt = itemTextLines[0] || "";
      var taskM = /^\[( |x|X)\]\s+(.*)$/.exec(firstLineTxt);
      if (taskM) {
        var checked = taskM[1].toLowerCase() === "x";
        itemTextLines[0] = taskM[2];
        var taskInline = itemTextLines.map(parseInlineMarkdown).join("<br>");
        html += "<li class=\"md-task-item\"><input type=\"checkbox\" class=\"md-task-box\" disabled" + (checked ? " checked" : "") + "><span>" + taskInline + subBlocksHTML + "</span></li>";
      } else {
        var inlineJoined = itemTextLines.map(parseInlineMarkdown).join("<br>");
        html += "<li>" + inlineJoined + subBlocksHTML + "</li>";
      }
    }
    html += "</" + tag + ">";
    return {html: html, nextIdx: Math.max(startIdx + 1, idx)};
  }
  function markdownToSafeHTML(raw, depth) {
    depth = depth || 0;
    var norm = String(raw == null ? "" : raw).replace(/\r\n?/g, "\n");
    if (!trimStr(norm)) return "";
    var lines = norm.split("\n");
    var blocks = [];
    var li = 0;
    while (li < lines.length) {
      var line = lines[li];
      if (!trimStr(line)) { li++; continue; }

      var fence = isMdFenceOpen(line);
      if (fence) {
        var fenceToken = fence[1];
        var fenceCh = fenceToken.charAt(0);
        var fenceLen = fenceToken.length;
        var lang = trimStr(fence[2] || "").split(/\s+/)[0] || "";
        var codeLines = [];
        li++;
        while (li < lines.length) {
          var closeCandidate = trimStr(lines[li]);
          if (closeCandidate.length >= fenceLen && closeCandidate.charAt(0) === fenceCh && new RegExp("^" + (fenceCh === BT ? "\\x60" : "~") + "{" + fenceLen + ",}\\s*$").test(closeCandidate)) {
            li++;
            break;
          }
          codeLines.push(lines[li]);
          li++;
        }
        blocks.push(buildCodeBlockHTML(codeLines.join("\n"), lang));
        continue;
      }

      if (isMdRuleLine(line)) {
        blocks.push("<hr>");
        li++;
        continue;
      }

      var hm = matchMdHeading(line);
      if (hm) {
        var lvl = Math.min(6, Math.max(1, hm[1].length));
        blocks.push("<h" + lvl + ">" + parseInlineMarkdown(hm[2]) + "</h" + lvl + ">");
        li++;
        continue;
      }

      if (line.indexOf("|") >= 0 && li + 1 < lines.length && isMdTableSep(lines[li + 1])) {
        var headCells = splitMdTableCells(line);
        var alignCells = splitMdTableCells(lines[li + 1]);
        var aligns = headCells.map(function (_c, ci) {
          var sp = alignCells[ci] || "";
          var leftC = sp.charAt(0) === ":";
          var rightC = sp.charAt(sp.length - 1) === ":";
          if (leftC && rightC) return "center";
          if (rightC) return "right";
          return "";
        });
        li += 2;
        var bodyRows = [];
        while (li < lines.length) {
          var rLn = lines[li];
          if (!trimStr(rLn) || rLn.indexOf("|") < 0 || isMdFenceOpen(rLn) || isMdRuleLine(rLn) || matchMdHeading(rLn)) break;
          bodyRows.push(splitMdTableCells(rLn));
          li++;
        }
        var tHTML = "<div class=\"md-table-wrap\"><table><thead><tr>";
        headCells.forEach(function (hc, ci) {
          var st = aligns[ci] ? (" style=\"text-align:" + aligns[ci] + "\"") : "";
          tHTML += "<th" + st + ">" + parseInlineMarkdown(hc) + "</th>";
        });
        tHTML += "</tr></thead>";
        if (bodyRows.length) {
          tHTML += "<tbody>";
          bodyRows.forEach(function (row) {
            tHTML += "<tr>";
            for (var ci = 0; ci < headCells.length; ci++) {
              var st = aligns[ci] ? (" style=\"text-align:" + aligns[ci] + "\"") : "";
              tHTML += "<td" + st + ">" + parseInlineMarkdown(row[ci] || "") + "</td>";
            }
            tHTML += "</tr>";
          });
          tHTML += "</tbody>";
        }
        tHTML += "</table></div>";
        blocks.push(tHTML);
        continue;
      }

      if (depth < 6 && /^\s{0,3}>\s?/.test(line)) {
        var qLines = [];
        while (li < lines.length && /^\s{0,3}>\s?/.test(lines[li])) {
          qLines.push(lines[li].replace(/^\s{0,3}>\s?/, ""));
          li++;
        }
        var alertType = "";
        var alertLbl = "";
        if (qLines.length > 0) {
          var alertM = /^\s*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*(.*)$/i.exec(qLines[0]);
          if (alertM) {
            var alertMap = {note: "Note", tip: "Tip", important: "Important", warning: "Warning", caution: "Caution"};
            var kAlert = alertM[1].toLowerCase();
            if (Object.prototype.hasOwnProperty.call(alertMap, kAlert)) {
              alertType = kAlert === "note" ? "note" : (kAlert === "tip" ? "tip" : (kAlert === "important" ? "important" : (kAlert === "warning" ? "warning" : "caution")));
              alertLbl = alertMap[alertType];
            }
            if (alertM[2]) qLines[0] = alertM[2];
            else qLines.shift();
          }
        }
        var innerQuote = markdownToSafeHTML(qLines.join("\n"), depth + 1);
        if (alertType) {
          blocks.push("<blockquote class=\"md-alert md-alert-" + alertType + "\"><div class=\"md-alert-title\">" + escapeText(alertLbl) + "</div>" + innerQuote + "</blockquote>");
        } else {
          blocks.push("<blockquote>" + innerQuote + "</blockquote>");
        }
        continue;
      }

      if (matchMdListLine(line)) {
        var listRes = renderMdListBlock(lines, li, depth);
        blocks.push(listRes.html);
        li = listRes.nextIdx;
        continue;
      }

      if (isStandaloneJSONParagraph(line)) {
        blocks.push(buildCodeBlockHTML(line, ""));
        li++;
        continue;
      }

      var paraLines = [line];
      li++;
      while (li < lines.length) {
        var pLn = lines[li];
        if (!trimStr(pLn)) break;
        if (isMdFenceOpen(pLn) || isMdRuleLine(pLn) || matchMdHeading(pLn)) break;
        if (depth < 6 && /^\s{0,3}>\s?/.test(pLn)) break;
        if (matchMdListLine(pLn)) break;
        if (pLn.indexOf("|") >= 0 && li + 1 < lines.length && isMdTableSep(lines[li + 1])) break;
        if (trimStr(pLn).charAt(0) === "{" && isStandaloneJSONParagraph(pLn)) break;
        paraLines.push(pLn);
        li++;
      }
      var joinedPara = paraLines.join("\n");
      if (isStandaloneJSONParagraph(joinedPara)) {
        blocks.push(buildCodeBlockHTML(joinedPara, ""));
      } else {
        blocks.push("<p>" + paraLines.map(parseInlineMarkdown).join("<br>") + "</p>");
      }
    }
    return blocks.join("");
  }
  function stripMarkdownSyntax(s) {
    var out = String(s == null ? "" : s).replace(/\r\n?/g, "\n");
    out = out.replace(/^\s{0,3}(\x60{3,}|~{3,})[^\n]*\n?/gm, "");
    out = out.replace(/^\s{0,3}#{1,6}\s+/gm, "");
    out = out.replace(/^\s{0,3}>\s?(?:\[!(?:NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*)?/gim, "");
    out = out.replace(/^\s*(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\]\s+)?/gm, "");
    out = out.replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1");
    out = out.replace(/\[([^\]]+)\]\([^)]*\)/g, "$1");
    out = out.replace(/(\*\*\*|\*\*|__|~~|\x60+)/g, "");
    out = out.replace(/(^|[\s([{"'])\*([^\s*](?:.*?[^\s*])?)\*/g, "$1$2");
    out = out.replace(/(^|[^A-Za-z0-9_])_([^\s_](?:.*?[^\s_])?)_(?=$|[^A-Za-z0-9_])/g, "$1$2");
    return trimStr(out);
  }
  var MD_BLOCK_TAGS = {P:1, DIV:1, PRE:1, H1:1, H2:1, H3:1, H4:1, H5:1, H6:1, LI:1, UL:1, OL:1, TR:1, TABLE:1, BLOCKQUOTE:1, HR:1};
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
          segs.push({node: node, start: start, end: vText.length});
        }
        return;
      }
      if (node.nodeType !== 1) return;
      if (node.hasAttribute && node.hasAttribute("data-ui-chrome")) return;
      var tag = node.tagName ? node.tagName.toUpperCase() : "";
      if (tag === "BR") { vText += "\n"; return; }
      var isBlock = !!MD_BLOCK_TAGS[tag];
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
    return {text: vText, segs: segs};
  }
  function findNormWhitespaceSpan(hay, needle) {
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
    var at = normHay.indexOf(nClean);
    if (at < 0) return null;
    var origStart = normMap[at];
    var origEnd = normMap[at + nClean.length - 1] + 1;
    return {start: origStart, end: origEnd};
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
    return {start: idxMap[at], end: idxMap[at + nCompact.length - 1] + 1};
  }
  function findPinQuoteInVirtualText(vText, rawQuote) {
    var q = String(rawQuote || "");
    if (!q || !vText) return null;
    var at = vText.indexOf(q);
    if (at >= 0) return {start: at, end: at + q.length};
    var tq = trimStr(q);
    if (tq) {
      at = vText.indexOf(tq);
      if (at >= 0) return {start: at, end: at + tq.length};
      var wsSpan = findNormWhitespaceSpan(vText, tq);
      if (wsSpan) return wsSpan;
      var noWsSpan = findNoWhitespaceSpan(vText, tq);
      if (noWsSpan) return noWsSpan;
      var stripped = stripMarkdownSyntax(tq);
      if (stripped) {
        at = vText.indexOf(stripped);
        if (at >= 0) return {start: at, end: at + stripped.length};
        var strippedSpan = findNormWhitespaceSpan(vText, stripped);
        if (strippedSpan) return strippedSpan;
      }
    }
    return null;
  }
  function applyHighlightsToDOM(container, terms, entryPins, mIdx, fieldName) {
    if (!container) return;
    var hasTerms = !!(terms && terms.length);
    var quotes = [];
    if (!hasTerms && entryPins && entryPins.length) {
      entryPins.forEach(function (pn, pi) {
        if (!pn || !pn.selected_text) return;
        if (fieldName && pn.field && pn.field !== fieldName) return;
        var q = String(pn.selected_text);
        var isSel = (typeof isSelectedAnn === "function") ? isSelectedAnn(mIdx, "pin", pi) : false;
        if (q) quotes.push({q: q, idx: pi, text: pn.text || "", sel: isSel});
      });
    }
    if (!hasTerms && !quotes.length) return;
    var mapped = collectDOMTextMap(container);
    if (!mapped.text || !mapped.segs.length) return;
    var vLen = mapped.text.length;
    var tags = new Array(vLen);
    var anyHit = false;
    if (hasTerms) {
      for (var ti = 0; ti < terms.length; ti++) {
        var spec = terms[ti];
        if (!spec || spec.noHighlight) continue;
        var spans = findNeedleSpansInText(mapped.text, spec);
        if (spans.length) {
          for (var si = 0; si < spans.length; si++) {
            for (var k = spans[si][0]; k < spans[si][1] && k < vLen; k++) { tags[k] = "search"; anyHit = true; }
          }
        } else {
          var needleStr = (typeof spec === "string") ? spec : (spec.value || "");
          if (needleStr && !spec.exact && !spec.wildcard && /[:{}\[\],]/.test(needleStr)) {
            var tolSpan = findNoWhitespaceSpan(mapped.text.toLowerCase(), needleStr.toLowerCase());
            if (tolSpan) {
              for (var tk = tolSpan.start; tk < tolSpan.end && tk < vLen; tk++) { tags[tk] = "search"; anyHit = true; }
            }
          }
        }
      }
    } else {
      quotes.forEach(function (item) {
        var span = findPinQuoteInVirtualText(mapped.text, item.q);
        if (span) {
          for (var k = span.start; k < span.end && k < vLen; k++) {
            tags[k] = item;
            anyHit = true;
          }
        }
      });
    }
    if (!anyHit) return;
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
        var curTag = tags[p] || null;
        var q = p + 1;
        while (q < nEnd && (tags[q] || null) === curTag) q++;
        var sliceTxt = txt.slice(p - nStart, q - nStart);
        if (!curTag) {
          frag.appendChild(document.createTextNode(sliceTxt));
        } else if (curTag === "search") {
          var mk = document.createElement("mark");
          mk.textContent = sliceTxt;
          frag.appendChild(mk);
        } else {
          var pmk = document.createElement("mark");
          pmk.className = "pin-quote-mark" + (curTag.sel ? " is-selected" : "");
          pmk.setAttribute("data-pin-moment", String(mIdx));
          pmk.setAttribute("data-pin-idx", String(curTag.idx));
          pmk.title = "Pin #" + (curTag.idx + 1) + ": " + curTag.text;
          pmk.textContent = sliceTxt;
          frag.appendChild(pmk);
        }
        p = q;
      }
      seg.node.parentNode.replaceChild(frag, seg.node);
    });
  }
  function renderHighlightedCodeHTML(rawCode, rawLang, terms, entryPins, mIdx, fieldName, hlOpts) {
    var codeHolder = document.createElement("code");
    codeHolder.innerHTML = highlightCodeHTML(rawCode, rawLang, hlOpts);
    applyHighlightsToDOM(codeHolder, terms, entryPins, mIdx, fieldName);
    return codeHolder.innerHTML;
  }
  function createCodePanelNode(info, panelExtraCls, preCls, terms, entryPins, mIdx, fieldName, secLabel) {
    var normLang = normalizeCodeLang(info.lang || "code") || "code";
    var badgeText = info.displayLang || normLang;
    var wrap = document.createElement("div");
    wrap.className = "code-panel" + (panelExtraCls ? (" " + panelExtraCls) : "");
    wrap.setAttribute("data-code-lang", normLang);

    var head = document.createElement("div");
    head.className = "md-codehead";
    head.setAttribute("data-ui-chrome", "1");
    if (secLabel) {
      var secEl = document.createElement("span");
      secEl.className = "code-sec-tag";
      secEl.textContent = secLabel;
      head.appendChild(secEl);
    }
    var langEl = document.createElement("span");
    langEl.className = "md-codelang";
    langEl.textContent = badgeText;
    head.appendChild(langEl);
    if (info.meta) {
      var metaEl = document.createElement("span");
      metaEl.className = "code-meta-pill";
      metaEl.textContent = info.meta;
      head.appendChild(metaEl);
    }
    var copyBtn = document.createElement("button");
    copyBtn.type = "button";
    copyBtn.className = "code-copy-btn";
    copyBtn.setAttribute("data-copy-code", "1");
    copyBtn.textContent = "Copy";
    head.appendChild(copyBtn);
    wrap.appendChild(head);

    var pre = document.createElement("pre");
    pre.className = preCls + " code-hl";
    if (fieldName) pre.setAttribute("data-trace-field", fieldName);
    var codeEl = document.createElement("code");
    codeEl.innerHTML = highlightCodeHTML(info.code, normLang, info);
    pre.appendChild(codeEl);
    applyHighlightsToDOM(pre, terms, entryPins, mIdx, fieldName);
    wrap.appendChild(pre);
    return wrap;
  }
  function renderCodePanelHTML(info, panelExtraCls, preCls, terms, entryPins, mIdx, fieldName, secLabel) {
    var holder = document.createElement("div");
    holder.appendChild(createCodePanelNode(info, panelExtraCls, preCls, terms, entryPins, mIdx, fieldName, secLabel));
    return holder.innerHTML;
  }
  function renderMarkdownInto(container, raw, terms, entryPins, mIdx, fieldName) {
    if (!container) return;
    var s = String(raw == null ? "" : raw);
    if (!trimStr(s)) {
      container.textContent = "";
      return;
    }
    container.innerHTML = markdownToSafeHTML(s, 0);
    applyHighlightsToDOM(container, terms, entryPins, mIdx, fieldName);
    if (typeof watchInlineProgressiveImgsIn === "function") watchInlineProgressiveImgsIn(container);
  }
  function renderMarkdownHTML(raw, terms, entryPins, mIdx, fieldName) {
    var holder = document.createElement("div");
    renderMarkdownInto(holder, raw, terms, entryPins, mIdx, fieldName);
    return holder.innerHTML;
  }
  var promptToggleBound = false;
  var promptUserExpanded = false;
  var promptResizeBound = false;
  function resolveRunTags() {
    var harness = trimStr(doc.harness || "");
    var model = trimStr(doc.model || "");
    var host = trimStr(doc.hostname || "");
    var evs = doc.events || [];
    for (var i = 0; i < evs.length; i++) {
      var ev = evs[i];
      if (!ev) continue;
      if (!harness && ev.harness) harness = trimStr(ev.harness);
      if (!model && ev.model) model = trimStr(ev.model);
      if (!host && ev.hostname) host = trimStr(ev.hostname);
      if (harness && model && host) break;
    }
    if (!host) {
      var cmds = doc.commands || [];
      for (var ci = 0; ci < cmds.length; ci++) {
        if (cmds[ci] && cmds[ci].hostname) { host = trimStr(cmds[ci].hostname); break; }
      }
    }
    if (!host) {
      var frms = doc.frames || [];
      for (var fi = 0; fi < frms.length; fi++) {
        if (frms[fi] && frms[fi].hostname) { host = trimStr(frms[fi].hostname); break; }
      }
    }
    return {harness: harness, model: model, hostname: host};
  }
  function buildFilterNavURL(targetPage, extra) {
    var isSess = targetPage === "sessions";
    var base = isSess ? "/app/sessions" : "/app/runs";
    var sp = new URLSearchParams();
    var owner = trimStr(doc.owner || "").toLowerCase();
    var viewer = trimStr(doc.viewer || "").toLowerCase();
    if (owner && viewer && owner !== viewer) {
      var disc = trimStr(isSess ? (doc.session_discoverability || doc.discoverability || "") : (doc.discoverability || "")).toLowerCase();
      if (disc === "squad" || disc === "team" || disc === "org") {
        sp.set("view", disc);
      } else {
        sp.set("author", doc.owner);
      }
    }
    if (extra) {
      Object.keys(extra).forEach(function (k) {
        var v = extra[k];
        if (v != null && String(v) !== "") sp.set(k, String(v));
      });
    }
    var qs = sp.toString();
    return qs ? (base + "?" + qs) : base;
  }
  function stepNodeKindLabel(s) {
    if (!s || !s.is_background) return s && s.agent_name ? ("PROMPT · " + String(s.agent_name).toUpperCase()) : "PROMPT";
    var k = String(s.background_kind || "").toLowerCase();
    var ag = s.agent_name ? (" · " + String(s.agent_name).toUpperCase()) : "";
    if (k === "subagent") return "SUBAGENT" + ag;
    if (k === "command") return "BG CMD";
    if (k === "schedule") return "SCHEDULE";
    if (k === "workflow") return "WORKFLOW";
    if (k === "swarm") return "SWARM" + ag;
    if (k === "wakeup") return "WAKEUP";
    return "BG TASK" + ag;
  }
  function stepHeadingLabel() {
    if (!doc.is_background) return "Prompt";
    var k = String(doc.background_kind || "").toLowerCase();
    var suffix = doc.agent_name ? (" · " + doc.agent_name + (doc.agent_role ? " (" + doc.agent_role + ")" : "")) : (doc.agent_role ? (" · " + doc.agent_role) : "");
    if (k === "subagent") return "Subagent task" + suffix;
    if (k === "command") return "Background command";
    if (k === "schedule") return "Scheduled task";
    if (k === "workflow") return "Workflow task";
    if (k === "swarm") return "Swarm worker" + suffix;
    return "Background task" + suffix;
  }
  function promptBoxLabel() {
    if (!doc.is_background) return "Prompt";
    var k = String(doc.background_kind || "").toLowerCase();
    if (k === "subagent") return "Subagent prompt";
    if (k === "command") return "Background command";
    if (k === "schedule") return "Scheduled prompt";
    if (k === "workflow") return "Workflow prompt";
    if (k === "swarm") return "Swarm prompt";
    return "Background prompt";
  }
  function firstStepLine(s) {
    var fallback = (s && s.is_background) ? "Background task" : "Step";
    var raw = String((s && (s.name || s.prompt)) || fallback);
    var cut = raw.search(/\r?\n/);
    var one = (cut < 0 ? raw : raw.slice(0, cut)).replace(/^\s+|\s+$/g, "");
    return one || fallback;
  }
  var lastSessionGraphModel = null;
  var sgFullscreenOpen = false;
  var sgZoom = 1;
  var SG_MIN_ZOOM = 0.15;
  var SG_MAX_ZOOM = 1.6;
  var SG_ZOOM_STEP = 0.15;
  var sgOriginX = 0;
  var sgOriginY = 0;
  var sgFsStageEl = null;
  var sgDragMoved = false;
  var sgModalOwned = false;
  var sgModalEl = document.getElementById("sessiongraph-modal");
  if (!sgModalEl && document && document.body) {
    sgModalEl = document.createElement("div");
    sgModalEl.id = "sessiongraph-modal";
    sgModalEl.className = "sg-fs-modal";
    sgModalEl.setAttribute("role", "dialog");
    sgModalEl.setAttribute("aria-modal", "true");
    sgModalEl.setAttribute("aria-label", "Session runs graph");
    sgModalEl.setAttribute("data-ui-chrome", "1");
    sgModalEl.hidden = true;
    sgModalEl.innerHTML =
      '<div class="sg-fs-header">' +
        '<div class="sg-fs-title-group">' +
          '<strong class="sg-fs-title">Runs graph</strong>' +
          '<span id="sg-fs-meta" class="session-graph-meta" hidden></span>' +
        '</div>' +
        '<div class="sg-fs-controls">' +
          '<div class="sg-fs-zoom-group" role="group" aria-label="Graph zoom controls">' +
            '<button id="sg-zoom-out" class="ghost btn-xs sg-zoom-btn" type="button" title="Zoom out (−)" aria-label="Zoom out">−</button>' +
            '<button id="sg-zoom-reset" class="ghost btn-xs sg-zoom-readout" type="button" title="Reset zoom to 100%" aria-label="Reset zoom">100%</button>' +
            '<button id="sg-zoom-in" class="ghost btn-xs sg-zoom-btn" type="button" title="Zoom in (+)" aria-label="Zoom in">+</button>' +
            '<button id="sg-zoom-fit" class="ghost btn-xs sg-zoom-fit-btn" type="button" title="Zoom out to fit entire graph">Fit</button>' +
          '</div>' +
          '<button id="sg-fs-close" class="ghost btn-xs sg-fs-close" type="button" title="Exit fullscreen (Esc)">Exit fullscreen</button>' +
        '</div>' +
      '</div>' +
      '<div class="sg-fs-body">' +
        '<div id="sg-fs-viewport" class="sg-fs-viewport">' +
          '<div id="sg-fs-sizer" class="sg-fs-sizer"></div>' +
        '</div>' +
        '<div id="sg-fs-minimap" class="sg-fs-minimap" aria-label="Runs graph minimap">' +
          '<div class="sg-fs-minimap-head"><span>Minimap</span></div>' +
          '<svg id="sg-fs-minimap-svg" class="sg-fs-minimap-svg" aria-hidden="true"></svg>' +
        '</div>' +
      '</div>';
    document.body.appendChild(sgModalEl);
    sgModalOwned = true;
  }
  var sgFsMetaEl = document.getElementById("sg-fs-meta");
  var sgFsViewportEl = document.getElementById("sg-fs-viewport");
  var sgFsSizerEl = document.getElementById("sg-fs-sizer");
  var sgFsMinimapEl = document.getElementById("sg-fs-minimap");
  var sgFsMinimapSvgEl = document.getElementById("sg-fs-minimap-svg");
  var sgFullscreenBtn = document.getElementById("sessiongraph-fullscreen");
  var sgZoomOutBtn = document.getElementById("sg-zoom-out");
  var sgZoomResetBtn = document.getElementById("sg-zoom-reset");
  var sgZoomInBtn = document.getElementById("sg-zoom-in");
  var sgZoomFitBtn = document.getElementById("sg-zoom-fit");
  var sgFsCloseBtn = document.getElementById("sg-fs-close");
  var sgMmViewportRect = null;
  var sgMinimapCompact = false;
  var sgDragResetTimer = null;
  var sgDeferredCloseTimer = null;

  function computeSessionGraphModel(session) {
    var nodes = [];
    var byId = Object.create(null);
    var bgCount = 0;
    var runningBg = 0;
    var runningAll = 0;
    for (var i = 0; i < session.length; i++) {
      var s = session[i];
      if (!s || !s.id || byId[s.id]) continue;
      var sRunning = s.finalized === false || s.step_status === "running";
      if (sRunning) runningAll++;
      if (s.is_background) {
        bgCount++;
        if (sRunning) runningBg++;
      }
      var n = {
        s: s,
        id: s.id,
        parentId: "",
        children: [],
        col: 0,
        ySlot: 0,
        x: 0,
        y: 0
      };
      byId[n.id] = n;
      nodes.push(n);
    }
    var metaLabel = bgCount > 0
      ? (bgCount + " background " + (bgCount === 1 ? "task" : "tasks") + (runningBg > 0 ? " · " + runningBg + " running" : ""))
      : (nodes.length + " " + (nodes.length === 1 ? "run" : "runs") + (runningAll > 0 ? " · " + runningAll + " running" : ""));

    var lastFg = null;
    for (var j = 0; j < nodes.length; j++) {
      var cur = nodes[j];
      var pid = cur.s.previous_step_id || "";
      if (pid && pid !== cur.id && byId[pid]) {
        cur.parentId = pid;
      } else if (!cur.s.is_background) {
        if (lastFg && lastFg.id !== cur.id) {
          cur.parentId = lastFg.id;
        }
      } else if (lastFg && lastFg.id !== cur.id) {
        cur.parentId = lastFg.id;
      }
      if (!cur.s.is_background) {
        lastFg = cur;
      }
    }
    // Guard against cycles and populate ordered children (foreground spine first, then background tasks).
    for (var m = 0; m < nodes.length; m++) {
      var nd = nodes[m];
      if (!nd.parentId) continue;
      var seen = Object.create(null);
      seen[nd.id] = true;
      var walk = nd.parentId;
      var cyclic = false;
      while (walk) {
        if (seen[walk]) { cyclic = true; break; }
        seen[walk] = true;
        walk = byId[walk] ? byId[walk].parentId : "";
      }
      if (cyclic) {
        nd.parentId = "";
      } else if (byId[nd.parentId]) {
        byId[nd.parentId].children.push(nd);
      }
    }
    var roots = [];
    for (var r = 0; r < nodes.length; r++) {
      nodes[r].children.sort(function (a, b) {
        var abg = a.s.is_background ? 1 : 0;
        var bbg = b.s.is_background ? 1 : 0;
        if (abg !== bbg) return abg - bbg;
        return 0;
      });
      if (!nodes[r].parentId) roots.push(nodes[r]);
    }
    if (!roots.length && nodes.length) roots.push(nodes[0]);

    var nextLeafSlot = 0;
    var maxCol = 0;
    var maxSlot = 0;
    function layoutTree(u, col) {
      u.col = col;
      if (col > maxCol) maxCol = col;
      if (!u.children.length) {
        u.ySlot = nextLeafSlot;
        if (u.ySlot > maxSlot) maxSlot = u.ySlot;
        nextLeafSlot += 1;
        return;
      }
      for (var ci = 0; ci < u.children.length; ci++) {
        layoutTree(u.children[ci], col + 1);
      }
      var allBg = true;
      for (var bi = 0; bi < u.children.length; bi++) {
        if (!u.children[bi].s.is_background) { allBg = false; break; }
      }
      if (allBg) {
        u.ySlot = (u.children[0].ySlot + u.children[u.children.length - 1].ySlot) / 2;
      } else {
        u.ySlot = u.children[0].ySlot;
      }
      if (u.ySlot > maxSlot) maxSlot = u.ySlot;
    }
    for (var ri = 0; ri < roots.length; ri++) {
      layoutTree(roots[ri], 0);
    }

    var NODE_W = 216;
    var NODE_H = 52;
    var GAP_X = 52;
    var ROW_H = 66;
    var PAD_X = 12;
    var PAD_Y = 12;
    var maxRight = 0;
    var maxBottom = 0;
    var curNode = null;
    for (var pi = 0; pi < nodes.length; pi++) {
      var pn = nodes[pi];
      pn.x = PAD_X + pn.col * (NODE_W + GAP_X);
      pn.y = Math.round(PAD_Y + pn.ySlot * ROW_H);
      if (pn.x + NODE_W > maxRight) maxRight = pn.x + NODE_W;
      if (pn.y + NODE_H > maxBottom) maxBottom = pn.y + NODE_H;
      if (pn.s.current) curNode = pn;
    }
    var stageW = Math.max(320, maxRight + PAD_X);
    var stageH = Math.max(NODE_H + PAD_Y * 2, maxBottom + PAD_Y);
    var edges = [];
    for (var ei = 0; ei < nodes.length; ei++) {
      var child = nodes[ei];
      if (!child.parentId || !byId[child.parentId]) continue;
      var par = byId[child.parentId];
      var x1 = par.x + NODE_W;
      var y1 = par.y + NODE_H / 2;
      var x2 = child.x;
      var y2 = child.y + NODE_H / 2;
      var mx = Math.round((x1 + x2) / 2);
      edges.push({
        par: par,
        child: child,
        x1: x1,
        y1: y1,
        x2: x2,
        y2: y2,
        d: "M " + x1 + " " + y1 + " C " + mx + " " + y1 + ", " + mx + " " + y2 + ", " + x2 + " " + y2,
        isBg: !!child.s.is_background,
        isActive: !!(par.s.current || child.s.current),
        isRunning: child.s.finalized === false || child.s.step_status === "running"
      });
    }
    return {
      nodes: nodes,
      byId: byId,
      edges: edges,
      stageW: stageW,
      stageH: stageH,
      nodeW: NODE_W,
      nodeH: NODE_H,
      curNode: curNode,
      metaLabel: metaLabel
    };
  }

  function buildSessionGraphStage(model, extraPadRight) {
    var effW = model.stageW + (extraPadRight || 0);
    var effH = model.stageH;
    var stage = document.createElement("div");
    stage.className = "sg-stage";
    stage.style.width = effW + "px";
    stage.style.height = effH + "px";

    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "sg-svg");
    svg.setAttribute("viewBox", "0 0 " + effW + " " + effH);
    svg.setAttribute("width", String(effW));
    svg.setAttribute("height", String(effH));
    svg.setAttribute("aria-hidden", "true");

    for (var ei = 0; ei < model.edges.length; ei++) {
      var ed = model.edges[ei];
      var edgeCls = "sg-edge" + (ed.isBg ? " is-bg" : "") + (ed.isActive ? " is-active" : "") + (ed.isRunning ? " is-running" : "");

      var pathEl = document.createElementNS(ns, "path");
      pathEl.setAttribute("class", edgeCls);
      pathEl.setAttribute("d", ed.d);
      svg.appendChild(pathEl);

      var arrow = document.createElementNS(ns, "path");
      arrow.setAttribute("class", "sg-arrow" + (ed.isBg ? " is-bg" : "") + (ed.isActive ? " is-active" : ""));
      arrow.setAttribute("d", "M " + (ed.x2 - 5) + " " + (ed.y2 - 3.5) + " L " + ed.x2 + " " + ed.y2 + " L " + (ed.x2 - 5) + " " + (ed.y2 + 3.5));
      svg.appendChild(arrow);

      var pDot = document.createElementNS(ns, "circle");
      pDot.setAttribute("class", "sg-port" + (ed.isActive ? " is-active" : ""));
      pDot.setAttribute("cx", String(ed.x1));
      pDot.setAttribute("cy", String(ed.y1));
      pDot.setAttribute("r", "2.5");
      svg.appendChild(pDot);
    }
    stage.appendChild(svg);

    for (var ni = 0; ni < model.nodes.length; ni++) {
      var item = model.nodes[ni];
      var st = item.s;
      var a = document.createElement("a");
      var bgKind = String(st.background_kind || "").toLowerCase();
      a.className = "sg-node" + (st.is_background ? " is-bg" : " is-fg") + (bgKind === "subagent" ? " is-subagent" : "") + (st.current ? " is-current" : "");
      a.href = localStepURL(st.step_url) || "#";
      a.setAttribute("data-step-id", st.id);
      a.setAttribute("data-background", st.is_background ? "true" : "false");
      if (st.current) a.setAttribute("aria-current", "step");
      a.style.left = item.x + "px";
      a.style.top = item.y + "px";
      a.style.width = model.nodeW + "px";
      a.style.height = model.nodeH + "px";

      var titleStr = firstStepLine(st);
      var statusText = st.duration_label || st.step_status_label || (st.finalized === false ? "Running" : "Completed");
      a.title = stepNodeKindLabel(st) + " · " + titleStr + (st.step_status_label ? " (" + st.step_status_label + (st.duration_label ? " · " + st.duration_label : "") + ")" : "");

      var topRow = document.createElement("div");
      topRow.className = "sg-node-top";
      var kindBadge = document.createElement("span");
      kindBadge.className = "sg-kind";
      kindBadge.textContent = stepNodeKindLabel(st);
      topRow.appendChild(kindBadge);

      var statusSpan = document.createElement("span");
      statusSpan.className = "sg-status";
      var waitingNode = st.step_status === "waiting_for_user";
      var runningNode = !waitingNode && (st.finalized === false || st.step_status === "running");
      if (runningNode) {
        var rDot = document.createElement("i");
        rDot.className = "run-dot";
        rDot.setAttribute("aria-hidden", "true");
        statusSpan.appendChild(rDot);
      } else {
        var sDot = document.createElement("i");
        var stCode = String(st.step_status || "completed");
        sDot.className = "sg-dot" + (stCode === "waiting_for_user" ? " is-waiting" : (stCode === "error" ? " is-error" : (stCode === "stopped_by_user" ? " is-stopped" : (stCode === "quota_exceeded" ? " is-quota" : ""))));
        sDot.setAttribute("aria-hidden", "true");
        statusSpan.appendChild(sDot);
      }
      var stLbl = document.createElement("span");
      stLbl.textContent = waitingNode
        ? (st.duration_label ? "Waiting for user · " + st.duration_label : "Waiting for user")
        : (runningNode ? (st.duration_label ? "Running · " + st.duration_label : "Running") : statusText);
      statusSpan.appendChild(stLbl);
      topRow.appendChild(statusSpan);
      a.appendChild(topRow);

      var titleRow = document.createElement("div");
      titleRow.className = "sg-title";
      titleRow.textContent = titleStr;
      a.appendChild(titleRow);

      stage.appendChild(a);
    }
    return stage;
  }

  function syncSessionGraphMinimapViewport() {
    if (!sgFullscreenOpen || !lastSessionGraphModel || !sgFsViewportEl || !sgMmViewportRect) return;
    var m = lastSessionGraphModel;
    var visX = (sgFsViewportEl.scrollLeft - sgOriginX) / sgZoom;
    var visY = (sgFsViewportEl.scrollTop - sgOriginY) / sgZoom;
    var visW = sgFsViewportEl.clientWidth / sgZoom;
    var visH = sgFsViewportEl.clientHeight / sgZoom;
    var rx = Math.max(0, Math.min(m.stageW, visX));
    var ry = Math.max(0, Math.min(m.stageH, visY));
    var rw = Math.max(12, Math.min(m.stageW - rx, visW - Math.max(0, -visX)));
    var rh = Math.max(10, Math.min(m.stageH - ry, visH - Math.max(0, -visY)));
    sgMmViewportRect.setAttribute("x", String(Math.round(rx)));
    sgMmViewportRect.setAttribute("y", String(Math.round(ry)));
    sgMmViewportRect.setAttribute("width", String(Math.round(rw)));
    sgMmViewportRect.setAttribute("height", String(Math.round(rh)));
  }

  function isMobileSessionGraphViewport() {
    var vw = (sgFsViewportEl && sgFsViewportEl.clientWidth) || window.innerWidth || 800;
    return vw <= 640;
  }

  function sessionGraphFsPad() {
    return isMobileSessionGraphViewport() ? 16 : 48;
  }

  function renderSessionGraphMinimap() {
    if (!sgFsMinimapSvgEl || !lastSessionGraphModel) return;
    var m = lastSessionGraphModel;
    var compact = isMobileSessionGraphViewport();
    sgMinimapCompact = compact;
    var maxW = compact ? 128 : 216;
    var maxH = compact ? 82 : 140;
    var scale = Math.min(maxW / m.stageW, maxH / m.stageH);
    var mmW = Math.max(compact ? 68 : 96, Math.round(m.stageW * scale));
    var mmH = Math.max(compact ? 40 : 54, Math.round(m.stageH * scale));
    var ns = "http://www.w3.org/2000/svg";
    sgFsMinimapSvgEl.textContent = "";
    sgFsMinimapSvgEl.setAttribute("viewBox", "0 0 " + m.stageW + " " + m.stageH);
    sgFsMinimapSvgEl.setAttribute("width", String(mmW));
    sgFsMinimapSvgEl.setAttribute("height", String(mmH));

    for (var ei = 0; ei < m.edges.length; ei++) {
      var ed = m.edges[ei];
      var ep = document.createElementNS(ns, "path");
      ep.setAttribute("class", "sg-mm-edge" + (ed.isBg ? " is-bg" : "") + (ed.isActive ? " is-active" : ""));
      ep.setAttribute("d", ed.d);
      sgFsMinimapSvgEl.appendChild(ep);
    }
    for (var ni = 0; ni < m.nodes.length; ni++) {
      var nd = m.nodes[ni];
      var bgKind = String(nd.s.background_kind || "").toLowerCase();
      var nr = document.createElementNS(ns, "rect");
      nr.setAttribute("class", "sg-mm-node" + (nd.s.is_background ? " is-bg" : "") + (bgKind === "subagent" ? " is-subagent" : "") + (nd.s.current ? " is-current" : ""));
      nr.setAttribute("x", String(nd.x));
      nr.setAttribute("y", String(nd.y));
      nr.setAttribute("width", String(m.nodeW));
      nr.setAttribute("height", String(m.nodeH));
      nr.setAttribute("rx", "6");
      sgFsMinimapSvgEl.appendChild(nr);
    }
    var vr = document.createElementNS(ns, "rect");
    vr.setAttribute("class", "sg-mm-viewport");
    vr.setAttribute("rx", "4");
    sgFsMinimapSvgEl.appendChild(vr);
    sgMmViewportRect = vr;
    syncSessionGraphMinimapViewport();
  }

  function applySessionGraphFsLayout() {
    if (!sgFullscreenOpen || !lastSessionGraphModel || !sgFsViewportEl || !sgFsSizerEl || !sgFsStageEl) return;
    var m = lastSessionGraphModel;
    var pad = sessionGraphFsPad();
    var vw = sgFsViewportEl.clientWidth || 800;
    var vh = sgFsViewportEl.clientHeight || 600;
    var scaledW = Math.round(m.stageW * sgZoom);
    var scaledH = Math.round(m.stageH * sgZoom);
    var sizerW = Math.max(vw, scaledW + pad * 2);
    var sizerH = Math.max(vh, scaledH + pad * 2);
    sgOriginX = scaledW + pad * 2 <= vw ? Math.round((vw - scaledW) / 2) : pad;
    sgOriginY = scaledH + pad * 2 <= vh ? Math.round((vh - scaledH) / 2) : pad;
    sgFsSizerEl.style.width = sizerW + "px";
    sgFsSizerEl.style.height = sizerH + "px";
    sgFsStageEl.style.left = sgOriginX + "px";
    sgFsStageEl.style.top = sgOriginY + "px";
    sgFsStageEl.style.transform = "scale(" + sgZoom + ")";
    if (sgZoomResetBtn) sgZoomResetBtn.textContent = Math.round(sgZoom * 100) + "%";
    if (sgZoomOutBtn) sgZoomOutBtn.disabled = sgZoom <= SG_MIN_ZOOM + 0.001;
    if (sgZoomInBtn) sgZoomInBtn.disabled = sgZoom >= SG_MAX_ZOOM - 0.001;
    syncSessionGraphMinimapViewport();
  }

  function setSessionGraphZoom(nextZoom, focalClientX, focalClientY) {
    if (!sgFullscreenOpen || !lastSessionGraphModel || !sgFsViewportEl) return;
    var clamped = Math.max(SG_MIN_ZOOM, Math.min(SG_MAX_ZOOM, Math.round(nextZoom * 10000) / 10000));
    if (Math.abs(clamped - sgZoom) < 1e-6) return;
    var vpRect = sgFsViewportEl.getBoundingClientRect();
    var fx = typeof focalClientX === "number" ? (focalClientX - vpRect.left) : (sgFsViewportEl.clientWidth / 2);
    var fy = typeof focalClientY === "number" ? (focalClientY - vpRect.top) : (sgFsViewportEl.clientHeight / 2);
    var gx = (sgFsViewportEl.scrollLeft + fx - sgOriginX) / sgZoom;
    var gy = (sgFsViewportEl.scrollTop + fy - sgOriginY) / sgZoom;
    sgZoom = clamped;
    applySessionGraphFsLayout();
    var nextLeft = Math.round(sgOriginX + gx * sgZoom - fx);
    var nextTop = Math.round(sgOriginY + gy * sgZoom - fy);
    sgFsViewportEl.scrollLeft = Math.max(0, Math.min(sgFsViewportEl.scrollWidth - sgFsViewportEl.clientWidth, nextLeft));
    sgFsViewportEl.scrollTop = Math.max(0, Math.min(sgFsViewportEl.scrollHeight - sgFsViewportEl.clientHeight, nextTop));
    syncSessionGraphMinimapViewport();
  }

  function fitSessionGraphZoom() {
    if (!sgFullscreenOpen || !lastSessionGraphModel || !sgFsViewportEl) return;
    var m = lastSessionGraphModel;
    var pad = sessionGraphFsPad();
    var availW = Math.max(120, sgFsViewportEl.clientWidth - pad * 2);
    var availH = Math.max(120, sgFsViewportEl.clientHeight - pad * 2);
    var fitZ = Math.min(1, availW / m.stageW, availH / m.stageH);
    sgZoom = Math.max(SG_MIN_ZOOM, Math.min(1, Math.floor(fitZ * 100) / 100));
    applySessionGraphFsLayout();
    sgFsViewportEl.scrollLeft = Math.max(0, Math.round((sgFsViewportEl.scrollWidth - sgFsViewportEl.clientWidth) / 2));
    sgFsViewportEl.scrollTop = Math.max(0, Math.round((sgFsViewportEl.scrollHeight - sgFsViewportEl.clientHeight) / 2));
    syncSessionGraphMinimapViewport();
  }

  function mountSessionGraphFullscreenStage(preserveScroll) {
    if (!sgFullscreenOpen || !lastSessionGraphModel || !sgFsSizerEl || !sgFsViewportEl) return;
    var prevLeft = sgFsViewportEl.scrollLeft;
    var prevTop = sgFsViewportEl.scrollTop;
    if (sgFsMetaEl) {
      sgFsMetaEl.textContent = lastSessionGraphModel.metaLabel;
      sgFsMetaEl.hidden = false;
    }
    sgFsSizerEl.textContent = "";
    sgFsStageEl = buildSessionGraphStage(lastSessionGraphModel, 0);
    sgFsStageEl.addEventListener("click", function (ev) {
      var nodeLink = ev.target && ev.target.closest ? ev.target.closest("a.sg-node") : null;
      if (!nodeLink) return;
      if (sgDragMoved) {
        ev.preventDefault();
        ev.stopPropagation();
        return;
      }
      if (nodeLink.getAttribute("aria-current") === "step") {
        ev.preventDefault();
        closeSessionGraphFullscreen();
        return;
      }
      if (sgModalEl) sgModalEl.hidden = true;
      if (sgDeferredCloseTimer) clearTimeout(sgDeferredCloseTimer);
      sgDeferredCloseTimer = setTimeout(function () {
        sgDeferredCloseTimer = null;
        closeSessionGraphFullscreen();
      }, 0);
    });
    sgFsSizerEl.appendChild(sgFsStageEl);
    applySessionGraphFsLayout();
    renderSessionGraphMinimap();
    if (preserveScroll) {
      sgFsViewportEl.scrollLeft = prevLeft;
      sgFsViewportEl.scrollTop = prevTop;
    } else if (lastSessionGraphModel.curNode) {
      var cn = lastSessionGraphModel.curNode;
      var cx = sgOriginX + (cn.x + lastSessionGraphModel.nodeW / 2) * sgZoom;
      var cy = sgOriginY + (cn.y + lastSessionGraphModel.nodeH / 2) * sgZoom;
      sgFsViewportEl.scrollLeft = Math.max(0, Math.round(cx - sgFsViewportEl.clientWidth / 2));
      sgFsViewportEl.scrollTop = Math.max(0, Math.round(cy - sgFsViewportEl.clientHeight / 2));
    }
    syncSessionGraphMinimapViewport();
  }

  function openSessionGraphFullscreen() {
    if (!lastSessionGraphModel || !sgModalEl) return;
    if (sgDeferredCloseTimer) {
      clearTimeout(sgDeferredCloseTimer);
      sgDeferredCloseTimer = null;
    }
    sgFullscreenOpen = true;
    sgZoom = 1;
    sgModalEl.hidden = false;
    if (sgFullscreenBtn) sgFullscreenBtn.setAttribute("aria-expanded", "true");
    if (document && document.body) document.body.classList.add("is-sg-fullscreen");
    if (document && document.documentElement) document.documentElement.classList.add("is-sg-fullscreen");
    mountSessionGraphFullscreenStage(false);
  }

  function closeSessionGraphFullscreen() {
    if (sgDeferredCloseTimer) {
      clearTimeout(sgDeferredCloseTimer);
      sgDeferredCloseTimer = null;
    }
    if (sgDragResetTimer) {
      clearTimeout(sgDragResetTimer);
      sgDragResetTimer = null;
    }
    if (!sgFullscreenOpen) return;
    sgFullscreenOpen = false;
    sgDragMoved = false;
    if (sgModalEl) sgModalEl.hidden = true;
    if (sgFsSizerEl) sgFsSizerEl.textContent = "";
    if (sgFsMinimapSvgEl) sgFsMinimapSvgEl.textContent = "";
    sgFsStageEl = null;
    sgMmViewportRect = null;
    if (sgFullscreenBtn) sgFullscreenBtn.setAttribute("aria-expanded", "false");
    if (document && document.body) document.body.classList.remove("is-sg-fullscreen");
    if (document && document.documentElement) document.documentElement.classList.remove("is-sg-fullscreen");
  }

  (function bindSessionGraphFullscreenControls() {
    if (sgFullscreenBtn) {
      sgFullscreenBtn.addEventListener("click", function () {
        if (sgFullscreenOpen) closeSessionGraphFullscreen();
        else openSessionGraphFullscreen();
      });
    }
    if (sgFsCloseBtn) sgFsCloseBtn.addEventListener("click", closeSessionGraphFullscreen);
    if (sgZoomOutBtn) sgZoomOutBtn.addEventListener("click", function () { setSessionGraphZoom(sgZoom - SG_ZOOM_STEP); });
    if (sgZoomInBtn) sgZoomInBtn.addEventListener("click", function () { setSessionGraphZoom(sgZoom + SG_ZOOM_STEP); });
    if (sgZoomResetBtn) sgZoomResetBtn.addEventListener("click", function () { setSessionGraphZoom(1); });
    if (sgZoomFitBtn) sgZoomFitBtn.addEventListener("click", fitSessionGraphZoom);

    if (sgFsViewportEl) {
      sgFsViewportEl.addEventListener("scroll", function () {
        if (sgFullscreenOpen) syncSessionGraphMinimapViewport();
      }, {passive: true});

      sgFsViewportEl.addEventListener("wheel", function (ev) {
        if (!sgFullscreenOpen) return;
        if (ev.ctrlKey || ev.metaKey) ev.preventDefault();
        if (!ev.deltaY) return;
        ev.preventDefault();
        var dy = ev.deltaY;
        if (ev.deltaMode === 1) dy *= 33;
        else if (ev.deltaMode === 2) dy *= (sgFsViewportEl.clientHeight || 400);
        dy = Math.max(-180, Math.min(180, dy));
        var sensitivity = (ev.ctrlKey && Math.abs(dy) < 40) ? 0.005 : 0.0015;
        var factor = Math.exp(-dy * sensitivity);
        setSessionGraphZoom(sgZoom * factor, ev.clientX, ev.clientY);
      }, {passive: false});

      var panActive = false;
      var panStartX = 0;
      var panStartY = 0;
      var panStartLeft = 0;
      var panStartTop = 0;
      var pinchActive = false;
      var pinchStartDist = 0;
      var pinchStartZoom = 1;
      var pinchLastMidX = 0;
      var pinchLastMidY = 0;
      var lastTouchTs = 0;

      function touchDistAndMid(t0, t1) {
        var dx = t1.clientX - t0.clientX;
        var dy = t1.clientY - t0.clientY;
        return {
          dist: Math.sqrt(dx * dx + dy * dy),
          midX: (t0.clientX + t1.clientX) / 2,
          midY: (t0.clientY + t1.clientY) / 2
        };
      }

      sgFsViewportEl.addEventListener("touchstart", function (ev) {
        if (!sgFullscreenOpen || !ev.touches) return;
        lastTouchTs = Date.now();
        if (ev.touches.length === 2) {
          var dm = touchDistAndMid(ev.touches[0], ev.touches[1]);
          if (dm.dist > 4) {
            pinchActive = true;
            pinchStartDist = dm.dist;
            pinchStartZoom = sgZoom;
            pinchLastMidX = dm.midX;
            pinchLastMidY = dm.midY;
            sgDragMoved = true;
            if (ev.cancelable) ev.preventDefault();
          }
        }
      }, {passive: false});

      sgFsViewportEl.addEventListener("touchmove", function (ev) {
        if (!sgFullscreenOpen || !ev.touches) return;
        if (ev.touches.length === 2) {
          var dm = touchDistAndMid(ev.touches[0], ev.touches[1]);
          if (!pinchActive && dm.dist > 4) {
            pinchActive = true;
            pinchStartDist = dm.dist;
            pinchStartZoom = sgZoom;
            pinchLastMidX = dm.midX;
            pinchLastMidY = dm.midY;
            sgDragMoved = true;
          }
          if (pinchActive && pinchStartDist > 4) {
            if (ev.cancelable) ev.preventDefault();
            var dmx = dm.midX - pinchLastMidX;
            var dmy = dm.midY - pinchLastMidY;
            if (dmx || dmy) {
              sgFsViewportEl.scrollLeft = Math.max(0, Math.min(sgFsViewportEl.scrollWidth - sgFsViewportEl.clientWidth, sgFsViewportEl.scrollLeft - dmx));
              sgFsViewportEl.scrollTop = Math.max(0, Math.min(sgFsViewportEl.scrollHeight - sgFsViewportEl.clientHeight, sgFsViewportEl.scrollTop - dmy));
            }
            setSessionGraphZoom(pinchStartZoom * (dm.dist / pinchStartDist), dm.midX, dm.midY);
            pinchLastMidX = dm.midX;
            pinchLastMidY = dm.midY;
            syncSessionGraphMinimapViewport();
          }
        }
      }, {passive: false});

      function endPinch(ev) {
        lastTouchTs = Date.now();
        if (!pinchActive) return;
        if (!ev || !ev.touches || ev.touches.length < 2) {
          pinchActive = false;
          if (sgDragResetTimer) clearTimeout(sgDragResetTimer);
          sgDragResetTimer = setTimeout(function () {
            sgDragMoved = false;
            sgDragResetTimer = null;
          }, 120);
        }
      }
      sgFsViewportEl.addEventListener("touchend", endPinch, {passive: true});
      sgFsViewportEl.addEventListener("touchcancel", endPinch, {passive: true});
      sgFsViewportEl.addEventListener("gesturestart", function (ev) {
        if (sgFullscreenOpen && ev.cancelable) ev.preventDefault();
      }, {passive: false});
      sgFsViewportEl.addEventListener("gesturechange", function (ev) {
        if (sgFullscreenOpen && ev.cancelable) ev.preventDefault();
      }, {passive: false});

      sgFsViewportEl.addEventListener("mousedown", function (ev) {
        if (!sgFullscreenOpen || ev.button !== 0 || pinchActive) return;
        if (Date.now() - lastTouchTs < 500) return;
        panActive = true;
        sgDragMoved = false;
        panStartX = ev.clientX;
        panStartY = ev.clientY;
        panStartLeft = sgFsViewportEl.scrollLeft;
        panStartTop = sgFsViewportEl.scrollTop;
      });
      listenGlobal(window, "mousemove", function (ev) {
        if (!panActive || !sgFullscreenOpen) return;
        var dx = ev.clientX - panStartX;
        var dy = ev.clientY - panStartY;
        if (!sgDragMoved && Math.abs(dx) + Math.abs(dy) > 5) {
          sgDragMoved = true;
          sgFsViewportEl.classList.add("is-panning");
        }
        if (sgDragMoved) {
          sgFsViewportEl.scrollLeft = panStartLeft - dx;
          sgFsViewportEl.scrollTop = panStartTop - dy;
        }
      });
      listenGlobal(window, "mouseup", function () {
        if (!panActive) return;
        panActive = false;
        sgFsViewportEl.classList.remove("is-panning");
        if (sgDragMoved) {
          if (sgDragResetTimer) clearTimeout(sgDragResetTimer);
          sgDragResetTimer = setTimeout(function () {
            sgDragMoved = false;
            sgDragResetTimer = null;
          }, 0);
        }
      });
    }

    if (sgFsMinimapSvgEl) {
      var mmDragging = false;
      var mmLastTouchTs = 0;
      function jumpMinimapAt(clientX, clientY) {
        if (!sgFullscreenOpen || !lastSessionGraphModel || !sgFsViewportEl) return;
        var r = sgFsMinimapSvgEl.getBoundingClientRect();
        if (!r.width || !r.height) return;
        var gx = ((clientX - r.left) / r.width) * lastSessionGraphModel.stageW;
        var gy = ((clientY - r.top) / r.height) * lastSessionGraphModel.stageH;
        sgFsViewportEl.scrollLeft = Math.max(0, Math.min(sgFsViewportEl.scrollWidth - sgFsViewportEl.clientWidth, Math.round(sgOriginX + gx * sgZoom - sgFsViewportEl.clientWidth / 2)));
        sgFsViewportEl.scrollTop = Math.max(0, Math.min(sgFsViewportEl.scrollHeight - sgFsViewportEl.clientHeight, Math.round(sgOriginY + gy * sgZoom - sgFsViewportEl.clientHeight / 2)));
        syncSessionGraphMinimapViewport();
      }
      sgFsMinimapSvgEl.addEventListener("touchstart", function (ev) {
        if (!sgFullscreenOpen || !ev.touches || !ev.touches.length) return;
        mmLastTouchTs = Date.now();
        if (ev.cancelable) ev.preventDefault();
        mmDragging = true;
        jumpMinimapAt(ev.touches[0].clientX, ev.touches[0].clientY);
      }, {passive: false});
      sgFsMinimapSvgEl.addEventListener("touchmove", function (ev) {
        if (!mmDragging || !sgFullscreenOpen || !ev.touches || !ev.touches.length) return;
        mmLastTouchTs = Date.now();
        if (ev.cancelable) ev.preventDefault();
        jumpMinimapAt(ev.touches[0].clientX, ev.touches[0].clientY);
      }, {passive: false});
      sgFsMinimapSvgEl.addEventListener("touchend", function () {
        mmLastTouchTs = Date.now();
        mmDragging = false;
      }, {passive: true});
      sgFsMinimapSvgEl.addEventListener("touchcancel", function () {
        mmLastTouchTs = Date.now();
        mmDragging = false;
      }, {passive: true});
      sgFsMinimapSvgEl.addEventListener("mousedown", function (ev) {
        if (ev.button !== 0 || Date.now() - mmLastTouchTs < 500) return;
        ev.preventDefault();
        mmDragging = true;
        jumpMinimapAt(ev.clientX, ev.clientY);
      });
      listenGlobal(window, "mousemove", function (ev) {
        if (!mmDragging) return;
        jumpMinimapAt(ev.clientX, ev.clientY);
      });
      listenGlobal(window, "mouseup", function () {
        mmDragging = false;
      });
    }

    function onSgFsResize() {
      if (!sgFullscreenOpen) return;
      applySessionGraphFsLayout();
      if (isMobileSessionGraphViewport() !== sgMinimapCompact) {
        renderSessionGraphMinimap();
      }
    }
    listenGlobal(window, "resize", onSgFsResize);
    if (window.visualViewport) {
      listenGlobal(window.visualViewport, "resize", onSgFsResize);
    }
  })();

  function renderSessionGraph(host, metaEl, session) {
    if (!host) return;
    host.textContent = "";
    var model = computeSessionGraphModel(session);
    lastSessionGraphModel = model;
    if (metaEl) {
      metaEl.hidden = false;
      metaEl.textContent = model.metaLabel;
    }
    var stage = buildSessionGraphStage(model, 84);
    host.appendChild(stage);
    var curNodeEl = stage.querySelector(".sg-node.is-current");
    if (curNodeEl && host.scrollWidth > host.clientWidth) {
      var targetLeft = curNodeEl.offsetLeft - Math.max(16, (host.clientWidth - curNodeEl.offsetWidth) / 2);
      host.scrollLeft = Math.max(0, Math.min(host.scrollWidth - host.clientWidth, Math.round(targetLeft)));
    }
    if (curNodeEl && host.scrollHeight > host.clientHeight) {
      var targetTop = curNodeEl.offsetTop - Math.max(12, (host.clientHeight - curNodeEl.offsetHeight) / 2);
      host.scrollTop = Math.max(0, Math.min(host.scrollHeight - host.clientHeight, Math.round(targetTop)));
    }
    if (sgFullscreenOpen) {
      mountSessionGraphFullscreenStage(true);
    }
  }
  function syncPromptClamp() {
    var card = document.getElementById("promptcard");
    var ptEl = document.getElementById("prompttext");
    var toggle = document.getElementById("prompttoggle");
    var toggleWrap = document.getElementById("prompttogglewrap");
    if (!card || !ptEl || !toggle) return;
    var text = doc.prompt || "";
    if (!text || ptEl.hidden) {
      card.classList.remove("is-clamped");
      card.classList.add("open");
      toggle.hidden = true;
      toggle.setAttribute("aria-expanded", "false");
      if (toggleWrap) toggleWrap.hidden = true;
      return;
    }
    var lines = text.split(/\n/).length;
    var overflows = false;
    if (ptEl.clientWidth > 0) {
      var lh = parseFloat(getComputedStyle(ptEl).lineHeight) || 24;
      var maxPx = Math.round(lh * 4.8);
      overflows = ptEl.scrollHeight > maxPx + 6;
    } else {
      overflows = text.length > 280 || lines > 4;
    }
    if (overflows) {
      card.classList.add("is-clamped");
      toggle.hidden = false;
      if (toggleWrap) toggleWrap.hidden = false;
      var forceOpen = !!(activeTerms && activeTerms.length > 0 && typeof textMatchesTerms === "function" && textMatchesTerms(text, activeTerms));
      var open = promptUserExpanded || forceOpen;
      card.classList.toggle("open", open);
      toggle.textContent = open ? "Show less" : "Show the full prompt";
      toggle.setAttribute("aria-expanded", open ? "true" : "false");
    } else {
      card.classList.remove("is-clamped");
      card.classList.add("open");
      toggle.hidden = true;
      toggle.setAttribute("aria-expanded", "false");
      if (toggleWrap) toggleWrap.hidden = true;
    }
  }
  function renderPrompt() {
    var card = document.getElementById("promptcard");
    if (!card) return;
    var text = doc.prompt || "";
    var session = doc.session || [];
    var hasSessionMeta = !!(doc.session_id || doc.session_title || doc.agent_name || doc.agent_role || doc.killed || doc.git_repo || doc.git_branch || doc.workspace);
    if (!text && session.length <= 1 && !doc.previous_url && !doc.next_url && !hasSessionMeta) return;
    card.hidden = false;
    var bgKind = String(doc.background_kind || "").toLowerCase();
    card.classList.toggle("is-bg", !!doc.is_background);
    card.classList.toggle("is-subagent", !!doc.is_background && bgKind === "subagent");
    var headingEl = document.getElementById("promptheading");
    if (headingEl) headingEl.textContent = stepHeadingLabel();
    var boxLabelEl = document.getElementById("promptboxlabel");
    if (boxLabelEl) boxLabelEl.textContent = promptBoxLabel();
    var ctxEl = document.getElementById("sessioncontext");
    if (ctxEl) {
      ctxEl.textContent = "";
      var inSession = !!(doc.session_id || session.length > 1);
      var ctxTarget = inSession ? "sessions" : "runs";
      var rt = resolveRunTags();
      if (doc.session_id || doc.session_title) {
        var sLink = document.createElement("a");
        sLink.className = "chip chip-session";
        sLink.href = "/app/sessions/" + encodeURIComponent(doc.session_id || ("run:" + doc.run_id));
        sLink.textContent = "Session: " + (doc.session_title || doc.session_id);
        sLink.title = "Open session " + (doc.session_id || "");
        ctxEl.appendChild(sLink);
      }
      if (doc.killed) {
        var kChip = document.createElement("a");
        kChip.className = "chip chip-killed";
        kChip.href = inSession ? buildFilterNavURL("sessions", {status: "killed"}) : buildFilterNavURL("runs", {status: "error"});
        kChip.textContent = "Killed";
        ctxEl.appendChild(kChip);
      }
      if (doc.agent_name || doc.agent_role) {
        var aChip = document.createElement("span");
        aChip.className = "chip chip-agent";
        aChip.textContent = doc.agent_name ? (doc.agent_role ? (doc.agent_name + " · " + doc.agent_role) : doc.agent_name) : doc.agent_role;
        ctxEl.appendChild(aChip);
      }
      if (doc.git_repo || doc.git_branch) {
        var repoTxt = doc.git_repo ? (doc.git_branch ? (doc.git_repo + "@" + doc.git_branch) : doc.git_repo) : doc.git_branch;
        var rChip = document.createElement("a");
        rChip.className = "chip chip-repo chip-tag-link";
        rChip.href = buildFilterNavURL(ctxTarget, {q: doc.git_repo || doc.git_branch});
        rChip.textContent = repoTxt;
        rChip.title = (doc.workspace ? (doc.workspace + " — ") : "") + "Filter " + ctxTarget + " by repository";
        ctxEl.appendChild(rChip);
      }
      if (rt.harness) {
        var hChip = document.createElement("a");
        hChip.className = "chip chip-harness";
        hChip.href = buildFilterNavURL(ctxTarget, {harness: rt.harness});
        hChip.textContent = rt.harness;
        hChip.title = "Filter " + ctxTarget + " by harness: " + rt.harness;
        ctxEl.appendChild(hChip);
      }
      if (rt.model) {
        var mChip = document.createElement("a");
        mChip.className = "chip chip-model";
        mChip.href = buildFilterNavURL(ctxTarget, {model: rt.model});
        mChip.textContent = rt.model;
        mChip.title = "Filter " + ctxTarget + " by model: " + rt.model;
        ctxEl.appendChild(mChip);
      }
      if (rt.hostname) {
        var hnChip = document.createElement("a");
        hnChip.className = "chip chip-host";
        hnChip.href = buildFilterNavURL(ctxTarget, {hostname: rt.hostname});
        hnChip.textContent = rt.hostname;
        hnChip.title = "Filter " + ctxTarget + " by host: " + rt.hostname;
        ctxEl.appendChild(hnChip);
      }
      ctxEl.hidden = ctxEl.childNodes.length === 0;
    }
    var promptBoxEl = document.getElementById("promptbox");
    var pNotesInit = (doc.prompt_annotations && doc.prompt_annotations.notes) || [];
    if (promptBoxEl) promptBoxEl.hidden = !text && !pNotesInit.length;
    var ptEl = document.getElementById("prompttext");
    if (ptEl) {
      ptEl.hidden = !text;
      ptEl.setAttribute("data-trace-field", "prompt");
      renderMarkdownInto(ptEl, text, [], pNotesInit, -1, "prompt");
    }
    var toggle = document.getElementById("prompttoggle");
    if (toggle && !promptToggleBound) {
      promptToggleBound = true;
      toggle.addEventListener("click", function () {
        promptUserExpanded = !card.classList.contains("open");
        card.classList.toggle("open", promptUserExpanded);
        toggle.textContent = promptUserExpanded ? "Show less" : "Show the full prompt";
        toggle.setAttribute("aria-expanded", promptUserExpanded ? "true" : "false");
      });
    }
    if (!promptResizeBound) {
      promptResizeBound = true;
      listenGlobal(window, "resize", syncPromptClamp);
    }
    syncPromptClamp();
    if (typeof requestAnimationFrame === "function") requestAnimationFrame(syncPromptClamp);
    var useGraph = session.length >= 2;
    var navWrap = document.getElementById("sessionnav");
    var prevBtn = document.getElementById("prevprompt");
    var nextBtn = document.getElementById("nextprompt");
    var graphWrap = document.getElementById("sessiongraphwrap");
    var graphHost = document.getElementById("sessiongraph");
    var graphMeta = document.getElementById("sessiongraphmeta");
    var list = document.getElementById("sessionline");
    list.textContent = "";
    card.classList.toggle("has-graph", !!(useGraph && graphHost));
    if (useGraph && graphHost) {
      if (navWrap) navWrap.hidden = true;
      if (prevBtn) prevBtn.hidden = true;
      if (nextBtn) nextBtn.hidden = true;
      list.hidden = true;
      if (graphWrap) graphWrap.hidden = false;
      graphHost.hidden = false;
      renderSessionGraph(graphHost, graphMeta, session);
      return;
    }
    closeSessionGraphFullscreen();
    lastSessionGraphModel = null;
    if (graphWrap) graphWrap.hidden = true;
    if (graphHost) {
      graphHost.hidden = true;
      graphHost.textContent = "";
    }
    if (graphMeta) {
      graphMeta.hidden = true;
      graphMeta.textContent = "";
    }
    if (navWrap) navWrap.hidden = false;
    list.hidden = false;
    function nav(id, el) {
      if (!el) return;
      if (!id) { el.hidden = true; return; }
      el.hidden = false;
      el.href = localStepURL(id);
    }
    nav(doc.previous_url, prevBtn);
    nav(doc.next_url, nextBtn);
    if (session.length > 1) {
      session.forEach(function (s) {
        var li = document.createElement("li");
        var a = document.createElement("a");
        a.href = localStepURL(s.step_url) || "#";
        if (s.is_background) {
          var pill = document.createElement("span");
          pill.className = "sess-bg-pill";
          pill.textContent = "BG";
          a.appendChild(pill);
        }
        var txt = document.createElement("span");
        txt.textContent = firstStepLine(s);
        a.appendChild(txt);
        if (s.current) a.setAttribute("aria-current", "true");
        li.appendChild(a);
        list.appendChild(li);
      });
    }
  }
  renderPrompt();

  var uqDrafts = Object.create(null);
  var uqPending = Object.create(null);
  var uqErrors = Object.create(null);
  var uqLocalResolved = Object.create(null);

  var canManageAskIn23step = typeof doc.ask_in_23step === "boolean";
  var askIn23stepEnabled = doc.ask_in_23step === true;
  var askUpsellBusy = false;
  var askUpsellError = "";
  var askUpsellJustEnabled = false;
  var askUpsellCopied = false;
  var askUpsellCopyTimer = null;

  function normalizeStepToolName(name) {
    var s = trimStr(name).toLowerCase();
    if (!s) return "";
    var seps = [":", "__", "/", "."];
    for (var si = 0; si < seps.length; si++) {
      var idx = s.lastIndexOf(seps[si]);
      if (idx >= 0 && idx + seps[si].length < s.length) {
        s = s.slice(idx + seps[si].length);
      }
    }
    return s;
  }

  function isAskIn23stepToolName(name) {
    var s = normalizeStepToolName(name);
    return s === "ask_user_in_23step" || s === "askuserin23step";
  }

  function isAskUserToolName(name) {
    var s = normalizeStepToolName(name);
    if (!s) return false;
    return /^(askuserquestion|ask_user_question|ask_user_in_23step|askuserin23step|ask_question|askquestion|ask_user|askuser|ask_followup_question|askfollowupquestion|request_user_input|requestuserinput)$/.test(s);
  }

  function isNativeAskUserToolName(name) {
    return isAskUserToolName(name) && !isAskIn23stepToolName(name);
  }

  function isWaitingForUserStatus(st) {
    return /^(waiting_for_user|awaiting_approval|awaiting_input|confirming|pending_confirmation|tool_permission|permission_required|permission_prompt|elicitation_dialog)$/.test(trimStr(st).toLowerCase());
  }

  function isWaitingQuestionFrame(f) {
    if (!f || f.kind !== "telemetry") return false;
    var ek = f.event_kind || "session";
    if (ek === "tool_call") {
      return isAskUserToolName(f.tool_name) || isWaitingForUserStatus(f.status);
    }
    return ek === "session" && isWaitingForUserStatus(f.status);
  }

  function isNativeAskFrame(f) {
    if (!f || f.kind !== "telemetry") return false;
    var ek = f.event_kind || "session";
    if (ek === "tool_call") {
      if (isAskIn23stepToolName(f.tool_name)) return false;
      return isNativeAskUserToolName(f.tool_name) || isWaitingForUserStatus(f.status);
    }
    return ek === "session" && isWaitingForUserStatus(f.status);
  }

  function findWaitingQuestionFrameIndex() {
    var list = Array.isArray(frames) ? frames : [];
    for (var i = list.length - 1; i >= 0; i--) {
      if (isWaitingQuestionFrame(list[i])) return i;
    }
    return -1;
  }

  function findLatestNativeAskFrameIndex() {
    var list = Array.isArray(frames) ? frames : [];
    for (var i = list.length - 1; i >= 0; i--) {
      if (isNativeAskFrame(list[i])) return i;
    }
    return -1;
  }

  function hasInteractiveUserQuestions() {
    return Array.isArray(doc && doc.user_questions) && doc.user_questions.length > 0;
  }

  function hasPendingInteractiveUserQuestion() {
    var list = Array.isArray(doc && doc.user_questions) ? doc.user_questions : [];
    for (var i = 0; i < list.length; i++) {
      var raw = list[i];
      if (!raw || !raw.id) continue;
      var status = raw.status;
      if (status === "pending" && uqLocalResolved[raw.id]) {
        status = uqLocalResolved[raw.id].status || "answered";
      }
      if (status === "pending") return true;
    }
    return false;
  }

  function shouldShowAskUpsellBase() {
    if (!canManageAskIn23step) return false;
    if (hasInteractiveUserQuestions()) return false;
    return !askIn23stepEnabled || askUpsellJustEnabled;
  }

  function shouldShowAskUpsellForFrame(f, i) {
    if (!shouldShowAskUpsellBase()) return false;
    if (typeof i !== "number" || i < 0) return false;
    return i === findLatestNativeAskFrameIndex();
  }

  function shouldShowFallbackAskUpsell() {
    if (!shouldShowAskUpsellBase()) return false;
    if (findLatestNativeAskFrameIndex() >= 0) return false;
    return trimStr(doc && doc.step_status) === "waiting_for_user";
  }

  function askUpsellStateSig() {
    return [
      canManageAskIn23step ? 1 : 0,
      askIn23stepEnabled ? 1 : 0,
      askUpsellBusy ? 1 : 0,
      askUpsellJustEnabled ? 1 : 0,
      askUpsellCopied ? 1 : 0,
      askUpsellError || "",
      hasInteractiveUserQuestions() ? 1 : 0,
      findLatestNativeAskFrameIndex()
    ].join(":");
  }

  function askUpsellCLICommand() {
    var isLocalViewer = trimStr(doc && doc.viewer) === "local";
    if (isLocalViewer) {
      return "23step hooks install --global --local-server --ask-in-23step all && 23step mcp install --global --local --ask-in-23step all";
    }
    return "23step hooks install --global --ask-in-23step all && 23step mcp install --global --ask-in-23step all";
  }

  function renderAskUpsellHTML(compact) {
    var cls = "ask-upsell-card" + (compact ? " is-compact" : "") + (askUpsellJustEnabled ? " is-enabled" : "") + (askUpsellBusy ? " is-busy" : "");
    var html = "<div class=\"" + cls + "\" data-ask-upsell=\"1\" data-ui-chrome=\"1\">";
    if (askUpsellJustEnabled) {
      var cmd = askUpsellCLICommand();
      html += "<div class=\"ask-upsell-head\">" +
        "<span class=\"uq-pill is-resolved\">Enabled</span>" +
        "<strong class=\"ask-upsell-title\">Answering in 23step is now enabled</strong>" +
        "</div>" +
        "<p class=\"ask-upsell-desc\">Future clarifying questions will show clickable choices right here and in the Desktop Overlay. Update hooks &amp; MCP once for your coding agents, then reload MCP:</p>" +
        "<div class=\"ask-upsell-cmd-row\">" +
          "<code class=\"ask-upsell-cmd\">" + escapeText(cmd) + "</code>" +
          "<button type=\"button\" class=\"ghost btn-xs ask-upsell-copy-btn" + (askUpsellCopied ? " is-copied" : "") + "\" data-ask-upsell-copy=\"1\">" + (askUpsellCopied ? "Copied \u2713" : "Copy") + "</button>" +
        "</div>" +
        "<div class=\"ask-upsell-actions\">" +
          "<a class=\"ghost btn-xs ask-upsell-settings-link\" href=\"/app/settings#live-overlay-settings\">Open Settings \u2192</a>" +
        "</div>";
    } else {
      html += "<div class=\"ask-upsell-head\">" +
        "<span class=\"uq-pill\">23step UI</span>" +
        "<strong class=\"ask-upsell-title\">Answer agent questions right here in 23step</strong>" +
        "</div>" +
        "<p class=\"ask-upsell-desc\">This question came from your IDE\u2019s native prompt because interactive answering in 23step is off. Enable it to answer future questions with clickable choices in the Step UI and Desktop Overlay.</p>" +
        "<div class=\"ask-upsell-actions\">" +
          "<button type=\"button\" class=\"ask-upsell-enable-btn\" data-ask-upsell-enable=\"1\"" + (askUpsellBusy ? " disabled" : "") + ">" + (askUpsellBusy ? "Enabling\u2026" : "Enable answering in 23step") + "</button>" +
          "<a class=\"ghost btn-xs ask-upsell-settings-link\" href=\"/app/settings#live-overlay-settings\">Settings \u2192</a>" +
        "</div>";
      if (askUpsellError) {
        html += "<div class=\"uq-error\">" + escapeText(askUpsellError) + "</div>";
      }
    }
    html += "</div>";
    return html;
  }

  function refreshAskUpsellUI() {
    renderUserQuestions();
    if (typeof frames !== "undefined" && Array.isArray(frames) && frames[index] && frames[index].kind === "telemetry" && traceBox && !traceBox.hidden) {
      var nextTraceHTML = renderTelemetry(frames[index]);
      if (traceBox.innerHTML !== nextTraceHTML) traceBox.innerHTML = nextTraceHTML;
    }
    if (typeof ctxDirty !== "undefined") ctxDirty = true;
    if (typeof textDirty !== "undefined") textDirty = true;
    if (typeof refreshActiveModeViews === "function") {
      refreshActiveModeViews();
    }
  }

  function enableAskIn23stepFromUpsell() {
    if (!canManageAskIn23step || askUpsellBusy || askIn23stepEnabled) return;
    askUpsellBusy = true;
    askUpsellError = "";
    refreshAskUpsellUI();

    var headers = { "Content-Type": "application/json", "Accept": "application/json" };
    var csrf = getStepCSRFToken();
    if (csrf) headers["X-CSRF-Token"] = csrf;

    fetch("/app/live/preferences", {
      method: "POST",
      credentials: "same-origin",
      headers: headers,
      body: JSON.stringify({ ask_in_23step: true })
    })
      .then(function (res) {
        return res.text().then(function (txt) {
          var body = null;
          try { body = txt ? JSON.parse(txt) : null; } catch (e) {}
          if (!res.ok) throw new Error((body && (body.error || body.message)) || ("HTTP " + res.status));
          return body;
        });
      })
      .then(function () {
        askUpsellBusy = false;
        askIn23stepEnabled = true;
        doc.ask_in_23step = true;
        askUpsellJustEnabled = true;
        askUpsellError = "";
        refreshAskUpsellUI();
        try {
          if (viewMode === "context" && contextScrollEl && contextListEl) {
            var upCtx = contextListEl.querySelector('[data-ask-upsell="1"]');
            if (upCtx) ensureChildFullyVisibleInContainer(contextScrollEl, upCtx);
          } else if (viewMode === "raw") {
            var tl = document.getElementById("textlist");
            var upTxt = tl && tl.querySelector('[data-ask-upsell="1"]');
            if (tl && upTxt) ensureChildFullyVisibleInContainer(tl, upTxt);
          }
        } catch (e) {}
        try {
          window.dispatchEvent(new CustomEvent("step23:ask-in-23step-changed", { detail: { enabled: true, source: "step-upsell" } }));
        } catch (e) {}
      })
      .catch(function (err) {
        askUpsellBusy = false;
        askUpsellError = (err && err.message) || "Could not enable answering in 23step";
        refreshAskUpsellUI();
      });
  }

  function copyAskUpsellCommand() {
    var cmd = askUpsellCLICommand();
    function markCopied() {
      askUpsellCopied = true;
      refreshAskUpsellUI();
      if (askUpsellCopyTimer) clearTimeout(askUpsellCopyTimer);
      askUpsellCopyTimer = setTimeout(function () {
        askUpsellCopied = false;
        refreshAskUpsellUI();
      }, 2200);
    }
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      navigator.clipboard.writeText(cmd).then(markCopied, function () {
        try {
          var ta = document.createElement("textarea");
          ta.value = cmd;
          ta.setAttribute("readonly", "");
          ta.style.position = "fixed";
          ta.style.opacity = "0";
          document.body.appendChild(ta);
          ta.select();
          document.execCommand("copy");
          document.body.removeChild(ta);
          markCopied();
        } catch (e) {}
      });
    } else {
      try {
        var ta2 = document.createElement("textarea");
        ta2.value = cmd;
        ta2.setAttribute("readonly", "");
        ta2.style.position = "fixed";
        ta2.style.opacity = "0";
        document.body.appendChild(ta2);
        ta2.select();
        document.execCommand("copy");
        document.body.removeChild(ta2);
        markCopied();
      } catch (e) {}
    }
  }

  function getStepUQDraft(qid) {
    if (!uqDrafts[qid]) uqDrafts[qid] = { selected: Object.create(null), other: Object.create(null) };
    return uqDrafts[qid];
  }

  function getStepCSRFToken() {
    var el = document.getElementById("live-notif-csrf");
    if (el && el.value) return el.value;
    var card = document.getElementById("live-overlay-settings");
    if (card && card.getAttribute("data-ui-csrf")) return card.getAttribute("data-ui-csrf");
    return "";
  }

  function isFocusedInUserQuestions() {
    var wrap = document.getElementById("user-questions-wrap");
    if (!wrap || wrap.hidden) return false;
    var ae = document.activeElement;
    return !!(ae && wrap.contains(ae) && (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA"));
  }

  function ensureUserQuestionsWrap() {
    var wrap = document.getElementById("user-questions-wrap");
    if (wrap) return wrap;
    var anchor = document.getElementById("promptcard");
    if (!anchor || !anchor.parentNode) return null;
    wrap = document.createElement("section");
    wrap.id = "user-questions-wrap";
    wrap.className = "uq-step-wrap";
    wrap.setAttribute("aria-label", "Agent questions");
    wrap.hidden = true;
    anchor.parentNode.insertBefore(wrap, anchor.nextSibling);
    return wrap;
  }

  function resolveStepQuestionHarnessHref(q) {
    if (!q) return "";
    var h = String(q.harness || (doc && doc.harness) || "").trim().toLowerCase();
    var sid = String(q.session_id || (doc && doc.session_id) || "").trim();
    var sidLow = sid.toLowerCase();
    var convId = String((doc && doc.conversation_id) || "").trim();
    if (!convId && sid) {
      var pfxs = [
        "cursor-agent-",
        "codex-agent-",
        "claude-agent-",
        "gemini-agent-",
        "openrouter-agent-",
        "grok-agent-",
        "grok-cloud-"
      ];
      for (var i = 0; i < pfxs.length; i++) {
        if (sidLow.indexOf(pfxs[i]) === 0 && sid.length > pfxs[i].length) {
          convId = sid.slice(pfxs[i].length).trim();
          break;
        }
      }
    }
    if (!/^[A-Za-z0-9._-]{3,128}$/.test(convId)) convId = "";
    if (!h && !sidLow) return "";
    if (h.indexOf("antigravity-cli") !== -1 || h === "agy-cli" || h === "agy") return "";
    if (h.indexOf("gemini-cli") !== -1 || h.indexOf("geminicli") !== -1 || h.indexOf("copilot") !== -1) return "";
    if (h.indexOf("antigravity-ide") !== -1) {
      return convId
        ? ("antigravity-ide://google.google-antigravity/open-conversation?cascadeId=" + encodeURIComponent(convId) + "&path=" + encodeURIComponent("/c/" + convId))
        : "antigravity-ide://";
    }
    if (h.indexOf("antigravity") !== -1 || (!h && sidLow.indexOf("gemini-agent-") === 0)) {
      return convId ? ("antigravity://c/" + encodeURIComponent(convId)) : "antigravity://";
    }
    if (h.indexOf("cursor") !== -1 || sidLow.indexOf("cursor-agent-") === 0) return "cursor://";
    if (h.indexOf("codex") !== -1 || sidLow.indexOf("codex-agent-") === 0) {
      return convId ? ("codex://threads/" + encodeURIComponent(convId)) : "codex://";
    }
    if (h === "claude-desktop") return "claude://";
    if (h.indexOf("cline") !== -1 || sidLow.indexOf("openrouter-agent-") === 0) return "vscode://saoudrizwan.claude-dev";
    if (h.indexOf("vscode") !== -1 || h === "vs-code" || h === "code") return "vscode://";
    return "";
  }

  function openStepQuestionHarnessHref(href) {
    if (!href) return;
    var host = (typeof window !== "undefined" && window.location && window.location.hostname)
      ? String(window.location.hostname).toLowerCase()
      : "";
    var isLoopback = host === "127.0.0.1" || host === "localhost" || host === "::1" || host === "[::1]";
    if (isLoopback && typeof fetch === "function") {
      fetch("/app/live/open-harness", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        credentials: "same-origin",
        body: JSON.stringify({ url: href })
      }).then(function (r) {
        if (!r || !r.ok) {
          try { window.location.href = href; } catch (e) {}
        }
      }).catch(function () {
        try { window.location.href = href; } catch (e) {}
      });
      return;
    }
    try { window.location.href = href; } catch (e) {}
  }

  function submitStepUserQuestion(q, answers, cancel, opts) {
    if (!q || !q.id) return;
    var qid = q.id;
    if (uqPending[qid]) return;
    var shouldOpenHarness = !!(cancel && opts && opts.openHarness);
    var harnessHref = shouldOpenHarness ? resolveStepQuestionHarnessHref(q) : "";
    uqPending[qid] = cancel ? "cancel" : "submit";
    delete uqErrors[qid];
    renderUserQuestions();

    var headers = { "Content-Type": "application/json", "Accept": "application/json" };
    var csrf = getStepCSRFToken();
    if (csrf) headers["X-CSRF-Token"] = csrf;

    fetch("/api/questions/" + encodeURIComponent(qid) + "/answer", {
      method: "POST",
      credentials: "same-origin",
      headers: headers,
      body: JSON.stringify({ answers: answers || [], cancel: !!cancel })
    })
      .then(function (res) {
        return res.text().then(function (txt) {
          var body = null;
          try { body = txt ? JSON.parse(txt) : null; } catch (e) {}
          if (!res.ok) throw new Error((body && (body.error || body.message)) || ("HTTP " + res.status));
          return body;
        });
      })
      .then(function (updated) {
        delete uqPending[qid];
        delete uqDrafts[qid];
        uqLocalResolved[qid] = updated || {
          id: qid,
          status: cancel ? "canceled" : "answered",
          answers: answers || []
        };
        if (Array.isArray(doc.user_questions)) {
          for (var i = 0; i < doc.user_questions.length; i++) {
            if (doc.user_questions[i] && doc.user_questions[i].id === qid) {
              if (updated && updated.id) doc.user_questions[i] = updated;
              else {
                doc.user_questions[i].status = cancel ? "canceled" : "answered";
                doc.user_questions[i].answers = answers || [];
              }
              break;
            }
          }
        }
        renderUserQuestions();
        if (shouldOpenHarness && harnessHref) {
          openStepQuestionHarnessHref(harnessHref);
        }
        try {
          window.dispatchEvent(new CustomEvent("step23:question-answered", { detail: { id: qid, cancel: !!cancel, record: updated } }));
        } catch (e) {}
      })
      .catch(function (err) {
        delete uqPending[qid];
        uqErrors[qid] = {
          msg: (err && err.message) || "Could not submit answer",
          until: Date.now() + 8000
        };
        renderUserQuestions();
      });
  }

  function renderStepPendingQuestionCard(q) {
    var now = Date.now();
    var qid = q.id;
    var items = Array.isArray(q.questions) ? q.questions : [];
    var draft = getStepUQDraft(qid);
    var busyMode = uqPending[qid] || "";
    var isBusy = !!busyMode;
    var errObj = uqErrors[qid];
    var errMsg = (errObj && errObj.until > now) ? errObj.msg : "";
    var singleQuickClick = items.length === 1 && !items[0].multi_select && Array.isArray(items[0].options) && items[0].options.length > 0;

    var card = document.createElement("div");
    card.className = "uq-card uq-step-card" + (isBusy ? " is-busy" : "");
    card.setAttribute("data-uq-card", qid);
    card.setAttribute("data-uq-context", "step");

    var head = document.createElement("div");
    head.className = "uq-head";
    var badges = document.createElement("div");
    badges.className = "uq-badges";

    var pill = document.createElement("span");
    pill.className = "uq-pill";
    pill.textContent = "WAITING FOR YOUR ANSWER";
    badges.appendChild(pill);

    if (q.harness) {
      var hPill = document.createElement("span");
      hPill.className = "uq-meta-pill";
      hPill.textContent = q.harness;
      badges.appendChild(hPill);
    }
    head.appendChild(badges);

    var dismissBtn = document.createElement("button");
    dismissBtn.type = "button";
    dismissBtn.className = "uq-dismiss-btn";
    dismissBtn.setAttribute("data-uq-cancel", qid);
    dismissBtn.title = "Dismiss and answer in harness";
    dismissBtn.setAttribute("aria-label", "Dismiss and answer in harness");
    dismissBtn.disabled = isBusy;
    dismissBtn.textContent = "\u00d7";
    dismissBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      submitStepUserQuestion(q, [], true);
    });
    head.appendChild(dismissBtn);
    card.appendChild(head);

    if (q.title) {
      var titleEl = document.createElement("div");
      titleEl.className = "uq-title";
      titleEl.textContent = q.title;
      card.appendChild(titleEl);
    }

    var collectAnswers = function () {
      var out = [];
      for (var ii = 0; ii < items.length; ii++) {
        var it = items[ii];
        var selMap = draft.selected[it.id] || Object.create(null);
        var selList = [];
        if (Array.isArray(it.options)) {
          for (var oi = 0; oi < it.options.length; oi++) {
            if (selMap[it.options[oi]]) selList.push(it.options[oi]);
          }
        }
        var otherVal = String(draft.other[it.id] || "").trim();
        if (selList.length > 0 || otherVal) {
          out.push({ question_id: it.id, selected: selList, other: otherVal });
        }
      }
      return out;
    };

    for (var qi = 0; qi < items.length; qi++) {
      (function (item) {
        var itemEl = document.createElement("div");
        itemEl.className = "uq-item";
        itemEl.setAttribute("data-uq-item", item.id);

        if (item.header) {
          var hdr = document.createElement("div");
          hdr.className = "uq-item-header";
          hdr.textContent = item.header;
          itemEl.appendChild(hdr);
        }

        var promptEl = document.createElement("p");
        promptEl.className = "uq-question-text";
        promptEl.textContent = item.question;
        itemEl.appendChild(promptEl);

        var optsList = Array.isArray(item.options) ? item.options : [];
        if (optsList.length > 0) {
          var optsWrap = document.createElement("div");
          optsWrap.className = "uq-options";
          if (!draft.selected[item.id]) draft.selected[item.id] = Object.create(null);

          for (var oi = 0; oi < optsList.length; oi++) {
            (function (optLabel) {
              var btn = document.createElement("button");
              btn.type = "button";
              var isSel = !!draft.selected[item.id][optLabel];
              btn.className = "uq-opt-btn" + (isSel ? " is-selected" : "") + (item.multi_select ? " is-multi" : "");
              btn.setAttribute("data-uq-option", optLabel);
              btn.setAttribute("aria-pressed", isSel ? "true" : "false");
              btn.disabled = isBusy;
              btn.textContent = optLabel;
              btn.addEventListener("click", function (ev) {
                ev.preventDefault();
                ev.stopPropagation();
                if (isBusy) return;
                if (singleQuickClick) {
                  draft.selected[item.id] = Object.create(null);
                  draft.selected[item.id][optLabel] = true;
                  submitStepUserQuestion(q, [{ question_id: item.id, selected: [optLabel], other: String(draft.other[item.id] || "").trim() }], false);
                  return;
                }
                if (item.multi_select) {
                  draft.selected[item.id][optLabel] = !draft.selected[item.id][optLabel];
                } else {
                  draft.selected[item.id] = Object.create(null);
                  draft.selected[item.id][optLabel] = true;
                }
                btn.classList.toggle("is-selected", !!draft.selected[item.id][optLabel]);
                btn.setAttribute("aria-pressed", draft.selected[item.id][optLabel] ? "true" : "false");
                if (!item.multi_select) {
                  var sibs = optsWrap.querySelectorAll(".uq-opt-btn");
                  for (var si = 0; si < sibs.length; si++) {
                    if (sibs[si] !== btn) {
                      sibs[si].classList.remove("is-selected");
                      sibs[si].setAttribute("aria-pressed", "false");
                    }
                  }
                }
              });
              optsWrap.appendChild(btn);
            })(optsList[oi]);
          }
          itemEl.appendChild(optsWrap);
        }

        if (item.allow_other !== false || optsList.length === 0) {
          var otherRow = document.createElement("div");
          otherRow.className = "uq-other-row";
          var input = document.createElement("input");
          input.type = "text";
          input.className = "uq-other-input";
          input.setAttribute("data-uq-other", item.id);
          input.placeholder = item.placeholder || (optsList.length > 0 ? "Or type a custom answer\u2026" : "Type your answer\u2026");
          input.value = draft.other[item.id] || "";
          input.disabled = isBusy;
          input.addEventListener("input", function () {
            draft.other[item.id] = input.value;
          });
          input.addEventListener("keydown", function (ev) {
            if (ev.key === "Enter" && !ev.shiftKey) {
              ev.preventDefault();
              ev.stopPropagation();
              var ans = collectAnswers();
              if (ans.length > 0) submitStepUserQuestion(q, ans, false);
            }
          });
          otherRow.appendChild(input);

          if (singleQuickClick || (items.length === 1 && optsList.length === 0)) {
            var sendBtn = document.createElement("button");
            sendBtn.type = "button";
            sendBtn.className = "uq-send-btn";
            sendBtn.setAttribute("data-uq-submit", qid);
            sendBtn.disabled = isBusy;
            sendBtn.textContent = busyMode === "submit" ? "Sending\u2026" : "Send";
            sendBtn.addEventListener("click", function (ev) {
              ev.preventDefault();
              ev.stopPropagation();
              var ans = collectAnswers();
              if (ans.length === 0) {
                input.focus();
                return;
              }
              submitStepUserQuestion(q, ans, false);
            });
            otherRow.appendChild(sendBtn);
          }
          itemEl.appendChild(otherRow);
        }

        card.appendChild(itemEl);
      })(items[qi]);
    }

    var footer = document.createElement("div");
    footer.className = "uq-footer";
    if (!singleQuickClick && !(items.length === 1 && (!items[0].options || items[0].options.length === 0))) {
      var submitAllBtn = document.createElement("button");
      submitAllBtn.type = "button";
      submitAllBtn.className = "uq-submit-btn";
      submitAllBtn.setAttribute("data-uq-submit", qid);
      submitAllBtn.disabled = isBusy;
      submitAllBtn.textContent = busyMode === "submit" ? "Sending\u2026" : (items.length > 1 ? "Send answers" : "Send answer");
      submitAllBtn.addEventListener("click", function (ev) {
        ev.preventDefault();
        ev.stopPropagation();
        var ans = collectAnswers();
        if (ans.length === 0) {
          uqErrors[qid] = { msg: "Select an option or enter a response first.", until: Date.now() + 5000 };
          renderUserQuestions();
          return;
        }
        submitStepUserQuestion(q, ans, false);
      });
      footer.appendChild(submitAllBtn);
    }
    var harnessFallbackLabel = (function (raw) {
      var h = String(raw || "").trim().toLowerCase();
      if (!h) return "Answer in harness";
      if (h.indexOf("antigravity") !== -1) return "Answer in Antigravity";
      if (h.indexOf("claude") !== -1) return "Answer in Claude Code";
      if (h.indexOf("cursor") !== -1) return "Answer in Cursor";
      if (h.indexOf("codex") !== -1) return "Answer in Codex";
      if (h.indexOf("gemini") !== -1) return "Answer in Gemini CLI";
      if (h.indexOf("copilot") !== -1) return "Answer in Copilot";
      if (h.indexOf("cline") !== -1) return "Answer in Cline";
      return "Answer in harness";
    })(q.harness);
    var harnessBtn = document.createElement("button");
    harnessBtn.type = "button";
    harnessBtn.className = "uq-harness-btn";
    harnessBtn.setAttribute("data-uq-fallback", qid);
    harnessBtn.disabled = isBusy;
    harnessBtn.title = "Close here, switch to your coding harness, and re-ask directly there";
    harnessBtn.textContent = busyMode === "cancel" ? "Moving\u2026" : harnessFallbackLabel;
    harnessBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      submitStepUserQuestion(q, [], true, { openHarness: true });
    });
    footer.appendChild(harnessBtn);
    card.appendChild(footer);

    if (errMsg) {
      var errEl = document.createElement("div");
      errEl.className = "uq-error";
      errEl.setAttribute("role", "alert");
      errEl.textContent = errMsg;
      card.appendChild(errEl);
    }

    return card;
  }

  function renderStepResolvedQuestionCard(q) {
    var card = document.createElement("div");
    card.className = "uq-answered-card is-" + (q.status || "answered");
    card.setAttribute("data-uq-card", q.id || "");
    card.setAttribute("data-uq-status", q.status || "");

    var head = document.createElement("div");
    head.className = "uq-head";
    var badges = document.createElement("div");
    badges.className = "uq-badges";

    var pill = document.createElement("span");
    pill.className = "uq-pill is-resolved";
    pill.textContent = q.status === "canceled" ? "DISMISSED" : (q.status === "timed_out" ? "TIMED OUT" : "ANSWERED");
    badges.appendChild(pill);

    if (q.answered_by) {
      var byEl = document.createElement("span");
      byEl.className = "uq-meta-pill";
      byEl.textContent = q.answered_by;
      badges.appendChild(byEl);
    }
    head.appendChild(badges);
    card.appendChild(head);

    if (q.title) {
      var t = document.createElement("div");
      t.className = "uq-title";
      t.textContent = q.title;
      card.appendChild(t);
    }

    var ansByID = Object.create(null);
    var ansList = Array.isArray(q.answers) ? q.answers : [];
    for (var ai = 0; ai < ansList.length; ai++) {
      if (ansList[ai] && ansList[ai].question_id) ansByID[ansList[ai].question_id] = ansList[ai];
    }

    var items = Array.isArray(q.questions) ? q.questions : [];
    for (var qi = 0; qi < items.length; qi++) {
      var item = items[qi];
      var row = document.createElement("div");
      row.className = "uq-answered-row";
      var qText = document.createElement("div");
      qText.className = "uq-answered-q";
      qText.textContent = item.question || item.header || "";
      row.appendChild(qText);

      var ans = ansByID[item.id];
      var parts = [];
      if (ans && Array.isArray(ans.selected) && ans.selected.length) parts = parts.concat(ans.selected);
      if (ans && ans.other) parts.push(ans.other);
      var aText = document.createElement("div");
      aText.className = "uq-answered-a";
      aText.textContent = parts.length ? parts.join(", ") : (q.status === "canceled" ? "(dismissed \u2014 handed off to harness)" : (q.status === "timed_out" ? "(timed out \u2014 handed off to harness)" : "(no answer)"));
      row.appendChild(aText);
      card.appendChild(row);
    }

    return card;
  }

  function renderUserQuestions() {
    var list = Array.isArray(doc && doc.user_questions) ? doc.user_questions : [];
    var wrap = ensureUserQuestionsWrap();
    if (!wrap) return;
    if (isFocusedInUserQuestions()) return;

    var pending = [];
    var resolved = [];
    for (var i = 0; i < list.length; i++) {
      var raw = list[i];
      if (!raw || !raw.id) continue;
      var q = raw;
      if (q.status === "pending" && uqLocalResolved[q.id]) {
        q = Object.assign({}, q, uqLocalResolved[q.id]);
      } else if (q.status !== "pending" && uqLocalResolved[q.id]) {
        delete uqLocalResolved[q.id];
      }
      if (q.status === "pending") pending.push(q);
      else resolved.push(q);
    }

    if (!pending.length && !resolved.length) {
      if (shouldShowFallbackAskUpsell()) {
        wrap.innerHTML = renderAskUpsellHTML(false);
        wrap.hidden = false;
        return;
      }
      wrap.hidden = true;
      wrap.textContent = "";
      return;
    }

    wrap.textContent = "";
    wrap.hidden = false;

    for (var pi = 0; pi < pending.length; pi++) {
      wrap.appendChild(renderStepPendingQuestionCard(pending[pi]));
    }
    for (var ri = 0; ri < resolved.length; ri++) {
      wrap.appendChild(renderStepResolvedQuestionCard(resolved[ri]));
    }
  }

  listenGlobal(window, "step23:ask-in-23step-changed", function (ev) {
    var det = ev && ev.detail;
    if (!det || typeof det.enabled !== "boolean" || det.source === "step-upsell") return;
    if (askIn23stepEnabled !== det.enabled) {
      askIn23stepEnabled = det.enabled;
      doc.ask_in_23step = det.enabled;
      if (!det.enabled) askUpsellJustEnabled = false;
      refreshAskUpsellUI();
    }
  });

  listenGlobal(window, "step23:question-answered", function (ev) {
    var det = ev && ev.detail;
    if (!det || !det.id) return;
    var qid = det.id;
    uqLocalResolved[qid] = det.record || { id: qid, status: det.cancel ? "canceled" : "answered" };
    if (Array.isArray(doc && doc.user_questions)) {
      var changed = false;
      for (var i = 0; i < doc.user_questions.length; i++) {
        if (doc.user_questions[i] && doc.user_questions[i].id === qid) {
          if (det.record && det.record.id) doc.user_questions[i] = det.record;
          else doc.user_questions[i].status = det.cancel ? "canceled" : "answered";
          changed = true;
          break;
        }
      }
      if (changed) renderUserQuestions();
    }
  });

  renderUserQuestions();

  var fuDraft = "";
  var fuPending = false;
  var fuStatus = null;
  var fuSubmittedAt = 0;
  var fuNextRun = null;
  var fuUnsubLive = null;
  var fuWatchTimer = null;
  var fuForceRender = false;
  var fuKnownRunIDs = Object.create(null);

  function readStepLaunchCSRF() {
    var meta = document.querySelector('meta[name="step23-launch-csrf"]');
    if (meta) {
      var val = String(meta.getAttribute("content") || "").trim();
      if (val) return val;
    }
    var hdr = document.querySelector("[data-launch-csrf]");
    if (hdr) {
      var hVal = String(hdr.getAttribute("data-launch-csrf") || "").trim();
      if (hVal) return hVal;
    }
    if (typeof window.__step23LaunchCSRF === "string" && window.__step23LaunchCSRF) {
      return window.__step23LaunchCSRF;
    }
    return "";
  }

  function safeStepFollowUpHref(href) {
    var s = String(href || "").trim();
    if (!s) return "/app/launch";
    if (s.charAt(0) === "/" && s.charAt(1) !== "/") return s;
    if (/^https?:\/\//i.test(s)) return s;
    return "/app/launch";
  }

  function buildStepFollowUpLaunchHref(fu, draftText) {
    var base = safeStepFollowUpHref(fu && fu.launch_href);
    var text = String(draftText || "").trim();
    if (text) {
      var sep = base.indexOf("?") >= 0 ? "&" : "?";
      base += sep + "prompt=" + encodeURIComponent(text);
    }
    return base;
  }

  function isFocusedInStepFollowUp() {
    var wrap = document.getElementById("step-followup-wrap");
    if (!wrap || wrap.hidden) return false;
    var ae = document.activeElement;
    return !!(ae && wrap.contains(ae) && (ae.tagName === "TEXTAREA" || ae.tagName === "INPUT"));
  }

  function stopFollowUpLiveWatch() {
    if (fuWatchTimer) {
      clearTimeout(fuWatchTimer);
      fuWatchTimer = null;
    }
    if (fuUnsubLive) {
      try { fuUnsubLive(); } catch (e) {}
      fuUnsubLive = null;
    }
  }

  function startFollowUpLiveWatch() {
    stopFollowUpLiveWatch();
    fuKnownRunIDs = Object.create(null);
    if (doc && doc.run_id) fuKnownRunIDs[doc.run_id] = true;
    var sessList = (doc && Array.isArray(doc.session)) ? doc.session : [];
    for (var si = 0; si < sessList.length; si++) {
      if (sessList[si] && sessList[si].id) fuKnownRunIDs[sessList[si].id] = true;
    }
    if (!window.__step23Live || typeof window.__step23Live.subscribe !== "function") return;
    var targetSessionID = String((doc && doc.followup && doc.followup.session_id) || (doc && doc.session_id) || "").trim();
    var targetRunID = String((doc && doc.run_id) || "").trim();
    var startedAt = fuSubmittedAt || Date.now();
    fuUnsubLive = window.__step23Live.subscribe(function (payload) {
      if (!payload || !Array.isArray(payload.agents)) return;
      for (var i = 0; i < payload.agents.length; i++) {
        var a = payload.agents[i];
        if (!a || !a.run_id || fuKnownRunIDs[a.run_id]) continue;
        var sameSession = !!(targetSessionID && a.session_id && a.session_id === targetSessionID);
        var linkedPrev = !!(targetRunID && a.previous_step_id && a.previous_step_id === targetRunID);
        if (!sameSession && !linkedPrev) continue;
        var tsMs = Number(a.started_unix_ms || a.live_start_ms || a.updated_unix_ms || 0);
        if (tsMs > 0 && tsMs < startedAt - 5000) continue;
        var nextURL = safeStepFollowUpHref(a.run_url || a.step_url || (a.share_id ? ("/s/" + encodeURIComponent(a.share_id)) : ""));
        if (nextURL && nextURL !== "/app/launch") {
          fuNextRun = {
            run_id: a.run_id,
            url: nextURL,
            running: !!a.running
          };
          stopFollowUpLiveWatch();
          fuForceRender = true;
          try { renderStepFollowUp(); } finally { fuForceRender = false; }
          return;
        }
      }
    });
    if (typeof window.__step23Live.refresh === "function") {
      window.__step23Live.refresh();
    }
    fuWatchTimer = setTimeout(stopFollowUpLiveWatch, 120000);
  }

  function submitStepFollowUp(fu) {
    if (!fu || fuPending) return;
    var prompt = String(fuDraft || "").trim();
    if (!prompt) {
      fuStatus = { kind: "err", text: "Write a follow-up prompt first." };
      fuForceRender = true;
      try { renderStepFollowUp(); } finally { fuForceRender = false; }
      return;
    }
    fuPending = true;
    fuStatus = null;
    fuNextRun = null;
    fuForceRender = true;
    try { renderStepFollowUp(); } finally { fuForceRender = false; }

    var body = {
      prompt: prompt,
      hostname: String(fu.hostname || "").trim(),
      harness: String(fu.harness || "").trim(),
      workspace: String(fu.workspace || "").trim(),
      auto_resolve_target: true,
      prefer_sidecar: fu.transport === "sidecar"
    };
    var sid = String(fu.session_id || "").trim();
    var rid = String(fu.run_id || "").trim();
    if (sid && sid.indexOf("run:") !== 0) {
      body.context_sessions = [sid];
    } else if (rid) {
      body.context_runs = [rid];
    }

    var headers = { "Content-Type": "application/json", "Accept": "application/json" };
    var csrf = readStepLaunchCSRF();
    if (csrf) headers["X-Step23-CSRF"] = csrf;

    fetch("/app/launch", {
      method: "POST",
      credentials: "same-origin",
      headers: headers,
      body: JSON.stringify(body)
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        return { ok: res.ok, status: res.status, data: data };
      });
    }).then(function (res) {
      fuPending = false;
      if (res.ok) {
        fuDraft = "";
        fuSubmittedAt = Date.now();
        var launchObj = res.data && res.data.launch ? res.data.launch : null;
        var isSidecar = launchObj ? (launchObj.mode === "sidecar") : (fu.transport === "sidecar");
        fuStatus = {
          kind: "ok",
          text: isSidecar
            ? "Sent to Antigravity App \u2713 Watching for the follow-up run\u2026"
            : "Launched follow-up \u2713 Watching for the follow-up run\u2026"
        };
        fuForceRender = true;
        try { renderStepFollowUp(); } finally { fuForceRender = false; }
        startFollowUpLiveWatch();
        return;
      }
      var errMsg = (res.data && (res.data.error || res.data.message)) || ("Could not send follow-up (HTTP " + res.status + ")");
      fuStatus = { kind: "err", text: errMsg };
      fuForceRender = true;
      try { renderStepFollowUp(); } finally { fuForceRender = false; }
    }).catch(function () {
      fuPending = false;
      fuStatus = { kind: "err", text: "Network error sending follow-up." };
      fuForceRender = true;
      try { renderStepFollowUp(); } finally { fuForceRender = false; }
    });
  }

  function renderStepFollowUp() {
    var wrap = document.getElementById("step-followup-wrap");
    if (!wrap) return;
    var fu = doc && doc.followup;
    if (!doc || !doc.finalized || !fu || !fu.available) {
      wrap.hidden = true;
      wrap.textContent = "";
      return;
    }
    if (!fuForceRender && isFocusedInStepFollowUp()) return;

    wrap.textContent = "";
    wrap.hidden = false;

    var card = document.createElement("div");
    card.className = "card fu-step-card";
    card.setAttribute("data-step-followup", "1");

    var head = document.createElement("div");
    head.className = "fu-head fu-step-head";

    var left = document.createElement("div");
    left.className = "fu-step-title-group";
    var title = document.createElement("strong");
    title.className = "fu-step-title";
    title.textContent = "Follow-up prompt";
    left.appendChild(title);

    var badge = document.createElement("span");
    var isOfflineSidecar = fu.transport === "sidecar" && fu.sidecar_online === false && !!fu.sidecar_setup_hint;
    var badgeCls = isOfflineSidecar ? "is-offline" : (fu.transport === "sidecar" ? "is-sidecar" : (fu.native_resume ? "is-native" : "is-mcp"));
    badge.className = "fu-badge " + badgeCls;
    badge.textContent = fu.badge || "Follow up";
    left.appendChild(badge);
    head.appendChild(left);

    var launchLink = document.createElement("a");
    launchLink.className = "fu-launch-link";
    launchLink.href = buildStepFollowUpLaunchHref(fu, fuDraft);
    launchLink.textContent = "Customize in Launch \u2197";
    launchLink.title = "Open Launch UI with this run pre-attached";
    head.appendChild(launchLink);

    card.appendChild(head);

    var showSidecarSetup = !fu.sidecar_online && (fu.sidecar_setup_cmd || fu.sidecar_setup_hint || fu.transport === "sidecar");
    if (fu.hint || showSidecarSetup) {
      var sub = document.createElement("div");
      sub.className = "fu-step-detail";
      if (fu.hint) {
        var detailSpan = document.createElement("span");
        detailSpan.textContent = fu.hint;
        sub.appendChild(detailSpan);
      }
      if (showSidecarSetup) {
        var setupHint = document.createElement("span");
        setupHint.className = "fu-sidecar-hint";
        if (fu.sidecar_installed && fu.sidecar_enabled) {
          setupHint.textContent = "Sidecar installed \u2014 restart Antigravity App to connect it.";
        } else {
          var setupCmd = String(fu.sidecar_setup_cmd || "23step sidecar install").trim();
          setupHint.appendChild(document.createTextNode("Native Antigravity App delivery: run "));
          var codeEl = document.createElement("code");
          codeEl.textContent = setupCmd;
          setupHint.appendChild(codeEl);
          setupHint.appendChild(document.createTextNode(" & restart Antigravity App"));
        }
        sub.appendChild(setupHint);
      }
      card.appendChild(sub);
    }

    var ta = document.createElement("textarea");
    ta.className = "fu-input fu-step-input";
    ta.rows = 3;
    ta.setAttribute("aria-label", "Follow-up prompt");
    ta.setAttribute("data-step-followup-input", "1");
    ta.placeholder = fu.transport === "sidecar"
      ? "Write a follow-up prompt to send directly to Antigravity App\u2026"
      : "Write a follow-up prompt after this response\u2026";
    ta.value = fuDraft;
    ta.disabled = fuPending;
    ta.addEventListener("input", function () {
      fuDraft = ta.value;
      launchLink.href = buildStepFollowUpLaunchHref(fu, fuDraft);
      ta.style.height = "auto";
      ta.style.height = Math.min(220, Math.max(72, ta.scrollHeight)) + "px";
    });
    ta.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter" && (ev.metaKey || ev.ctrlKey)) {
        ev.preventDefault();
        submitStepFollowUp(fu);
      }
    });
    card.appendChild(ta);

    var foot = document.createElement("div");
    foot.className = "fu-foot fu-step-foot";

    var statusWrap = document.createElement("div");
    statusWrap.className = "fu-step-status-wrap";
    if (fuNextRun && fuNextRun.url) {
      var nextLink = document.createElement("a");
      nextLink.className = "fu-next-link";
      nextLink.href = fuNextRun.url;
      nextLink.textContent = fuNextRun.running ? "Open live follow-up run \u2192" : "Open follow-up run \u2192";
      statusWrap.appendChild(nextLink);
    } else if (fuStatus && fuStatus.text) {
      var stEl = document.createElement("span");
      stEl.className = "fu-status " + (fuStatus.kind === "ok" ? "is-ok" : "is-err");
      stEl.textContent = fuStatus.text;
      statusWrap.appendChild(stEl);
    } else {
      var hintEl = document.createElement("span");
      hintEl.className = "fu-hint";
      hintEl.textContent = "\u2318/Ctrl+Enter to send";
      statusWrap.appendChild(hintEl);
    }
    foot.appendChild(statusWrap);

    var sendBtn = document.createElement("button");
    sendBtn.type = "button";
    sendBtn.className = "fu-send-btn fu-step-send-btn";
    sendBtn.setAttribute("data-step-followup-send", "1");
    sendBtn.disabled = fuPending;
    sendBtn.textContent = fuPending ? "Sending\u2026" : "Send follow-up";
    sendBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      submitStepFollowUp(fu);
    });
    foot.appendChild(sendBtn);

    card.appendChild(foot);
    wrap.appendChild(card);
  }

  renderStepFollowUp();
  var expiresWrap = document.getElementById("expires-wrap");
  var expires = document.getElementById("expires");
  var expiresTip = document.getElementById("expires-tip");
  var expiresPop = document.getElementById("expires-pop");
  var expiresPresets = document.getElementById("expires-presets");
  var expiresCustomForm = document.getElementById("expires-custom-form");
  var expiresDaysInput = document.getElementById("expires-days-input");
  var expiresConfirm = document.getElementById("expires-confirm");
  var expiresConfirmMsg = document.getElementById("expires-confirm-msg");
  var expiresConfirmCancel = document.getElementById("expires-confirm-cancel");
  var expiresConfirmYes = document.getElementById("expires-confirm-yes");
  var expiresErr = document.getElementById("expires-err");
  var expiresSaving = false;
  var pendingRetentionChoice = null;
  var expiresTipHideTimer = null;

  function setExpiresBusy(busy) {
    expiresSaving = busy;
    if (!expiresPop) return;
    expiresPop.querySelectorAll("button, input").forEach(function (el) {
      el.disabled = busy;
    });
  }

  function closeExpiresPop() {
    if (!expiresPop) return;
    expiresPop.hidden = true;
    pendingRetentionChoice = null;
    if (expiresConfirm) expiresConfirm.hidden = true;
    if (expiresErr) expiresErr.hidden = true;
    if (expires && doc.can_change_retention) {
      expires.setAttribute("aria-expanded", "false");
    }
  }

  function hideExpiresTip() {
    if (expiresTipHideTimer) {
      clearTimeout(expiresTipHideTimer);
      expiresTipHideTimer = null;
    }
    if (expiresTip) expiresTip.hidden = true;
  }

  function showExpiresTip() {
    if (doc.can_change_retention || !expiresTip) return;
    if (expiresTipHideTimer) {
      clearTimeout(expiresTipHideTimer);
      expiresTipHideTimer = null;
    }
    expiresTip.hidden = false;
  }

  function wouldExpireStepNow(mode, days) {
    if (mode === "forever") return 0;
    var effDays = 0;
    if (mode === "default") {
      if (doc.org_retention_forever) return 0;
      effDays = Number(doc.org_retention_days) || 30;
    } else if (mode === "days") {
      effDays = Number(days) || 0;
    }
    if (effDays <= 0 || !doc.created_at) return 0;
    var createdMs = Date.parse(doc.created_at);
    if (isNaN(createdMs)) return 0;
    if (Date.now() > createdMs + effDays * 86400000) {
      return effDays;
    }
    return 0;
  }

  function saveStepRetention(mode, days) {
    if (expiresSaving || !doc.can_change_retention) return;
    if (expiresErr) expiresErr.hidden = true;
    if (expiresConfirm) expiresConfirm.hidden = true;
    pendingRetentionChoice = null;
    var payload = {retention_mode: mode};
    if (mode === "days") payload.retention_days = days;
    setExpiresBusy(true);
    fetch("/s/" + encodeURIComponent(doc.share_id), {
      method: "PATCH",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify(payload)
    }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (body) {
        return {ok: r.ok, body: body || {}};
      });
    }).then(function (res) {
      setExpiresBusy(false);
      if (!res.ok) {
        if (expiresErr) {
          expiresErr.textContent = res.body.error || "Could not update retention.";
          expiresErr.hidden = false;
        }
        return;
      }
      var b = res.body;
      notifyStepMutation();
      doc.retention_mode = b.retention_mode || mode;
      doc.retention_days = b.retention_days != null ? Number(b.retention_days) : null;
      doc.expires_label = b.expires_label || "";
      doc.expires_at = b.expires_at || "";
      doc.expires_in_days = b.expires_in_days != null ? Number(b.expires_in_days) : null;
      closeExpiresPop();
      renderExpires();
    }).catch(function () {
      setExpiresBusy(false);
      if (expiresErr) {
        expiresErr.textContent = "Network error while saving retention.";
        expiresErr.hidden = false;
      }
    });
  }

  function requestStepRetention(mode, days) {
    if (!doc.can_change_retention || expiresSaving) return;
    if (expiresErr) expiresErr.hidden = true;
    var overdueDays = wouldExpireStepNow(mode, days);
    if (overdueDays > 0 && expiresConfirm && expiresConfirmMsg) {
      pendingRetentionChoice = {mode: mode, days: days};
      expiresConfirmMsg.textContent = "This step is older than " + overdueDays + (overdueDays === 1 ? " day" : " days") + " and will be marked expired.";
      expiresConfirm.hidden = false;
      return;
    }
    saveStepRetention(mode, days);
  }

  function renderExpiresPresets() {
    if (!expiresPresets) return;
    expiresPresets.textContent = "";
    var curMode = doc.retention_mode || "default";
    var curDays = Number(doc.retention_days) || 0;
    var maxDays = Number(doc.retention_max_days) || 365;
    var canForever = !!doc.can_keep_forever;
    var orgDefLabel = doc.org_retention_forever
      ? "Org default (forever)"
      : ("Org default (" + (Number(doc.org_retention_days) || 30) + "d)");
    var candidates = [
      {mode: "default", days: 0, label: orgDefLabel},
      {mode: "days", days: 7, label: "7d"},
      {mode: "days", days: 30, label: "30d"},
      {mode: "days", days: 90, label: "90d"},
      {mode: "days", days: 365, label: "365d"},
      {mode: "days", days: 730, label: "730d"}
    ];
    var items = candidates.filter(function (item) {
      return item.mode !== "days" || item.days <= maxDays;
    });
    if (canForever) {
      items.push({mode: "forever", days: 0, label: "Keep forever"});
    }
    items.forEach(function (item) {
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "expires-preset";
      var active = (item.mode === "default" && curMode === "default") ||
        (item.mode === "forever" && curMode === "forever") ||
        (item.mode === "days" && curMode === "days" && curDays === item.days);
      if (active) btn.classList.add("is-on");
      btn.setAttribute("aria-pressed", active ? "true" : "false");
      btn.textContent = item.label;
      btn.addEventListener("click", function () {
        requestStepRetention(item.mode, item.days);
      });
      expiresPresets.appendChild(btn);
    });
    if (expiresDaysInput) {
      expiresDaysInput.max = String(maxDays);
      expiresDaysInput.placeholder = "1–" + maxDays;
      expiresDaysInput.value = (curMode === "days" && curDays > 0) ? String(curDays) : "";
    }
  }

  function renderExpires() {
    if (!expires || !expiresWrap) return;
    var canChange = !!doc.can_change_retention;
    var label = doc.expires_label || "";
    if (!label && canChange) {
      label = "Kept forever";
    }
    if (!label) {
      expiresWrap.hidden = true;
      expires.hidden = true;
      closeExpiresPop();
      hideExpiresTip();
      return;
    }
    expiresWrap.hidden = false;
    expires.hidden = false;
    expires.textContent = label;
    var curMode = doc.retention_mode || "default";
    var isCustom = canChange && (curMode === "days" || curMode === "forever");
    expires.classList.toggle("is-editable", canChange);
    expires.classList.toggle("is-locked", !canChange);
    expires.classList.toggle("is-custom", isCustom);
    if (canChange) {
      hideExpiresTip();
      expires.removeAttribute("aria-disabled");
      expires.removeAttribute("aria-describedby");
      expires.setAttribute("aria-haspopup", "dialog");
      expires.setAttribute("aria-expanded", (expiresPop && !expiresPop.hidden) ? "true" : "false");
      expires.title = "Change retention for this step";
      if (expiresPop && !expiresPop.hidden) {
        renderExpiresPresets();
      }
    } else {
      closeExpiresPop();
      var reason = doc.retention_disabled_reason || "Free plans keep screenshots for 14 days and step text for 30 days. Upgrade to a paid plan to change retention.";
      expires.setAttribute("aria-disabled", "true");
      expires.removeAttribute("aria-haspopup");
      expires.removeAttribute("aria-expanded");
      expires.setAttribute("aria-describedby", "expires-tip");
      expires.title = reason;
      if (expiresTip) {
        expiresTip.textContent = "";
        var span = document.createElement("span");
        span.textContent = reason;
        expiresTip.appendChild(span);
        var upgradeHref = safeUpgradeHref(doc.retention_upgrade_url || (window.__step23CloudStep && window.__step23CloudStep.billingUrl) || "");
        if (doc.viewer && upgradeHref && reason.indexOf("Upgrade") !== -1) {
          var br = document.createElement("br");
          expiresTip.appendChild(br);
          var link = document.createElement("a");
          link.href = upgradeHref;
          link.textContent = "Upgrade plan →";
          expiresTip.appendChild(link);
        }
      }
    }
  }

  if (expires && expiresWrap) {
    expires.addEventListener("click", function (ev) {
      ev.stopPropagation();
      if (doc.can_change_retention) {
        if (!expiresPop) return;
        if (expiresPop.hidden) {
          renderExpiresPresets();
          if (expiresConfirm) expiresConfirm.hidden = true;
          if (expiresErr) expiresErr.hidden = true;
          pendingRetentionChoice = null;
          expiresPop.hidden = false;
          expires.setAttribute("aria-expanded", "true");
        } else {
          closeExpiresPop();
        }
      } else if (expiresTip) {
        if (expiresTip.hidden) showExpiresTip();
        else hideExpiresTip();
      }
    });
    expiresWrap.addEventListener("mouseenter", function () {
      if (!doc.can_change_retention) showExpiresTip();
    });
    expiresWrap.addEventListener("mouseleave", function () {
      if (!doc.can_change_retention && expiresTip && !expiresTip.hidden) {
        expiresTipHideTimer = setTimeout(hideExpiresTip, 150);
      }
    });
    expires.addEventListener("focus", function () {
      if (!doc.can_change_retention) showExpiresTip();
    });
    expires.addEventListener("blur", function (ev) {
      if (!doc.can_change_retention && expiresWrap && (!ev.relatedTarget || !expiresWrap.contains(ev.relatedTarget))) {
        hideExpiresTip();
      }
    });
    if (expiresCustomForm) {
      expiresCustomForm.addEventListener("submit", function (ev) {
        ev.preventDefault();
        if (!doc.can_change_retention || !expiresDaysInput) return;
        var maxDays = Number(doc.retention_max_days) || 365;
        var raw = trimStr(expiresDaysInput.value);
        var n = Number(raw);
        if (!raw || !isFinite(n) || Math.floor(n) !== n || n < 1 || n > maxDays) {
          if (expiresErr) {
            expiresErr.textContent = "Enter a whole number from 1 to " + maxDays + " days.";
            expiresErr.hidden = false;
          }
          return;
        }
        requestStepRetention("days", n);
      });
    }
    if (expiresConfirmCancel) {
      expiresConfirmCancel.addEventListener("click", function () {
        pendingRetentionChoice = null;
        if (expiresConfirm) expiresConfirm.hidden = true;
      });
    }
    if (expiresConfirmYes) {
      expiresConfirmYes.addEventListener("click", function () {
        if (!pendingRetentionChoice) return;
        var ch = pendingRetentionChoice;
        pendingRetentionChoice = null;
        saveStepRetention(ch.mode, ch.days);
      });
    }
    listenGlobal(document, "click", function (ev) {
      if (!expiresWrap || expiresWrap.contains(ev.target)) return;
      if (expiresPop && !expiresPop.hidden) closeExpiresPop();
      if (expiresTip && !expiresTip.hidden) hideExpiresTip();
    });
    listenGlobal(document, "keydown", function (ev) {
      if (ev.key === "Escape") {
        if (expiresPop && !expiresPop.hidden) {
          closeExpiresPop();
          if (expires) expires.focus();
        } else if (expiresTip && !expiresTip.hidden) {
          hideExpiresTip();
        }
      }
    });
  }
  renderExpires();
  function eventTotalTokens(ev) {
    if (!ev) return 0;
    var inTok = Number(ev.input_tokens) || 0;
    var outTok = Number(ev.output_tokens) || 0;
    var cacheTok = Number(ev.cache_read_tokens) || 0;
    var tot = Number(ev.total_tokens) || 0;
    if (tot > 0) return Math.max(tot, inTok + outTok);
    var sum = inTok + cacheTok + outTok;
    return sum > 0 ? sum : 0;
  }
  function compactTokenCount(n) {
    n = Number(n) || 0;
    if (n <= 0) return "0";
    if (n < 1000) return String(Math.round(n));
    if (n < 1000000) return (n / 1000).toFixed(1).replace(/\.0$/, "") + "k";
    return (n / 1000000).toFixed(1).replace(/\.0$/, "") + "M";
  }
  function commaInt(n) {
    n = Math.max(0, Math.round(Number(n) || 0));
    return String(n).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  }
  function tokenPillLabel(total) {
    total = Number(total) || 0;
    if (total <= 0) return "";
    return total === 1 ? "1 token" : (compactTokenCount(total) + " tokens");
  }
  function tokenBreakdownText(u) {
    if (!u) return "";
    var inTok = Number(u.input_tokens) || 0;
    var outTok = Number(u.output_tokens) || 0;
    var cacheTok = Number(u.cache_read_tokens) || 0;
    var tot = eventTotalTokens(u);
    if (tot <= 0) return "";
    var base = commaInt(tot) + (tot === 1 ? " token" : " tokens");
    var parts = [];
    if (inTok > 0 || outTok > 0 || cacheTok > 0) {
      if (inTok > 0 || outTok > 0) parts.push(commaInt(inTok) + " in");
      if (cacheTok > 0) parts.push(commaInt(cacheTok) + " cached");
      if (inTok > 0 || outTok > 0) parts.push(commaInt(outTok) + " out");
    }
    return parts.length ? (base + " (" + parts.join(" · ") + ")") : base;
  }
  function isEmptySessionEvent(ev) {
    return ev && ev.kind === "session" && !trimStr(ev.text) && !trimStr(ev.args) && !trimStr(ev.result) && !trimStr(ev.tool_name) && eventTotalTokens(ev) === 0;
  }
  function parseStamp(ts) {
    if (!ts) return {ok: false, sec: 0, ns: 0};
    var m = /^(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:?\d{2})?$/i.exec(String(ts));
    if (m) {
      var base = Date.parse(m[1] + (m[3] || "Z"));
      if (!isNaN(base)) {
        var frac = ((m[2] || "") + "000000000").slice(0, 9);
        return {ok: true, sec: Math.floor(base / 1000), ns: Number(frac)};
      }
    }
    var ms = Date.parse(ts);
    if (!isNaN(ms)) {
      var rem = ((ms % 1000) + 1000) % 1000;
      return {ok: true, sec: Math.floor((ms - rem) / 1000), ns: rem * 1000000};
    }
    return {ok: false, sec: 0, ns: 0};
  }
  function kindRank(k) {
    if (k === "user_prompt") return 0;
    if (k === "frame") return 1;
    if (k === "command") return 2;
    if (k === "thought") return 3;
    if (k === "security_gate") return 3.5;
    if (k === "tool_call") return 4;
    if (k === "tool_result") return 5;
    if (k === "assistant_response") return 6;
    if (k === "subagent") return 7;
    return 8;
  }
  var frames = [];
  var rawEvents = [];
  var stepTokens = {input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, total_tokens: 0};
  var stepTokensEl = document.getElementById("steptokens");
  function cloneAnnotationObj(ann, fallbackSeq) {
    var a = (ann && typeof ann === "object") ? ann : {};
    return {
      seq: a.seq != null ? a.seq : (fallbackSeq || 0),
      strokes: (a.strokes || []).map(function (s) { return JSON.parse(JSON.stringify(s)); }),
      notes: (a.notes || []).map(function (n) { return Object.assign({}, n); }),
      comment: a.comment || "",
      version: a.version || 0
    };
  }
  function deriveThumbURL(rawUrl) {
    if (!rawUrl || typeof rawUrl !== "string") return "";
    return rawUrl.replace(/\/(s|runs)\/([^/?#]+)\/frames\/(\d+)/, "/$1/$2/thumb/$3");
  }
  function framePreviewURL(f) {
    if (!f) return "";
    return f.thumb_url || deriveThumbURL(f.image_url) || f.image_url || "";
  }
  function frameIntrinsicDims(f) {
    if (!f) return null;
    var w = Number(f.width) || (f.monitor && Number(f.monitor.w)) || Number(doc.screen_w) || 0;
    var h = Number(f.height) || (f.monitor && Number(f.monitor.h)) || Number(doc.screen_h) || 0;
    return (w > 0 && h > 0) ? {w: w, h: h} : null;
  }
  function buildStepFrames() {
    frames = (doc.frames || []).map(function (f) {
      var copy = Object.assign({}, f);
      copy.kind = "frame";
      copy.image_url = localStepURL(f.image_url);
      copy.thumb_url = f.thumb_url ? localStepURL(f.thumb_url) : deriveThumbURL(copy.image_url);
      copy.annotations = cloneAnnotationObj(f.annotations, f.seq);
      return copy;
    });
    (doc.commands || []).forEach(function (c) {
      frames.push({
        kind: "command",
        branch: c.branch || "",
        parent_branch: c.parent_branch || "",
        fork_kind: c.fork_kind || "",
        fork_seq: c.fork_seq || 0,
        fork_branch: c.fork_branch || "",
        join: !!c.join,
        received_at: c.received_at || "",
        seq: c.seq,
        ts: c.started_at,
        trigger: "command",
        image_url: "",
        command: c.command,
        cwd: c.cwd || "",
        shell: c.shell || "",
        hostname: c.hostname || "",
        exit_code: c.exit_code,
        duration_ms: c.duration_ms,
        redacted: !!c.redacted,
        truncated: !!c.truncated,
        description: c.description || "",
        annotations: cloneAnnotationObj(c.annotations, c.seq)
      });
    });
    rawEvents = doc.events || [];
    stepTokens = (function () {
      if (doc.token_usage && eventTotalTokens(doc.token_usage) > 0) {
        return {
          input_tokens: Number(doc.token_usage.input_tokens) || 0,
          output_tokens: Number(doc.token_usage.output_tokens) || 0,
          cache_read_tokens: Number(doc.token_usage.cache_read_tokens) || 0,
          total_tokens: eventTotalTokens(doc.token_usage)
        };
      }
      var acc = {input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, total_tokens: 0};
      rawEvents.forEach(function (ev) {
        acc.input_tokens += Number(ev.input_tokens) || 0;
        acc.output_tokens += Number(ev.output_tokens) || 0;
        acc.cache_read_tokens += Number(ev.cache_read_tokens) || 0;
        acc.total_tokens += eventTotalTokens(ev);
      });
      return acc;
    })();
    if (stepTokensEl) {
      var stLabel = tokenPillLabel(stepTokens.total_tokens);
      stepTokensEl.textContent = stLabel;
      stepTokensEl.title = tokenBreakdownText(stepTokens);
      stepTokensEl.hidden = !stLabel;
    }
    var hasSubstantive = frames.length > 0;
    if (!hasSubstantive) {
      for (var ei = 0; ei < rawEvents.length; ei++) {
        if (!isEmptySessionEvent(rawEvents[ei])) { hasSubstantive = true; break; }
      }
    }
    var filteredEvents = [];
    if (rawEvents.length) {
      if (!hasSubstantive) filteredEvents = [rawEvents[0]];
      else filteredEvents = rawEvents.filter(function (ev) { return !isEmptySessionEvent(ev); });
    }
    filteredEvents.forEach(function (ev) {
      var ek = ev.kind || "session";
      frames.push({
        kind: "telemetry",
        event_kind: ek,
        id: ev.id || "",
        seq: 0,
        ts: ev.ts || "",
        trigger: ek,
        image_url: "",
        duration_ms: ev.duration_ms,
        tool_name: ev.tool_name || "",
        harness: ev.harness || "",
        model: ev.model || "",
        hostname: ev.hostname || "",
        status: ev.status || "",
        text: ev.text || "",
        args: ev.args || "",
        args_deferred: !!ev.args_deferred,
        args_bytes: Number(ev.args_bytes) || 0,
        result: ev.result || "",
        result_deferred: !!ev.result_deferred,
        result_bytes: Number(ev.result_bytes) || 0,
        input_tokens: Number(ev.input_tokens) || 0,
        output_tokens: Number(ev.output_tokens) || 0,
        cache_read_tokens: Number(ev.cache_read_tokens) || 0,
        total_tokens: eventTotalTokens(ev),
        redacted: !!ev.redacted,
        truncated: !!ev.truncated,
        annotations: cloneAnnotationObj(ev.annotations, 0)
      });
    });
    frames.forEach(function (f, ord) { f._order = ord; f._stamp = parseStamp(f.ts); });
    frames.sort(function (a, b) {
      var sa = a._stamp, sb = b._stamp;
      if (sa.ok !== sb.ok) return sa.ok ? -1 : 1;
      if (sa.ok) {
        if (sa.sec !== sb.sec) return sa.sec - sb.sec;
        if (sa.ns !== sb.ns) return sa.ns - sb.ns;
      }
      var ka = a.kind === "telemetry" ? a.event_kind : a.kind;
      var kb = b.kind === "telemetry" ? b.event_kind : b.kind;
      var ra = kindRank(ka), rb = kindRank(kb);
      if (ra !== rb) return ra - rb;
      if ((a.seq || 0) !== (b.seq || 0) && a.seq > 0 && b.seq > 0) return a.seq - b.seq;
      var ida = a.id || "", idb = b.id || "";
      if (ida !== idb) return ida < idb ? -1 : 1;
      return a._order - b._order;
    });
    var eventOrdinal = 0;
    frames.forEach(function (f) {
      if (f.kind === "telemetry" && !(f.seq > 0)) {
        eventOrdinal++;
        f.seq = eventOrdinal;
      }
    });
  }
  buildStepFrames();
  var deferredEvInFlight = Object.create(null);
  var allEventsHydratePromise = null;
  function formatByteSize(n) {
    n = Number(n) || 0;
    if (n < 1024) return n + " B";
    if (n < 1024 * 1024) return (n / 1024).toFixed(n < 10240 ? 1 : 0) + " KB";
    return (n / (1024 * 1024)).toFixed(1) + " MB";
  }
  function renderDeferredBarHTML(evId, label, byteCount) {
    if (!evId) return "";
    var sizeText = byteCount > 0 ? (" (" + formatByteSize(byteCount) + ")") : "";
    return "<div class=\"trace-deferred-bar\" data-ui-chrome=\"1\"><span class=\"trace-deferred-note\">Preview shown — full " + escapeText(label) + escapeText(sizeText) + "</span><button type=\"button\" class=\"ghost btn-xs trace-deferred-btn\" data-hydrate-event=\"" + escapeAttr(evId) + "\">Load full " + escapeText(label) + "</button></div>";
  }
  function createDeferredBarNode(evId, label, byteCount) {
    var wrap = document.createElement("div");
    wrap.className = "trace-deferred-bar";
    wrap.setAttribute("data-ui-chrome", "1");
    var note = document.createElement("span");
    note.className = "trace-deferred-note";
    note.textContent = "Preview shown — full " + label + (byteCount > 0 ? (" (" + formatByteSize(byteCount) + ")") : "");
    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "ghost btn-xs trace-deferred-btn";
    btn.setAttribute("data-hydrate-event", evId || "");
    btn.textContent = "Load full " + label;
    wrap.appendChild(note);
    wrap.appendChild(btn);
    return wrap;
  }
  function applyHydratedTracePayloads(items) {
    if (!items || !items.length) return false;
    var byId = Object.create(null);
    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      if (it && it.id) byId[it.id] = it;
    }
    var changed = false;
    var activeChanged = false;
    if (Array.isArray(doc.events)) {
      for (var d = 0; d < doc.events.length; d++) {
        var dev = doc.events[d];
        if (!dev || !dev.id || !byId[dev.id]) continue;
        var src = byId[dev.id];
        if (dev.args_deferred || dev.result_deferred) {
          dev.args = src.args || "";
          dev.result = src.result || "";
          delete dev.args_deferred;
          delete dev.args_bytes;
          delete dev.result_deferred;
          delete dev.result_bytes;
          changed = true;
        }
      }
    }
    var anyRemaining = false;
    for (var k = 0; k < frames.length; k++) {
      var fr = frames[k];
      if (!fr || fr.kind !== "telemetry") continue;
      if (fr.id && byId[fr.id] && (fr.args_deferred || fr.result_deferred)) {
        var item = byId[fr.id];
        fr.args = item.args || "";
        fr.result = item.result || "";
        fr.args_deferred = false;
        fr.args_bytes = 0;
        fr.result_deferred = false;
        fr.result_bytes = 0;
        changed = true;
        if (k === index) activeChanged = true;
      }
      if (fr.args_deferred || fr.result_deferred) anyRemaining = true;
    }
    doc.events_deferred = anyRemaining;
    if (!changed) return false;
    if (activeChanged && typeof traceBox !== "undefined" && traceBox && frames[index] && frames[index].kind === "telemetry") {
      var stTop = traceBox.scrollTop;
      var stLeft = traceBox.scrollLeft;
      traceBox.innerHTML = renderTelemetry(frames[index]);
      traceBox.scrollTop = stTop;
      traceBox.scrollLeft = stLeft;
    }
    ctxDirty = true;
    textDirty = true;
    if (activeTerms && activeTerms.length) {
      rebuildSearch({jump: false, syncURL: false});
    } else if (viewMode === "context") {
      renderContextView({skipScrollRestore: true});
    } else if (viewMode === "raw") {
      renderTextView();
    }
    return true;
  }
  function hydrateEventByID(evId) {
    if (!evId || !doc.share_id) return Promise.resolve(false);
    var needs = false;
    for (var i = 0; i < frames.length; i++) {
      var f = frames[i];
      if (f && f.kind === "telemetry" && f.id === evId && (f.args_deferred || f.result_deferred)) {
        needs = true;
        break;
      }
    }
    if (!needs) return Promise.resolve(false);
    if (deferredEvInFlight[evId]) return deferredEvInFlight[evId];
    var p = fetch("/s/" + encodeURIComponent(doc.share_id) + "/trace-events/" + encodeURIComponent(evId), {credentials: "same-origin"})
      .then(function (res) {
        if (!res.ok) throw new Error("HTTP " + res.status);
        return res.json();
      })
      .then(function (data) {
        delete deferredEvInFlight[evId];
        return applyHydratedTracePayloads(data ? [data] : []);
      })
      .catch(function () {
        delete deferredEvInFlight[evId];
        return false;
      });
    deferredEvInFlight[evId] = p;
    return p;
  }
  function ensureAllEventsHydrated() {
    if (!doc.events_deferred || !doc.share_id) return Promise.resolve(false);
    if (allEventsHydratePromise) return allEventsHydratePromise;
    var p = fetch("/s/" + encodeURIComponent(doc.share_id) + "/trace-events", {credentials: "same-origin"})
      .then(function (res) {
        if (!res.ok) throw new Error("HTTP " + res.status);
        return res.json();
      })
      .then(function (data) {
        doc.events_deferred = false;
        return applyHydratedTracePayloads((data && data.events) || []);
      })
      .catch(function () {
        allEventsHydratePromise = null;
        return false;
      });
    allEventsHydratePromise = p;
    return p;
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
  function isLiveWritable() {
    return !doc.finalized && !!doc.can_write;
  }
  function defaultTextPinHint() {
    return isLiveWritable()
      ? "Select text in a step to comment — the running agent will react"
      : "Select text in a step to add a comment";
  }
  function syncLiveCommentUI() {
    var live = isLiveWritable();
    document.body.classList.toggle("is-live-commentable", live);
    var banner = document.getElementById("live-react-banner");
    if (banner) banner.hidden = !live;
    var toolsHint = document.getElementById("tools-live-hint");
    if (toolsHint) toolsHint.hidden = !live;
    var composerLive = document.getElementById("composer-live-note");
    if (composerLive) composerLive.hidden = !live;
    var compInput = document.getElementById("composer-text");
    if (compInput) compInput.placeholder = live ? "Comment — running agent will react…" : "Comment";
    var compSave = document.getElementById("composer-save");
    if (compSave) compSave.textContent = live ? "Comment & notify agent" : "Comment";
    var threadHeadLive = document.getElementById("thread-head-live");
    if (threadHeadLive) threadHeadLive.hidden = !live;
    var threadLive = document.getElementById("thread-live-note");
    if (threadLive) threadLive.hidden = !live;
    var threadInput = document.getElementById("threadtext");
    if (threadInput) threadInput.placeholder = live ? "Comment on this step — the running agent will react…" : "Comment on the whole step";
    var threadBtn = document.getElementById("threadadd");
    if (threadBtn) threadBtn.textContent = live ? "Comment & notify agent" : "Add comment";
    var selTrigger = document.getElementById("text-sel-trigger");
    if (selTrigger) selTrigger.textContent = live ? "+ Comment (agent will react)" : "+ Comment on selection";
    var selLive = document.getElementById("text-sel-live-note");
    if (selLive) selLive.hidden = !live;
    var selInput = document.getElementById("text-sel-input");
    if (selInput) selInput.placeholder = live ? "Comment on selection — running agent will react…" : "Comment on selected text…";
    var selSave = document.getElementById("text-sel-save");
    if (selSave) selSave.textContent = live ? "Comment & notify agent" : "Comment";
    var inlinePop = document.querySelector(".inline-pin-pop");
    if (inlinePop) {
      var inLive = inlinePop.querySelector(".composer-live-note");
      if (inLive) inLive.hidden = !live;
      var inTa = inlinePop.querySelector("textarea");
      if (inTa) inTa.placeholder = live ? "Comment — running agent will react…" : "Add pinned comment…";
      var inSave = inlinePop.querySelector("[data-inline-pin-save]");
      if (inSave) inSave.textContent = live ? "Pin & notify agent" : "Pin";
    }
    var hintEl = document.getElementById("text-pin-hint");
    if (hintEl && hintEl.hidden) hintEl.textContent = defaultTextPinHint();
  }
  var stepStatusTimer = null;
  function initStepStatus() {
    if (stepStatusTimer) {
      clearInterval(stepStatusTimer);
      stepStatusTimer = null;
    }
    var running = !doc.finalized;
    var durMS = typeof doc.duration_ms === "number" ? doc.duration_ms : -1;
    var liveStart = Number(doc.live_start_ms) || 0;
    if (durMS < 0) {
      var minT = Infinity, maxT = -Infinity;
      frames.forEach(function (f) {
        var t = Date.parse(f.ts || "");
        if (!isNaN(t)) {
          if (t < minT) minT = t;
          var end = t + (Number(f.duration_ms) > 0 ? Number(f.duration_ms) : 0);
          if (end > maxT) maxT = end;
        }
      });
      var span = (isFinite(minT) && isFinite(maxT) && maxT > minT) ? (maxT - minT) : 0;
      var created = Date.parse(doc.created_at || "");
      if (running) {
        if (!liveStart) {
          if (!isNaN(created)) liveStart = created - span;
          else if (isFinite(minT)) liveStart = minT;
          else liveStart = Date.now();
        }
        durMS = Math.max(span, Date.now() - liveStart);
      } else {
        durMS = span;
      }
    }
    if (running && !(liveStart > 0)) {
      liveStart = Date.now() - Math.max(0, durMS);
    }
    function extractAskQuestionText(rawArgs, fallback) {
      var trimmed = trimStr(rawArgs);
      if (trimmed && (trimmed.charAt(0) === "{" || trimmed.charAt(0) === "[")) {
        try {
          var parsed = JSON.parse(trimmed);
          var arr = Array.isArray(parsed) ? parsed : (parsed && (parsed.questions || parsed.prompts || parsed.items));
          if (typeof arr === "string" && (trimStr(arr).charAt(0) === "[" || trimStr(arr).charAt(0) === "{")) {
            try {
              var innerParsed = JSON.parse(trimStr(arr));
              arr = Array.isArray(innerParsed) ? innerParsed : [innerParsed];
            } catch (eInner) {}
          }
          if (Array.isArray(arr) && arr.length > 0) {
            var qs = [];
            for (var qi = 0; qi < arr.length; qi++) {
              var it = arr[qi];
              var q = typeof it === "string" ? trimStr(it) : trimStr(it && (it.question || it.prompt || it.text || it.message || it.title || it.header));
              if (q) qs.push(q);
            }
            if (qs.length === 1) return qs[0];
            if (qs.length > 1) return qs[0] + " (+" + (qs.length - 1) + " more)";
          }
          if (parsed && !Array.isArray(parsed)) {
            var single = trimStr(parsed.question || parsed.prompt || parsed.message || parsed.text || parsed.title);
            if (single) return single;
            var detObj = parsed.details;
            if (detObj && typeof detObj === "object") {
              var detText = trimStr(detObj.question || detObj.prompt || detObj.message || detObj.description || detObj.title);
              if (detText) return detText;
            }
          }
        } catch (e) {}
      }
      var fb = trimStr(fallback);
      if (fb && !isAskUserToolName(fb)) return fb;
      return "";
    }
    function detectClientAskUserQuestion() {
      for (var fi = frames.length - 1; fi >= 0; fi--) {
        var f = frames[fi];
        if (!f || f.kind === "frame") continue;
        var ek = f.kind === "telemetry" ? (f.event_kind || "session") : f.kind;
        if (ek === "session" && !isWaitingForUserStatus(f.status)) continue;
        if ((ek === "tool_call" && (isAskUserToolName(f.tool_name) || isWaitingForUserStatus(f.status))) ||
            (ek === "session" && isWaitingForUserStatus(f.status))) {
          return {
            code: "waiting_for_user",
            label: "Waiting for user",
            detail: trimStr(doc.step_status_detail) || extractAskQuestionText(f.args, f.text)
          };
        }
        return null;
      }
      return null;
    }
    function classifyClientStatus() {
      var code = trimStr(doc.step_status);
      var lbl = trimStr(doc.step_status_label);
      var det = trimStr(doc.step_status_detail);
      if (code === "waiting_for_user") {
        return {code: "waiting_for_user", label: lbl || "Waiting for user", detail: det};
      }
      if (running) {
        var clientAsk = detectClientAskUserQuestion();
        if (clientAsk) return clientAsk;
        return {code: "running", label: "Running", detail: ""};
      }
      if (!code) {
        for (var i = rawEvents.length - 1; i >= 0; i--) {
          var ev = rawEvents[i] || {};
          var st = trimStr(ev.status).toLowerCase();
          var tx = trimStr(ev.text || ev.result).toLowerCase();
          if (!st && !tx) continue;
          if (/quota|resource_exhausted|resource exhausted|rate[_ -]?limit|too many requests|token[_ ]budget|429|out of credits|usage limit|spending limit/.test(st + " " + tx)) {
            code = "quota_exceeded"; det = det || trimStr(ev.text); break;
          }
          if (/stopped_by_user|user_cancel|canceled|cancelled|aborted|interrupted|user_abort/.test(st) || /stopped by user|canceled by user|cancelled by user|aborted by user/.test(tx)) {
            code = "stopped_by_user"; det = det || trimStr(ev.text); break;
          }
          if ((ev.kind === "session" || ev.kind === "assistant_response") && (/^(error|status_code_error|failed|failure|max_invocations|max_forced_invocations)$/.test(st))) {
            code = "error"; det = det || trimStr(ev.text); break;
          }
          if (ev.kind !== "session") break;
        }
        if (!code) {
          var finAsk = detectClientAskUserQuestion();
          if (finAsk) return finAsk;
        }
      }
      if (!code) code = "completed";
      if (!lbl) {
        if (code === "waiting_for_user") lbl = "Waiting for user";
        else if (code === "quota_exceeded") lbl = "Out of quota";
        else if (code === "stopped_by_user") lbl = "Stopped by user";
        else if (code === "error") lbl = "Failed";
        else lbl = "Completed";
      }
      return {code: code, label: lbl, detail: det};
    }
    function escAttr(s) {
      return String(s || "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
    }
    var resolved = classifyClientStatus();
    var label = formatStepDuration(durMS, running);
    var icons = {
      waiting_for_user: '<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M6.35 6.2a1.75 1.75 0 1 1 2.55 1.55c-.55.3-.9.68-.9 1.25v.2" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/><circle cx="8" cy="11.55" r="0.85" fill="currentColor"/></svg>',
      completed: '<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M5.4 8.2l1.75 1.75 3.55-3.65" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>',
      quota_exceeded: '<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 2.25L14.25 13H1.75L8 2.25z" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round"/><path d="M8 6.25v3.1" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/><circle cx="8" cy="11.35" r="0.8" fill="currentColor"/></svg>',
      stopped_by_user: '<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><rect x="5.75" y="5.75" width="4.5" height="4.5" rx="0.9" fill="currentColor"/></svg>',
      error: '<svg class="chip-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M5.75 5.75l4.5 4.5M10.25 5.75l-4.5 4.5" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>'
    };
    var clsMap = {
      running: "is-running",
      waiting_for_user: "is-waiting",
      completed: "is-completed",
      quota_exceeded: "is-quota",
      stopped_by_user: "is-stopped",
      error: "is-error"
    };
    function tooltipFor(st) {
      if (st.code === "waiting_for_user") {
        if (st.detail && st.detail.toLowerCase() !== st.label.toLowerCase()) {
          return "Waiting for user: " + st.detail;
        }
        return "Agent asked a question and is waiting for your answer";
      }
      if (st.code === "running") {
        return doc.can_write
          ? "Step is running — comments and pins will cause the agent to react"
          : "Step is still running";
      }
      var hasDet = st.detail && st.detail.toLowerCase() !== st.label.toLowerCase();
      if (hasDet) return st.label + ": " + st.detail;
      if (st.code === "quota_exceeded") return "Stopped because token or API quota was exceeded";
      if (st.code === "stopped_by_user") return "Stopped by user";
      if (st.code === "error") return "Step ended with an error";
      return label ? ("Completed in " + label) : "Step completed";
    }
    function paintBadge(el, durId) {
      if (!el) return;
      el.hidden = false;
      var idAttr = durId ? (' id="' + durId + '"') : "";
      var cls = clsMap[resolved.code] || "is-completed";
      el.className = "chip chip-duration " + cls;
      el.setAttribute("data-step-status", resolved.code);
      if (el.id === "stepstatus") el.title = tooltipFor(resolved);
      if (running && resolved.code === "waiting_for_user") {
        el.setAttribute("role", "status");
        el.innerHTML = icons.waiting_for_user + '<span data-step-status-label>' + escAttr(resolved.label) + '</span><span class="dot-sep" aria-hidden="true">·</span><span' + idAttr + ' data-step-duration data-live-start="' + liveStart + '">' + escAttr(label) + '</span>';
      } else if (running) {
        el.setAttribute("role", "status");
        el.innerHTML = '<i class="run-dot" aria-hidden="true"></i><span data-step-status-label>Running</span><span class="dot-sep" aria-hidden="true">·</span><span' + idAttr + ' data-step-duration data-live-start="' + liveStart + '">' + escAttr(label) + '</span>';
      } else {
        el.removeAttribute("role");
        var icon = icons[resolved.code] || icons.completed;
        el.innerHTML = icon + '<span data-step-status-label>' + escAttr(resolved.label) + '</span><span class="dot-sep" aria-hidden="true">·</span><span' + idAttr + ' data-step-duration>' + escAttr(label) + '</span>';
      }
    }
    paintBadge(document.getElementById("stepstatus"), "stepduration");
    paintBadge(document.getElementById("viewstatus"), "viewduration");
    syncLiveCommentUI();
    if (running) {
      var nodes = document.querySelectorAll("[data-step-duration]");
      stepStatusTimer = setInterval(function () {
        var next = formatStepDuration(Math.max(durMS, Date.now() - liveStart), true);
        for (var k = 0; k < nodes.length; k++) nodes[k].textContent = next;
      }, 1000);
    }
  }
  initStepStatus();
  var CONTEXT_VIEW_STEP_LIMIT = 600;
  function normalizeViewMode(v) {
    if (v === "raw" || v === "text") return "raw";
    if (v === "preview") return "preview";
    if (v === "context") return "context";
    return "";
  }
  function getDefaultViewMode() {
    return frames.length > CONTEXT_VIEW_STEP_LIMIT ? "raw" : "context";
  }
  var index = 0;
  var defaultViewMode = getDefaultViewMode();
  var viewMode = defaultViewMode;
  var screenshotsOnly = false;
  var interactionOnly = false;
  var errorsOnly = false;
  var canonicalEventFilterOrder = [
    "user_prompt",
    "thought",
    "security_gate",
    "command",
    "tool_call",
    "tool_result",
    "assistant_response",
    "subagent",
    "artifact",
    "session"
  ];
  var eventFilterLabels = {
    "user_prompt": "Prompts",
    "thought": "Thoughts",
    "security_gate": "Security gates",
    "command": "Commands",
    "tool_call": "Tool calls",
    "tool_result": "Tool results",
    "assistant_response": "Responses",
    "subagent": "Subagents",
    "artifact": "Artifacts",
    "session": "Session"
  };
  var isPublicDemoRun = trimStr(doc.owner || "").toLowerCase() === "demo@23step.com";
  var defaultExcludedEventFilters = [];
  var eventFilterMode = "all";
  var eventFilters = [];
  var excludedEventFilters = [];
  var eventFilter = "all";
  function normalizeEventFilterKeys(raw) {
    var list = [];
    if (Array.isArray(raw)) {
      raw.forEach(function (v) {
        if (v != null) list = list.concat(String(v).split(","));
      });
    } else if (raw != null && raw !== "") {
      list = String(raw).split(",");
    }
    var seen = Object.create(null);
    var extra = [];
    for (var i = 0; i < list.length; i++) {
      var k = trimStr(list[i]);
      if (!k || k === "frame") continue;
      if (k === "all") return [];
      if (!seen[k]) {
        seen[k] = true;
        if (canonicalEventFilterOrder.indexOf(k) < 0) extra.push(k);
      }
    }
    var out = [];
    canonicalEventFilterOrder.forEach(function (ck) {
      if (seen[ck]) out.push(ck);
    });
    return out.concat(extra);
  }
  function parseEventFilterSpec(raw) {
    if (raw && typeof raw === "object" && !Array.isArray(raw)) {
      var m = trimStr(raw.mode || "");
      if (m === "all") return {mode: "all", keys: []};
      if (m === "exclude") {
        var exObj = normalizeEventFilterKeys(raw.keys);
        return exObj.length ? {mode: "exclude", keys: exObj} : {mode: "all", keys: []};
      }
      if (m === "include") {
        var inObj = normalizeEventFilterKeys(raw.keys);
        return inObj.length ? {mode: "include", keys: inObj} : {mode: "all", keys: []};
      }
    }
    var list = [];
    if (Array.isArray(raw)) {
      raw.forEach(function (v) {
        if (v != null) list = list.concat(String(v).split(","));
      });
    } else if (raw != null && raw !== "") {
      list = String(raw).split(",");
    }
    var pos = [];
    var neg = [];
    for (var i = 0; i < list.length; i++) {
      var tok = trimStr(list[i]);
      if (!tok || tok === "frame") continue;
      if (tok === "all") return {mode: "all", keys: []};
      if (tok === "default") return {mode: "all", keys: []};
      if (tok.charAt(0) === "-" || tok.charAt(0) === "!") {
        var stripped = trimStr(tok.slice(1));
        if (stripped && stripped !== "frame" && stripped !== "all") neg.push(stripped);
      } else {
        pos.push(tok);
      }
    }
    if (pos.length) {
      var normPos = normalizeEventFilterKeys(pos);
      return normPos.length ? {mode: "include", keys: normPos} : {mode: "all", keys: []};
    }
    if (neg.length) {
      var normNeg = normalizeEventFilterKeys(neg);
      return normNeg.length ? {mode: "exclude", keys: normNeg} : {mode: "all", keys: []};
    }
    return {mode: "all", keys: []};
  }
  function setEventFilterState(mode, nextKeys) {
    if (mode === "exclude") {
      var normEx = normalizeEventFilterKeys(nextKeys);
      if (!normEx.length) {
        eventFilterMode = "all";
        eventFilters = [];
        excludedEventFilters = [];
        eventFilter = "all";
      } else {
        eventFilterMode = "exclude";
        eventFilters = [];
        excludedEventFilters = normEx;
        eventFilter = excludedEventFilters.map(function (k) { return "-" + k; }).join(",");
      }
    } else if (mode === "include") {
      var normIn = normalizeEventFilterKeys(nextKeys);
      if (!normIn.length) {
        eventFilterMode = "all";
        eventFilters = [];
        excludedEventFilters = [];
        eventFilter = "all";
      } else {
        eventFilterMode = "include";
        eventFilters = normIn;
        excludedEventFilters = [];
        eventFilter = eventFilters.join(",");
      }
    } else {
      eventFilterMode = "all";
      eventFilters = [];
      excludedEventFilters = [];
      eventFilter = "all";
    }
    if (typeof api === "object" && api) {
      api.eventFilterMode = eventFilterMode;
      api.eventFilter = eventFilter;
      api.eventFilters = eventFilters.slice();
      api.excludedEventFilters = excludedEventFilters.slice();
    }
  }
  function isDefaultEventFilterState() {
    return eventFilterMode === "all";
  }
  function hasActiveEventFilter() {
    return eventFilterMode !== "all";
  }
  function isEventFilterSelected(key) {
    if (!key) return false;
    if (key === "all") return eventFilterMode === "all";
    if (eventFilterMode === "all") return false;
    if (eventFilterMode === "exclude") return excludedEventFilters.indexOf(key) < 0;
    return eventFilters.indexOf(key) >= 0;
  }
  function bypassDefaultEventExclusions() {
    return false;
  }
  function frameMatchesEventFilter(f) {
    if (eventFilterMode === "all") return true;
    var ek = frameEventFilterKey(f);
    if (eventFilterMode === "exclude") {
      return !ek || excludedEventFilters.indexOf(ek) < 0;
    }
    return !!ek && eventFilters.indexOf(ek) >= 0;
  }
  function frameMatchesActiveEventFilter(f) {
    if (bypassDefaultEventExclusions()) return true;
    return frameMatchesEventFilter(f);
  }
  function eventFilterAllowsUserPrompt() {
    if (eventFilterMode === "all") return true;
    if (eventFilterMode === "exclude") return excludedEventFilters.indexOf("user_prompt") < 0;
    return eventFilters.indexOf("user_prompt") >= 0;
  }
  function eventFilterAllowsStepComments() {
    return eventFilterMode !== "include";
  }
  function findFrameIndexByEventID(evID) {
    var want = trimStr(evID || "");
    if (!want || !frames.length) return -1;
    for (var i = 0; i < frames.length; i++) {
      if (frames[i] && trimStr(frames[i].id || "") === want) return i;
    }
    for (var j = 0; j < frames.length; j++) {
      var fj = frames[j];
      if (fj && fj.kind === "telemetry" && fj.event_kind === "security_gate") {
        var sg = parseSecurityGateMeta(fj);
        if (sg && sg.alertId && sg.alertId === want) return j;
      }
    }
    return -1;
  }
  function isKnownEventFilterToken(raw) {
    var tok = trimStr(raw || "");
    if (!tok) return false;
    if (tok.charAt(0) === "-" || tok.charAt(0) === "!") return true;
    var low = tok.toLowerCase();
    if (low === "all" || low === "default" || low === "frame") return true;
    if (canonicalEventFilterOrder.indexOf(tok) >= 0 || canonicalEventFilterOrder.indexOf(low) >= 0) return true;
    for (var i = 0; i < frames.length; i++) {
      var ek = frameEventFilterKey(frames[i]);
      if (ek && ek === tok) return true;
    }
    return false;
  }
  function extractQueryEventParams(sp) {
    var eventID = "";
    var filterValues = [];
    if (!sp) return {eventID: "", filterValues: []};
    eventID = trimStr(sp.get("event_id") || "");
    var rawEvents = sp.getAll("event");
    for (var i = 0; i < rawEvents.length; i++) {
      var tok = trimStr(rawEvents[i] || "");
      if (!tok) continue;
      if (tok.indexOf(",") >= 0) {
        var parts = tok.split(",");
        var keptFilters = [];
        for (var pi = 0; pi < parts.length; pi++) {
          var part = trimStr(parts[pi] || "");
          if (!part) continue;
          if (part.charAt(0) === "-" || part.charAt(0) === "!") {
            keptFilters.push(part);
          } else if (!eventID && findFrameIndexByEventID(part) >= 0) {
            eventID = part;
          } else if (isKnownEventFilterToken(part)) {
            keptFilters.push(part);
          } else if (!eventID) {
            eventID = part;
          }
        }
        if (keptFilters.length) filterValues.push(keptFilters.join(","));
        continue;
      }
      if (tok.charAt(0) === "-" || tok.charAt(0) === "!") {
        filterValues.push(tok);
        continue;
      }
      if (!eventID && findFrameIndexByEventID(tok) >= 0) {
        eventID = tok;
        continue;
      }
      if (isKnownEventFilterToken(tok)) {
        filterValues.push(tok);
        continue;
      }
      if (!eventID) {
        eventID = tok;
      }
    }
    return {eventID: eventID, filterValues: filterValues};
  }
  function stripEventIDFromQueryParams(sp) {
    if (!sp) return;
    sp.delete("event_id");
    sp.delete("focus");
    var parsed = extractQueryEventParams(sp);
    if (!parsed.eventID) return;
    sp.delete("event");
    if (parsed.filterValues.length) {
      sp.set("event", parsed.filterValues.join(","));
    }
  }
  function ensureFrameVisibleInEventFilter(targetIdx) {
    if (targetIdx < 0 || targetIdx >= frames.length) return false;
    var f = frames[targetIdx];
    if (!f || frameMatchesEventFilter(f)) return false;
    var tk = frameEventFilterKey(f);
    if (!tk) return false;
    if (eventFilterMode === "exclude") {
      var nextEx = excludedEventFilters.filter(function (k) { return k !== tk; });
      setEventFilterState(nextEx.length ? "exclude" : "all", nextEx);
      return true;
    }
    if (eventFilterMode === "include") {
      setEventFilterState("include", eventFilters.concat([tk]));
      return true;
    }
    return false;
  }
  function syncEventFilterParam(sp) {
    sp.delete("event");
    if (isDefaultEventFilterState()) return;
    if (eventFilterMode === "exclude") {
      if (excludedEventFilters.length) {
        sp.set("event", excludedEventFilters.map(function (k) { return "-" + k; }).join(","));
      }
    } else if (eventFilters.length) {
      sp.set("event", eventFilters.join(","));
    }
  }
  function stripReplayFilterParams(sp, keepEventID) {
    if (!sp) return false;
    var changed = false;
    ["screenshots", "interaction", "errors", "has_errors", "with_errors"].forEach(function (k) {
      if (sp.has(k)) {
        sp.delete(k);
        changed = true;
      }
    });
    if (keepEventID) {
      var parsed = extractQueryEventParams(sp);
      if (parsed.filterValues.length) {
        sp.delete("event");
        if (parsed.eventID && !sp.get("event_id")) {
          sp.set("event", parsed.eventID);
        }
        changed = true;
      }
    } else {
      if (sp.has("event")) {
        sp.delete("event");
        changed = true;
      }
      if (sp.has("event_id")) {
        sp.delete("event_id");
        changed = true;
      }
      if (sp.has("focus")) {
        sp.delete("focus");
        changed = true;
      }
    }
    return changed;
  }
  var textQuery = "";
  var stepPinnedInURL = false;
  var hadExplicitStepQueryParam = false;
  var pendingTargetEventID = "";
  var hasExplicitEventTarget = false;
  var pendingFocusQuestion = false;
  var lastOpeningFocusScroll = false;
  var lastOpeningFocusMode = "";
  var jumpHighlightTimer = null;
  var jumpHighlightEl = null;
  try {
    var initParams = new URLSearchParams(location.search);
    if (initParams.has("step")) {
      stepPinnedInURL = true;
      hadExplicitStepQueryParam = true;
    }
    var rawView = normalizeViewMode(initParams.get("view"));
    if (rawView) viewMode = rawView;
    var initFocusMode = trimStr(initParams.get("focus") || "").toLowerCase();
    var parsedInitEv = extractQueryEventParams(initParams);
    if (parsedInitEv.eventID) {
      hasExplicitEventTarget = true;
      pendingTargetEventID = parsedInitEv.eventID;
    }
    if (initFocusMode === "question") {
      hasExplicitEventTarget = true;
      pendingFocusQuestion = true;
    }
    var hasDirectStepTarget = initParams.has("step") || initParams.has("index") || initParams.has("frame") || !!parsedInitEv.eventID || initFocusMode === "question";
    if (hasDirectStepTarget) {
      if (stripReplayFilterParams(initParams, true)) {
        var cleanInitQS = initParams.toString();
        history.replaceState(null, "", location.pathname + (cleanInitQS ? ("?" + cleanInitQS) : "") + (location.hash || ""));
      }
    } else {
      if (initParams.get("screenshots") === "1") {
        screenshotsOnly = true;
      }
      if (initParams.get("interaction") === "1") {
        interactionOnly = true;
      }
      if (initParams.get("errors") === "1" || initParams.get("has_errors") === "1" || initParams.get("with_errors") === "1") {
        errorsOnly = true;
        screenshotsOnly = false;
      }
      if (parsedInitEv.filterValues.length) {
        var parsedInit = parseEventFilterSpec(parsedInitEv.filterValues);
        setEventFilterState(parsedInit.mode, parsedInit.keys);
      }
    }
    if (parsedInitEv.eventID) {
      var initEvIdx = findFrameIndexByEventID(parsedInitEv.eventID);
      if (initEvIdx >= 0) {
        pendingTargetEventID = "";
        pendingFocusQuestion = false;
      }
    } else if (pendingFocusQuestion) {
      var initQIdx = findWaitingQuestionFrameIndex();
      if (initQIdx >= 0) {
        if (!parsedInitEv.filterValues.length) {
          ensureFrameVisibleInEventFilter(initQIdx);
        }
        pendingFocusQuestion = false;
      }
    }
    textQuery = initParams.get("q") || "";
  } catch (e) {}
  var promptAnn = (doc.prompt_annotations && typeof doc.prompt_annotations === "object") ? {
    seq: doc.prompt_annotations.seq || 0,
    strokes: (doc.prompt_annotations.strokes || []).slice(),
    notes: (doc.prompt_annotations.notes || []).slice(),
    comment: doc.prompt_annotations.comment || "",
    version: doc.prompt_annotations.version || 0
  } : {seq: 0, strokes: [], notes: [], comment: "", version: 0};
  var activeTerms = [];
  var matchedFrames = {};
  var searchHits = [];
  var searchPos = -1;
  var searchFocusTarget = null;
  var playing = false;
  var timer = null;
  var playTickToken = 0;
  var showToken = 0;
  var inflightByUrl = Object.create(null);
  var previewDecodedByUrl = Object.create(null);
  var previewSettledByUrl = Object.create(null);
  var fullDecodedByUrl = Object.create(null);
  var fullKeepAlive = [];
  var stageUpgradeTimer = null;
  var stageFullProbe = null;
  var STAGE_FULL_DWELL_MS = 450;
  var INLINE_FULL_DWELL_MS = 650;
  function rememberFullDecoded(url, probe) {
    if (!url) return;
    fullDecodedByUrl[url] = true;
    if (probe) {
      fullKeepAlive.push(probe);
      if (fullKeepAlive.length > 32) fullKeepAlive.shift();
    }
  }
  var imageCount = 0;
  frames.forEach(function (f) { if (f.kind === "frame" && f.image_url) imageCount++; });
  var bufferN = 8;
  var tool = "select";
  var color = "#ff2a2a";
  var drawing = null;
  var strokes = [];
  var pins = [];
  var selected = null;
  var drag = null;
  var pinAt = null;
  var img = document.getElementById("frame");
  var term = document.getElementById("command");
  var traceBox = document.getElementById("tracecard");
  var stageEmptyShotsEl = document.getElementById("stageemptyshots");
  var ink = document.getElementById("ink");
  var ctx = ink.getContext("2d");
  var playBtn = document.getElementById("play");
  var goLiveBtn = document.getElementById("golive");
  var scrub = document.getElementById("scrub");
  var agentNoteCard = document.getElementById("agent-note-card");
  var agentNoteBadge = document.getElementById("agent-note-badge");
  var agentNoteTextEl = document.getElementById("agent-note-text");
  var agentNoteHintEl = document.getElementById("agent-note-hint");
  var agentNoteEmptyEl = document.getElementById("agent-note-empty");
  var lastRenderedAgentNote = "";
  var link = document.getElementById("steplink");
  var viewBarEl = document.getElementById("viewbar");
  var modeSegEl = document.getElementById("modeseg");
  var screenshotsToggleBtns = Array.prototype.slice.call(document.querySelectorAll('[data-step-filter="screenshots"]'));
  var interactionToggleBtns = Array.prototype.slice.call(document.querySelectorAll('[data-step-filter="interaction"]'));
  var errorsToggleBtns = Array.prototype.slice.call(document.querySelectorAll('[data-step-filter="errors"]'));
  var viewFilterBars = Array.prototype.slice.call(document.querySelectorAll(".view-filter-bar"));
  var viewFilterSeps = Array.prototype.slice.call(document.querySelectorAll("[data-filter-sep]"));
  var contextKindsEl = document.getElementById("contextkinds");
  var textKindsEl = document.getElementById("textkinds");
  var textMetaEl = document.getElementById("textmeta");
  var stepSearchInput = document.getElementById("stepsearch");
  var searchCountEl = document.getElementById("searchcount");
  var searchPrevBtn = document.getElementById("searchprev");
  var searchNextBtn = document.getElementById("searchnext");
  var searchClearBtn = document.getElementById("searchclear");
  var transportEl = document.querySelector(".transport");
  var toolsEl = document.querySelector(".tools");
  var textViewEl = document.getElementById("textview");
  var contextViewEl = document.getElementById("contextview");
  var contextScrollEl = document.getElementById("contextscroll");
  var contextCanvasEl = document.getElementById("contextcanvas");
  var contextListEl = document.getElementById("contextlist");
  var contextMetaEl = document.getElementById("contextmeta");
  var ctxZoomFitBtn = document.getElementById("ctx-zoom-fit");
  var ctxZoom1xBtn = document.getElementById("ctx-zoom-1x");
  var ctxCollapseAllBtn = document.getElementById("ctx-collapse-all");
  var textCollapseAllBtn = document.getElementById("text-collapse-all");
  var collapsedCtxEvents = Object.create(null);
  var collapsedTextEvents = Object.create(null);
  var collapsedCtxSections = Object.create(null);
  var closedArtifactKeys = Object.create(null);
  var previewViewEl = document.getElementById("previewview");
  var previewListEl = document.getElementById("previewlist");
  var previewMetaEl = document.getElementById("previewmeta");
  var modeTextBtn = document.getElementById("mode-text");
  var modeContextBtn = document.getElementById("mode-context");
  var modePreviewBtn = document.getElementById("mode-preview");
  var modeSummaryEl = document.getElementById("modesummary");
  var copyTranscriptBtn = document.getElementById("copytranscript");
  var rawMdLink = document.getElementById("rawmd");
  var deleteBtn = document.getElementById("delete");
  var topbarShareBtn = document.getElementById("share-btn");
  var promptCopyBtn = document.getElementById("prompt-copy-url");
  var promptShareBtn = document.getElementById("prompt-share-btn");
  var transportCopyBtn = document.getElementById("transport-copy-step");
  var transportShareBtn = document.getElementById("transport-share-step");
  var transportFlagBtn = document.getElementById("transport-flag-step");
  var inspectorCopyBtn = document.getElementById("inspector-copy-step");
  var inspectorShareBtn = document.getElementById("inspector-share-step");
  var inspectorFlagBtn = document.getElementById("inspector-flag-step");
  var viewerSharePop = null;
  var viewerShareAnchor = null;
  var viewerShareState = {scope: "step", stepIndex: null};
  var canFlagWatchtower = Boolean(trimStr(doc.viewer || "")) && !isPublicDemoRun;
  var flaggedStepKeys = Object.create(null);
  var wtFlagPop = null;
  var wtFlagAnchor = null;
  var wtFlagStepIdx = 0;
  var wtGateVoteInFlight = Object.create(null);
  var wtGateVoteNotice = Object.create(null);
  var wtGateUpvotedAlerts = Object.create(null);

  function resolveViewerSessionID() {
    if (doc.session_id) return String(doc.session_id);
    if (doc.session && doc.session.length > 1 && doc.run_id) return "run:" + String(doc.run_id);
    return "";
  }
  function viewerRunTitle() {
    var t = trimStr(doc.run_name || "");
    if (!t && doc.prompt) t = firstStepLine({prompt: doc.prompt});
    return t || ("Run " + (doc.share_id || doc.run_id || ""));
  }
  function buildViewerShareURL(opts) {
    var o = opts || {};
    var scope = o.scope || "step";
    if (scope === "session") {
      var sid = resolveViewerSessionID();
      if (!sid) return location.origin + "/s/" + doc.share_id;
      return location.origin + "/app/sessions/" + encodeURIComponent(sid);
    }
    if (scope === "run" || !frames.length) {
      return location.origin + "/s/" + doc.share_id;
    }
    var targetStepIdx = (typeof o.stepIndex === "number" && o.stepIndex >= 0) ? o.stepIndex : index;
    var stepNum = Math.min(frames.length, Math.max(1, targetStepIdx + 1));
    var sp = new URLSearchParams(o.preserveQuery ? location.search : "");
    sp.delete("index");
    sp.delete("frame");
    stripReplayFilterParams(sp, false);
    sp.set("step", String(stepNum));
    var qs = sp.toString();
    return location.origin + "/s/" + doc.share_id + (qs ? ("?" + qs) : "");
  }
  function buildViewerShareMarkdown(opts) {
    var o = opts || {};
    var scope = o.scope || "step";
    var url = buildViewerShareURL(o);
    if (scope === "session") {
      var sTitle = trimStr(doc.session_title || resolveViewerSessionID() || "Session");
      return "[" + sTitle.replace(/[\[\]]/g, "") + "](" + url + ")";
    }
    var rTitle = viewerRunTitle().replace(/[\[\]]/g, "");
    if (scope === "step" && frames.length) {
      var sIdx = (typeof o.stepIndex === "number" && o.stepIndex >= 0) ? o.stepIndex : index;
      var stepNum = Math.min(frames.length, Math.max(1, sIdx + 1));
      return "[Step #" + stepNum + " \u00b7 " + rTitle + "](" + url + ")";
    }
    return "[" + rTitle + "](" + url + ")";
  }
  function writeClipboardText(txt) {
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      return navigator.clipboard.writeText(txt).catch(function () {
        fallbackExecCopy(txt);
      });
    }
    fallbackExecCopy(txt);
    return Promise.resolve();
  }
  function fallbackExecCopy(txt) {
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
  function flashCopyButton(btn, restoreLabel) {
    if (!btn) return;
    var baseLabel = restoreLabel || btn.getAttribute("data-copy-orig") || btn.textContent || "Copy URL";
    if (!btn.getAttribute("data-copy-orig")) btn.setAttribute("data-copy-orig", baseLabel);
    btn.textContent = "Copied!";
    btn.classList.add("is-copied");
    clearTimeout(btn.__stepCopyTimer);
    btn.__stepCopyTimer = setTimeout(function () {
      btn.textContent = btn.getAttribute("data-copy-orig") || baseLabel;
      btn.classList.remove("is-copied");
    }, 1400);
  }
  function copyViewerTarget(btn, opts, restoreLabel) {
    var o = opts || {};
    if ((o.scope || "step") === "step" && frames.length) {
      var targetIdx = (typeof o.stepIndex === "number" && o.stepIndex >= 0) ? o.stepIndex : index;
      if (targetIdx !== index) {
        pause();
        show(targetIdx, {keepContextScroll: true, keepTextScroll: true});
      } else {
        syncSelectedStepInURL(true);
      }
    }
    var url = buildViewerShareURL(o);
    writeClipboardText(url);
    flashCopyButton(btn, restoreLabel);
    return url;
  }
  function syncTopbarSteplink() {
    if (!link) return;
    var qs = location.search || "";
    link.value = location.origin + "/s/" + doc.share_id + qs;
    var stepLabelSuffix = frames.length ? ("step #" + (index + 1)) : "run";
    if (transportCopyBtn) transportCopyBtn.title = frames.length ? ("Copy URL to " + stepLabelSuffix + " (?step=" + (index + 1) + ")") : "Copy run URL";
    if (inspectorCopyBtn) inspectorCopyBtn.title = frames.length ? ("Copy URL to " + stepLabelSuffix + " (?step=" + (index + 1) + ")") : "Copy run URL";
    if (typeof syncActiveFlagButtons === "function") syncActiveFlagButtons();
    if (typeof refreshViewerSharePopContent === "function") refreshViewerSharePopContent();
  }
  function replaceViewerSearch(sp) {
    try {
      var qs = sp.toString();
      var nextRel = location.pathname + (qs ? ("?" + qs) : "") + (location.hash || "");
      if ((location.pathname + location.search + location.hash) !== nextRel) {
        history.replaceState(history.state, "", nextRel);
      }
    } catch (e) {}
    syncTopbarSteplink();
  }
  function syncSelectedStepInURL(forcePin) {
    if (forcePin && frames.length) {
      stepPinnedInURL = true;
    }
    if (!stepPinnedInURL || !frames.length) {
      syncTopbarSteplink();
      return;
    }
    try {
      var sp = new URLSearchParams(location.search);
      sp.delete("index");
      sp.delete("frame");
      stripEventIDFromQueryParams(sp);
      sp.set("step", String(Math.min(frames.length, Math.max(1, index + 1))));
      replaceViewerSearch(sp);
    } catch (e) {
      syncTopbarSteplink();
    }
  }
  syncTopbarSteplink();
  scrub.max = Math.max(0, frames.length - 1);
  var markers = document.getElementById("markers");
  var markerTip = document.getElementById("markertip");
  var markerBars = [];
  var pinnedTipIndex = -1;
  var hoverTipIndex = -1;
  if (markers && frames.length > 24) {
    markers.classList.add("markers-dense");
  }
  var markerMetaMap = {
    "click": {label: "Click", color: "#f87171", meaning: "Red — Mouse click captured on screen."},
    "key": {label: "Keypress", color: "#93c5fd", meaning: "Blue — Keypress captured."},
    "timer": {label: "Timer frame", color: "#ffb086", meaning: "Orange — Periodic timer screenshot."},
    "artifact": {label: "Artifact", color: "#f472b6", meaning: "Pink — Rendered document or artifact."},
    "command": {label: "Shell command", color: "#34d399", meaning: "Green — Terminal command execution."},
    "ev-user_prompt": {label: "User prompt", color: "#34d399", meaning: "Green — User prompt submitted to the agent."},
    "ev-thought": {label: "Thought", color: "#a78bfa", meaning: "Purple — Agent reasoning or thought."},
    "ev-security_gate": {label: "Security gate", color: "#ef4444", meaning: "Red — Watchtower security gate (ASK / DENY)."},
    "ev-tool_call": {label: "Tool call", color: "#fbbf24", meaning: "Amber — Agent tool invocation."},
    "ev-tool_result": {label: "Tool result", color: "#38bdf8", meaning: "Sky blue — Output returned from a tool call."},
    "ev-assistant_response": {label: "Response", color: "#6ee7b7", meaning: "Mint — Assistant response to the user."},
    "ev-subagent": {label: "Subagent", color: "#cbd5e1", meaning: "Silver — Subagent lifecycle or delegation event."},
    "ev-session": {label: "Session", color: "#64748b", meaning: "Slate — Session metadata or lifecycle event."}
  };
  function markerClassFor(f) {
    if (f.kind === "telemetry") return "ev-" + (f.event_kind || "session");
    if (f.kind === "command") return "command";
    if (f.artifact) return "artifact";
    return f.trigger || "timer";
  }
  function frameCommentInfo(f) {
    var ann = (f && f.annotations) || {};
    var pinNotes = (ann.notes || []).filter(function (n) { return n && trimStr(n.text); });
    var pinCount = (ann.notes || []).length;
    var strokeCount = (ann.strokes || []).length;
    var note = trimStr(ann.comment || "");
    var total = pinCount + strokeCount + (note ? 1 : 0);
    var preview = "";
    if (note) preview = note;
    else if (pinNotes.length) preview = pinNotes[0].text;
    else if (strokeCount > 0 && ann.strokes[0] && ann.strokes[0].text) preview = ann.strokes[0].text;
    else if (f && f.description) preview = f.description;
    return {total: total, pinCount: pinCount, strokeCount: strokeCount, hasNote: !!note, preview: preview};
  }
  function frameContextText(f) {
    if (!f) return "";
    if (f.kind === "command") return "$ " + (f.command || "");
    if (f.kind === "telemetry") return [f.tool_name, f.harness, f.text].filter(Boolean).join(" · ");
    if (f.artifact) return f.artifact.name || f.window_title || "artifact";
    return [f.app, f.window_title, (f.trigger === "click" && (f.x || f.y)) ? ("(" + f.x + ", " + f.y + ")") : ""].filter(Boolean).join(" · ");
  }
  function refreshMarkerComments(i) {
    var bar = markerBars[i];
    var f = frames[i];
    if (!bar || !f) return;
    var info = frameCommentInfo(f);
    var badge = bar._cmt;
    bar.classList.toggle("has-comments", info.total > 0);
    if (badge) {
      var badgeText = info.total > 9 ? "9+" : String(info.total);
      if (badge.hidden !== (info.total === 0)) badge.hidden = info.total === 0;
      if (badge.textContent !== badgeText) badge.textContent = badgeText;
    }
    if (pinnedTipIndex === i || hoverTipIndex === i) {
      renderMarkerTip(i, pinnedTipIndex === i);
    }
  }
  function syncMarkerCurrent() {
    markerBars.forEach(function (bar, i) {
      bar.classList.toggle("is-current", i === index && momentMatchesPlayerFilter(i));
    });
  }
  function renderMarkerTip(i, isPinned) {
    if (!markerTip || !markers || i < 0 || i >= frames.length) return;
    var f = frames[i];
    var cls = markerClassFor(f);
    var meta = markerMetaMap[cls] || {label: cls, color: "#64748b", meaning: "Timeline event."};
    var info = frameCommentInfo(f);
    var rel = relativeOffset(f.ts);
    var ctxTxt = frameContextText(f);
    markerTip.textContent = "";

    var head = document.createElement("div");
    head.className = "marker-tip-head";
    var sw = document.createElement("span");
    sw.className = "marker-tip-swatch";
    sw.style.background = meta.color;
    var ttl = document.createElement("span");
    ttl.className = "marker-tip-title";
    ttl.textContent = meta.label + " #" + (f.seq || (i + 1));
    var mEl = document.createElement("span");
    mEl.className = "marker-tip-meta";
    mEl.textContent = (i + 1) + "/" + frames.length + (rel ? (" · " + rel) : "");
    head.appendChild(sw);
    head.appendChild(ttl);
    head.appendChild(mEl);
    markerTip.appendChild(head);

    var mean = document.createElement("div");
    mean.className = "marker-tip-meaning";
    mean.textContent = meta.meaning;
    markerTip.appendChild(mean);

    if (ctxTxt) {
      var ctxEl = document.createElement("div");
      ctxEl.className = "marker-tip-context";
      ctxEl.textContent = ctxTxt;
      markerTip.appendChild(ctxEl);
    }

    var cmtBox = document.createElement("div");
    cmtBox.className = "marker-tip-comments" + (info.total > 0 ? " has-comments" : "");
    var cParts = [];
    if (info.pinCount > 0) cParts.push(info.pinCount === 1 ? "1 pin comment" : (info.pinCount + " pin comments"));
    if (info.hasNote) cParts.push("1 frame note");
    var cSummary = cParts.length ? cParts.join(" · ") : "No comments on this frame";
    if (info.preview) {
      var snip = info.preview.length > 90 ? (info.preview.slice(0, 87) + "...") : info.preview;
      cSummary += " — \"" + snip + "\"";
    }
    cmtBox.textContent = cSummary;
    markerTip.appendChild(cmtBox);

    var foot = document.createElement("div");
    foot.className = "marker-tip-foot";
    foot.textContent = isPinned ? "Pinned · Click bar again or outside to close" : "Click bar to jump & pin explanation";
    markerTip.appendChild(foot);

    var pct = frames.length < 2 ? 0 : (i / (frames.length - 1)) * 100;
    markerTip.hidden = false;
    var col = markerTip.parentElement;
    if (col) {
      var colRect = col.getBoundingClientRect();
      var vw = document.documentElement.clientWidth || window.innerWidth || 360;
      var colW = col.clientWidth || 320;
      var tipW = markerTip.offsetWidth || 280;
      var center = (pct / 100) * colW;
      var minLeft = Math.min(0, 8 - colRect.left);
      var maxLeft = Math.max(minLeft, Math.min(colW - tipW, vw - 8 - colRect.left - tipW));
      var left = Math.max(minLeft, Math.min(maxLeft, center - tipW / 2));
      markerTip.style.left = Math.round(left) + "px";
    }
    markerBars.forEach(function (b, idx) { b.classList.toggle("is-explained", idx === i); });
  }
  function hideMarkerTip(force) {
    if (force) pinnedTipIndex = -1;
    if (pinnedTipIndex >= 0) {
      renderMarkerTip(pinnedTipIndex, true);
      return;
    }
    hoverTipIndex = -1;
    if (markerTip) markerTip.hidden = true;
    markerBars.forEach(function (b) { b.classList.remove("is-explained"); });
  }
  // rebuildMarkers keeps the bars that are already on the timeline. A live run
  // calls it on every update, and a long run has hundreds of bars.
  function rebuildMarkers() {
    if (!markers) return;
    markers.classList.toggle("markers-dense", frames.length > 24);
    while (markerBars.length > frames.length) markers.removeChild(markerBars.pop());
    frames.forEach(function (f, i) {
      var cls = markerClassFor(f);
      var meta = markerMetaMap[cls] || {label: cls};
      var bar = markerBars[i] || addMarkerBar(i);
      if (bar._cls !== cls) {
        if (bar._cls) bar.classList.remove(bar._cls);
        bar.classList.add(cls);
        bar._cls = cls;
      }
      var leftPct = frames.length < 2 ? 0 : (i / (frames.length - 1)) * 100;
      // On a long timeline a tenth of a percent is about a pixel, and rounding
      // to it leaves most bars where they are when a moment is appended.
      var left = (frames.length > 100 ? Math.round(leftPct * 10) / 10 : leftPct) + "%";
      if (bar._left !== left) {
        bar.style.left = left;
        bar._left = left;
      }
      var label = meta.label + " " + (i + 1) + " of " + frames.length;
      if (bar._label !== label) {
        bar.setAttribute("aria-label", label);
        bar._label = label;
      }
      bar.classList.toggle("is-filtered-out", !momentMatchesStageFilter(i));
      refreshMarkerComments(i);
    });
    syncMarkerCurrent();
  }
  function addMarkerBar(i) {
    var bar = document.createElement("button");
    bar.type = "button";
    bar.className = "marker-bar";
    var cmt = document.createElement("span");
    cmt.className = "marker-cmt";
    cmt.hidden = true;
    var pill = document.createElement("span");
    pill.className = "marker-pill";
    bar.appendChild(cmt);
    bar.appendChild(pill);
    bar._cmt = cmt;
    bar.addEventListener("mouseenter", function () {
      hoverTipIndex = i;
      if (pinnedTipIndex < 0) renderMarkerTip(i, false);
    });
    bar.addEventListener("focus", function () {
      hoverTipIndex = i;
      if (pinnedTipIndex < 0) renderMarkerTip(i, false);
    });
    bar.addEventListener("mouseleave", function () {
      if (hoverTipIndex === i) hoverTipIndex = -1;
      if (pinnedTipIndex < 0) hideMarkerTip(false);
    });
    bar.addEventListener("blur", function () {
      if (hoverTipIndex === i) hoverTipIndex = -1;
      if (pinnedTipIndex < 0) hideMarkerTip(false);
    });
    bar.addEventListener("click", function (ev) {
      ev.stopPropagation();
      pause();
      if (pinnedTipIndex === i && index === i) {
        hideMarkerTip(true);
        return;
      }
      show(i);
      pinnedTipIndex = i;
      renderMarkerTip(i, true);
    });
    markers.appendChild(bar);
    markerBars.push(bar);
    return bar;
  }
  if (markers) {
    rebuildMarkers();
    listenGlobal(document, "click", function (ev) {
      if (pinnedTipIndex < 0) return;
      if (markerTip && markerTip.contains(ev.target)) return;
      if (markers && markers.contains(ev.target)) return;
      hideMarkerTip(true);
    });
  }
  var SEARCH_FIELD_ALIASES = {
    prompt: "prompt", prompts: "prompt",
    response: "response", responses: "response", reply: "response", assistant: "response",
    thought: "thought", thoughts: "thought", thinking: "thought",
    tool: "tool", tools: "tool",
    args: "args", arg: "args",
    result: "result", output: "result",
    cmd: "cmd", command: "cmd", commands: "cmd", shell: "cmd",
    cwd: "cwd", dir: "cwd",
    url: "url", window: "window", app: "app",
    note: "note", notes: "note", desc: "note",
    title: "title", name: "title",
    session: "session", conv: "conv", conversation: "conv",
    repo: "repo", branch: "branch",
    host: "host", hostname: "host",
    author: "author", owner: "author", user: "author", from: "author",
    harness: "harness", model: "model", agent: "agent",
    "case": "case", "in": "in", has: "has", is: "is", status: "is"
  };
  function isWordChar(ch) {
    return !!ch && /[A-Za-z0-9\u00C0-\u024F\u0400-\u04FF]/.test(ch);
  }
  function normalizeInScopeJS(raw) {
    var v = String(raw || "").trim().toLowerCase();
    if (v === "prompt" || v === "prompts") return "prompts";
    if (v === "response" || v === "responses" || v === "reply" || v === "replies" || v === "assistant") return "responses";
    if (v === "thought" || v === "thoughts" || v === "thinking") return "thoughts";
    if (v === "tool" || v === "tools") return "tools";
    if (v === "cmd" || v === "cmds" || v === "command" || v === "commands" || v === "shell") return "commands";
    if (v === "frame" || v === "frames" || v === "screenshot" || v === "screenshots" || v === "screen") return "frames";
    return "";
  }
  function tokenizeSearchQueryJS(raw) {
    var s = String(raw || "");
    var n = s.length, i = 0, openParens = 0, toks = [];
    function readQuoted() {
      i++;
      var out = "";
      while (i < n) {
        var c = s.charAt(i);
        if (c === "\\" && i + 1 < n && (s.charAt(i + 1) === '"' || s.charAt(i + 1) === "\\")) {
          out += s.charAt(i + 1);
          i += 2;
          continue;
        }
        if (c === '"') { i++; break; }
        out += c;
        i++;
      }
      return out;
    }
    function readWord() {
      var start = i, localP = 0;
      while (i < n) {
        var c = s.charAt(i);
        if (/\s/.test(c)) break;
        if (c === "(") { localP++; i++; continue; }
        if (c === ")") {
          if (localP > 0) { localP--; i++; continue; }
          if (openParens > 0) break;
        }
        i++;
      }
      return s.slice(start, i);
    }
    while (i < n) {
      while (i < n && /\s/.test(s.charAt(i))) i++;
      if (i >= n) break;
      var ch = s.charAt(i);
      if (ch === "(") { openParens++; toks.push({kind: "lparen"}); i++; continue; }
      if (ch === ")") { if (openParens > 0) { openParens--; toks.push({kind: "rparen"}); } i++; continue; }
      if (ch === '"') { toks.push({kind: "quoted", val: readQuoted()}); continue; }
      if (ch === "-" && i + 1 < n && !/\s/.test(s.charAt(i + 1)) && s.charAt(i + 1) !== "-") {
        toks.push({kind: "minus"});
        i++;
        continue;
      }
      if (/[A-Za-z]/.test(ch)) {
        var j = i;
        while (j < n && /[A-Za-z]/.test(s.charAt(j))) j++;
        if (j < n && s.charAt(j) === ":") {
          var canon = SEARCH_FIELD_ALIASES[s.slice(i, j).toLowerCase()];
          if (canon && j + 1 < n && !/\s/.test(s.charAt(j + 1))) {
            if (s.charAt(j + 1) === '"') {
              i = j + 1;
              toks.push({kind: "field_quoted", field: canon, val: readQuoted()});
              continue;
            }
            if (s.charAt(j + 1) === "(") {
              i = j + 2;
              openParens++;
              toks.push({kind: "field_group", field: canon});
              continue;
            }
            i = j + 1;
            toks.push({kind: "field_word", field: canon, val: readWord()});
            continue;
          }
        }
      }
      var w = readWord();
      if (w === "AND") toks.push({kind: "and"});
      else if (w === "OR") toks.push({kind: "or"});
      else if (w === "NOT") toks.push({kind: "not"});
      else toks.push({kind: "word", val: w});
    }
    return toks;
  }
  function parseSearchQueryJS(raw) {
    var cleaned = trimStr(raw);
    if (!cleaned) return null;
    var toks = tokenizeSearchQueryJS(cleaned);
    var pos = 0, termCount = 0, scope = "", depth = 0, forcedFlds = [];
    function curField() { return forcedFlds.length ? forcedFlds[forcedFlds.length - 1] : ""; }
    function peek() { return pos < toks.length ? toks[pos] : null; }
    function next() { return pos < toks.length ? toks[pos++] : null; }
    function makeTerm(field, val, quoted) {
      if (termCount >= 16) return null;
      if (field === "case") {
        if (!trimStr(val)) return null;
        termCount++;
        return {kind: "term", term: {field: "", value: val, exact: true, caseSensitive: true, wildcard: false}};
      }
      if (field === "in") {
        var sc = normalizeInScopeJS(val);
        if (!sc) return null;
        termCount++;
        return {kind: "term", term: {field: "in", value: sc, exact: true, caseSensitive: false, wildcard: false}};
      }
      if (field === "has" || field === "is") {
        var lv = trimStr(val).toLowerCase();
        if (!lv) return null;
        termCount++;
        return {kind: "term", term: {field: field, value: lv, exact: true, caseSensitive: false, wildcard: false}};
      }
      if (quoted) {
        if (!val) return null;
        termCount++;
        return {kind: "term", term: {field: field, value: val, exact: true, caseSensitive: false, wildcard: false}};
      }
      val = trimStr(val);
      if (!val) return null;
      if (val.indexOf("*") >= 0) {
        var tr = val.replace(/\*+$/, "");
        if (!tr) return null;
        if (tr.indexOf("*") < 0) {
          termCount++;
          return {kind: "term", term: {field: field, value: tr, exact: false, caseSensitive: false, wildcard: false}};
        }
        termCount++;
        return {kind: "term", term: {field: field, value: val, exact: false, caseSensitive: false, wildcard: true}};
      }
      termCount++;
      return {kind: "term", term: {field: field, value: val, exact: false, caseSensitive: false, wildcard: false}};
    }
    function parseOr() {
      var left = parseAnd();
      while (peek() && peek().kind === "or") {
        next();
        var right = parseAnd();
        if (!left) left = right;
        else if (right) left = {kind: "or", left: left, right: right};
      }
      return left;
    }
    function parseAnd() {
      var left = null;
      while (peek() && peek().kind !== "or" && peek().kind !== "rparen") {
        if (peek().kind === "and") { next(); continue; }
        var right = parseUnary();
        if (!right) continue;
        left = left ? {kind: "and", left: left, right: right} : right;
      }
      return left;
    }
    function parseUnary() {
      var t = peek();
      if (!t) return null;
      if (t.kind === "minus" || t.kind === "not") {
        next();
        var inner = parseUnary();
        return inner ? {kind: "not", left: inner} : null;
      }
      return parsePrimary();
    }
    function parsePrimary() {
      var t = next();
      if (!t) return null;
      if (t.kind === "lparen") {
        if (depth >= 8) return parseOr();
        depth++;
        var inner = parseOr();
        depth--;
        if (peek() && peek().kind === "rparen") next();
        return inner;
      }
      if (t.kind === "field_group") {
        if (depth >= 8) return null;
        depth++;
        forcedFlds.push(t.field);
        var fg = parseOr();
        forcedFlds.pop();
        depth--;
        if (peek() && peek().kind === "rparen") next();
        return fg;
      }
      if (t.kind === "quoted") return makeTerm(curField(), t.val, true);
      if (t.kind === "field_quoted") return makeTerm(t.field, t.val, true);
      if (t.kind === "field_word") {
        if (t.field === "in" && forcedFlds.length === 0 && depth === 0) {
          var sc = normalizeInScopeJS(t.val);
          if (sc) { scope = sc; return null; }
        }
        return makeTerm(t.field, t.val, false);
      }
      if (t.kind === "word") return makeTerm(curField(), t.val, false);
      return null;
    }
    var root = parseOr();
    while (pos < toks.length) {
      if (peek() && peek().kind === "rparen") { next(); continue; }
      var extra = parseOr();
      if (!extra) { next(); continue; }
      root = root ? {kind: "and", left: root, right: extra} : extra;
    }
    if (!root && scope) {
      root = {kind: "term", term: {field: "in", value: scope, exact: true, caseSensitive: false, wildcard: false}};
    }
    if (!root) {
      root = {kind: "term", term: {field: "", value: cleaned, exact: true, caseSensitive: false, wildcard: false}};
    }
    var needles = [];
    var seen = {};
    function collect(node, neg) {
      if (!node) return;
      if (node.kind === "not") { collect(node.left, !neg); return; }
      if (node.kind === "and" || node.kind === "or") { collect(node.left, neg); collect(node.right, neg); return; }
      if (node.kind === "term" && !neg) {
        var tm = node.term;
        if (!tm.value || tm.field === "has" || tm.field === "is" || tm.field === "in") return;
        var k = (tm.caseSensitive ? tm.value : tm.value.toLowerCase()) + "|" + (tm.exact ? "E" : "") + (tm.wildcard ? "W" : "") + (tm.caseSensitive ? "C" : "");
        if (!seen[k]) { seen[k] = true; needles.push(tm); }
      }
    }
    collect(root, false);
    if (!needles.length) {
      needles.push({value: "", noHighlight: true});
    }
    needles._ast = root;
    needles._scope = scope;
    needles._raw = cleaned;
    return needles;
  }
  function findNeedleSpansInText(raw, spec) {
    var s = String(raw == null ? "" : raw);
    if (!s || !spec || spec.noHighlight) return [];
    if (typeof spec === "string") {
      spec = {value: spec, exact: false, caseSensitive: false, wildcard: false};
    }
    var val = String(spec.value || "");
    if (!val) return [];
    var spans = [];
    if (spec.exact) {
      var hay = spec.caseSensitive ? s : s.toLowerCase();
      var pat = spec.caseSensitive ? val : val.toLowerCase();
      var needL = isWordChar(pat.charAt(0));
      var needR = isWordChar(pat.charAt(pat.length - 1));
      var pos = 0;
      while (pos <= hay.length - pat.length) {
        var at = hay.indexOf(pat, pos);
        if (at < 0) break;
        var okL = !needL || at === 0 || !isWordChar(hay.charAt(at - 1));
        var okR = !needR || (at + pat.length >= hay.length) || !isWordChar(hay.charAt(at + pat.length));
        if (okL && okR) spans.push([at, at + pat.length]);
        pos = at + 1;
      }
      return spans;
    }
    if (spec.wildcard) {
      var lowW = s.toLowerCase();
      var parts = val.toLowerCase().split("*").filter(Boolean);
      if (!parts.length) return [];
      if (parts.length === 1) {
        var p0 = parts[0], pw = 0;
        while (pw <= lowW.length - p0.length) {
          var aw = lowW.indexOf(p0, pw);
          if (aw < 0) break;
          spans.push([aw, aw + p0.length]);
          pw = aw + 1;
        }
        return spans;
      }
      var reSrc = parts.map(function (pt) { return pt.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"); }).join("\\S*");
      try {
        var re = new RegExp(reSrc, "gi");
        var m;
        while ((m = re.exec(s)) !== null) {
          if (!m[0]) break;
          spans.push([m.index, m.index + m[0].length]);
        }
      } catch (e) {}
      if (spans.length) return spans;
      var cur = 0, fb = [];
      for (var pi = 0; pi < parts.length; pi++) {
        var idx = lowW.indexOf(parts[pi], cur);
        if (idx < 0) return [];
        fb.push([idx, idx + parts[pi].length]);
        cur = idx + parts[pi].length;
      }
      return fb;
    }
    var low = s.toLowerCase();
    var needle = val.toLowerCase();
    var p = 0;
    while (p <= low.length - needle.length) {
      var idx2 = low.indexOf(needle, p);
      if (idx2 < 0) break;
      spans.push([idx2, idx2 + needle.length]);
      p = idx2 + 1;
    }
    return spans;
  }
  function textMatchesTermSpecJS(hay, spec) {
    var s = String(hay == null ? "" : hay);
    if (!s || !spec || !spec.value) return false;
    return findNeedleSpansInText(s, spec).length > 0;
  }
  function evalSearchExprTextJS(node, hay, defaultScope) {
    if (!node) return true;
    if (node.kind === "and") return evalSearchExprTextJS(node.left, hay, defaultScope) && evalSearchExprTextJS(node.right, hay, defaultScope);
    if (node.kind === "or") return evalSearchExprTextJS(node.left, hay, defaultScope) || evalSearchExprTextJS(node.right, hay, defaultScope);
    if (node.kind === "not") return !evalSearchExprTextJS(node.left, hay, defaultScope);
    if (node.kind === "term") {
      var tm = node.term;
      if (tm.field === "has" || tm.field === "is" || tm.field === "in") return true;
      return textMatchesTermSpecJS(hay, tm);
    }
    return true;
  }
  function queryTerms(raw) {
    var parsed = parseSearchQueryJS(raw);
    return parsed || [];
  }
  function textMatchesTerms(hay, terms, ctxKind) {
    if (!terms || !terms.length) return true;
    if (terms._ast) {
      if (ctxKind) {
        return evalSearchExprContextJS(terms._ast, hay, ctxKind, terms._scope || "");
      }
      return evalSearchExprTextJS(terms._ast, hay, terms._scope || "");
    }
    var low = String(hay == null ? "" : hay).toLowerCase();
    for (var k = 0; k < terms.length; k++) {
      var item = terms[k];
      if (!item || item.noHighlight) continue;
      if (typeof item === "string") {
        if (low.indexOf(item) < 0) return false;
      } else if (!textMatchesTermSpecJS(hay, item)) {
        return false;
      }
    }
    return true;
  }
  function evalSearchExprContextJS(node, hay, ctxKind, defaultScope) {
    if (!node) return true;
    if (node.kind === "and") return evalSearchExprContextJS(node.left, hay, ctxKind, defaultScope) && evalSearchExprContextJS(node.right, hay, ctxKind, defaultScope);
    if (node.kind === "or") return evalSearchExprContextJS(node.left, hay, ctxKind, defaultScope) || evalSearchExprContextJS(node.right, hay, ctxKind, defaultScope);
    if (node.kind === "not") return !evalSearchExprContextJS(node.left, hay, ctxKind, defaultScope);
    if (node.kind === "term") {
      var tm = node.term;
      var fld = tm.field;
      if (fld === "has" || fld === "is") return false;
      if (fld === "in") return tm.value === "prompts" && ctxKind === "prompt";
      if (!fld && defaultScope) {
        if (defaultScope === "prompts" && ctxKind !== "prompt") return false;
        if (defaultScope !== "prompts") return false;
      }
      if (fld) {
        if (fld === "prompt" && ctxKind !== "prompt") return false;
        if (fld === "author" && ctxKind === "comment") return textMatchesTermSpecJS(hay, tm);
        if (fld !== "prompt") return false;
      }
      return textMatchesTermSpecJS(hay, tm);
    }
    return true;
  }
  function highlightSegments(raw, terms) {
    var s = String(raw == null ? "" : raw);
    if (!s || !terms || !terms.length) return [{text: s, mark: false}];
    var marks = new Array(s.length);
    for (var ti = 0; ti < terms.length; ti++) {
      var spec = terms[ti];
      if (!spec || spec.noHighlight) continue;
      var spans = findNeedleSpansInText(s, spec);
      for (var si = 0; si < spans.length; si++) {
        for (var m = spans[si][0]; m < spans[si][1] && m < s.length; m++) marks[m] = true;
      }
    }
    var segs = [];
    var i = 0;
    while (i < s.length) {
      var on = !!marks[i];
      var j = i + 1;
      while (j < s.length && (!!marks[j]) === on) j++;
      segs.push({text: s.slice(i, j), mark: on});
      i = j;
    }
    return segs;
  }
  function highlightHTML(raw, terms) {
    var s = String(raw == null ? "" : raw);
    if (!terms || !terms.length) return escapeText(s);
    return highlightSegments(s, terms).map(function (seg) {
      return seg.mark ? ("<mark>" + escapeText(seg.text) + "</mark>") : escapeText(seg.text);
    }).join("");
  }
  function setHighlightedText(el, raw, terms) {
    if (!el) return;
    var s = String(raw == null ? "" : raw);
    if (!terms || !terms.length) {
      el.textContent = s;
      return;
    }
    el.textContent = "";
    highlightSegments(s, terms).forEach(function (seg) {
      if (!seg.text) return;
      if (seg.mark) {
        var mk = document.createElement("mark");
        mk.textContent = seg.text;
        el.appendChild(mk);
      } else {
        el.appendChild(document.createTextNode(seg.text));
      }
    });
  }
  function gap(i) {
    // Consistent playback pacing with a comfortable buffer between frames.
    return 750;
  }
  function speed() { return Number(document.getElementById("speed").value) || 1; }
  function frameReady(i) {
    var f = frames[i];
    if (!f || f.kind !== "frame" || !f.image_url) return true;
    var pvUrl = framePreviewURL(f) || f.image_url;
    return !!(previewSettledByUrl[pvUrl] || fullDecodedByUrl[f.image_url]);
  }
  function bufferReady(from) {
    if (!imageCount || from < 0) return true;
    var need = 0;
    for (var j = from; j < frames.length && need < bufferN; j++) {
      if (!momentMatchesPlayerFilter(j)) continue;
      var frame = frames[j];
      if (!frame || frame.kind !== "frame" || !frame.image_url) continue;
      if (!frameReady(j)) return false;
      need++;
    }
    return true;
  }
  function firstPlayableIndex() {
    if (!frames.length) return -1;
    var isMulti = typeof multi === "boolean" && multi;
    if (isMulti && Array.isArray(path) && typeof routeIndexes === "function") {
      var plan = routeIndexes();
      for (var r = 0; r < plan.route.length; r++) {
        if (momentMatchesPlayerFilter(plan.route[r])) return plan.route[r];
      }
    }
    return hasActiveStageFilter() ? nearestAllowedMomentIndex(0) : 0;
  }
  function playStartIndex() {
    if (!frames.length) return 0;
    var firstIdx = firstPlayableIndex();
    if (firstIdx < 0) return -1;
    if (!momentMatchesPlayerFilter(index)) {
      var isMulti = typeof multi === "boolean" && multi;
      if (isMulti && Array.isArray(path) && typeof routeIndexes === "function") {
        var plan = routeIndexes();
        var at = plan.route.indexOf(index);
        if (at >= 0) {
          for (var r = at + 1; r < plan.route.length; r++) {
            if (momentMatchesPlayerFilter(plan.route[r])) return plan.route[r];
          }
        }
        return firstIdx;
      }
      var fwd = nextAllowedIndex(index, 1);
      return fwd >= 0 ? fwd : firstIdx;
    }
    if (stepAhead().end) return firstIdx;
    return index;
  }
  function isLiveTail() {
    if (doc.finalized || playing) return false;
    if (!frames.length) return true;
    if (hasActiveStageFilter() && !momentMatchesPlayerFilter(index)) return false;
    var lastAllowed = hasActiveStageFilter() ? nextAllowedIndex(frames.length, -1) : (frames.length - 1);
    if (lastAllowed < 0 || index < lastAllowed) return false;
    if (typeof multi !== "undefined" && multi && !stepAhead().end) return false;
    return true;
  }
  function clearPlayLiveState() {
    playBtn.classList.remove("is-live");
    playBtn.removeAttribute("data-live");
    playBtn.removeAttribute("title");
    if (typeof api !== "undefined" && api) api.live = false;
  }
  function isActiveViewAtBottom() {
    if (viewMode === "context") {
      if (!contextScrollEl || !contextViewEl || contextViewEl.hidden) return true;
      return (contextScrollEl.scrollHeight - contextScrollEl.clientHeight - contextScrollEl.scrollTop) <= 8;
    }
    if (viewMode === "raw") {
      var list = document.getElementById("textlist");
      if (!list || !textViewEl || textViewEl.hidden) return true;
      return (list.scrollHeight - list.clientHeight - list.scrollTop) <= 8;
    }
    return true;
  }
  var goLiveScrollRAF = 0;
  function scheduleSyncGoLiveButton() {
    if (!goLiveBtn || doc.finalized || goLiveScrollRAF) return;
    goLiveScrollRAF = requestAnimationFrame(function () {
      goLiveScrollRAF = 0;
      syncGoLiveButton();
    });
  }
  function syncGoLiveButton() {
    if (!goLiveBtn) return;
    var showGoLive = !doc.finalized && frames.length > 0;
    goLiveBtn.hidden = !showGoLive;
    if (!showGoLive) {
      goLiveBtn.classList.remove("is-behind");
      return;
    }
    var behind = playing || !isLiveTail() || !isActiveViewAtBottom();
    goLiveBtn.classList.toggle("is-behind", behind);
  }
  function refreshPlay() {
    syncGoLiveButton();
    if (!playBtn || playing) return;
    var startIdx = playStartIndex();
    if (frames.length && startIdx < 0) {
      clearPlayLiveState();
      playBtn.disabled = true;
      playBtn.setAttribute("aria-busy", "false");
      playBtn.setAttribute("aria-pressed", "false");
      playBtn.textContent = "Play";
      return;
    }
    var live = isLiveTail();
    var wasAlreadyLive = playBtn.classList.contains("is-live");
    if (live) {
      playBtn.disabled = false;
      playBtn.classList.add("is-live");
      playBtn.setAttribute("data-live", "true");
      playBtn.setAttribute("aria-busy", "false");
      playBtn.setAttribute("aria-pressed", "false");
      playBtn.title = "Live — next frame will be displayed automatically when it arrives";
      if (!wasAlreadyLive || !playBtn.querySelector(".run-dot")) {
        playBtn.innerHTML = '<i class="run-dot" aria-hidden="true"></i><span>Live</span>';
      }
      if (typeof api !== "undefined" && api) api.live = true;
      return;
    }
    var ready = bufferReady(startIdx);
    clearPlayLiveState();
    playBtn.disabled = !ready;
    playBtn.setAttribute("aria-busy", ready ? "false" : "true");
    playBtn.setAttribute("aria-pressed", "false");
    playBtn.textContent = ready ? "Play" : "Loading";
  }
  function ensureDecodedFrame(f) {
    if (!f || f.kind !== "frame" || !f.image_url) return Promise.resolve();
    var fullUrl = f.image_url;
    var previewUrl = framePreviewURL(f) || fullUrl;
    if (fullDecodedByUrl[fullUrl] || previewSettledByUrl[previewUrl]) {
      return Promise.resolve();
    }
    if (inflightByUrl[previewUrl]) return inflightByUrl[previewUrl];
    inflightByUrl[previewUrl] = new Promise(function (resolve) {
      var probe = new Image();
      var triedFallback = false;
      var finish = function (ok, usedFull) {
        if (ok) {
          previewDecodedByUrl[previewUrl] = true;
          if (usedFull) rememberFullDecoded(fullUrl, probe);
        }
        previewSettledByUrl[previewUrl] = true;
        delete inflightByUrl[previewUrl];
        resolve();
        refreshPlay();
      };
      probe.onload = function () {
        var usedFull = triedFallback || previewUrl === fullUrl;
        if (probe.decode) probe.decode().then(function () { finish(true, usedFull); }, function () { finish(true, usedFull); });
        else finish(true, usedFull);
      };
      probe.onerror = function () {
        if (!triedFallback && fullUrl && fullUrl !== previewUrl) {
          triedFallback = true;
          probe.src = fullUrl;
          return;
        }
        finish(false, false);
      };
      probe.src = previewUrl;
    });
    return inflightByUrl[previewUrl];
  }
  function ensureDecoded(i) {
    return ensureDecodedFrame(frames[i]);
  }
  var preloadQueue = [];
  var preloadActive = 0;
  function frameNeedsPreload(f) {
    if (!f || f.kind !== "frame" || !f.image_url) return false;
    var pvUrl = framePreviewURL(f) || f.image_url;
    if (previewSettledByUrl[pvUrl] || fullDecodedByUrl[f.image_url]) return false;
    if (inflightByUrl[pvUrl]) return false;
    return true;
  }
  function pumpPreload() {
    while (preloadActive < 4 && preloadQueue.length) {
      var nextFrame = preloadQueue.shift();
      if (!frameNeedsPreload(nextFrame)) continue;
      preloadActive++;
      ensureDecodedFrame(nextFrame).then(function () {
        preloadActive--;
        pumpPreload();
      });
    }
  }
  function kickPreload(from) {
    preloadQueue = [];
    if (!frames.length || !imageCount) {
      refreshPlay();
      return;
    }
    var queuedUrls = Object.create(null);
    function pushRange(startIdx, maxFrames) {
      var seen = 0;
      for (var i = Math.max(0, startIdx); i < frames.length && seen < maxFrames; i++) {
        if (!momentMatchesPlayerFilter(i)) continue;
        var f = frames[i];
        if (!f || f.kind !== "frame" || !f.image_url) continue;
        seen++;
        var pvUrl = framePreviewURL(f) || f.image_url;
        if (!queuedUrls[pvUrl] && frameNeedsPreload(f)) {
          queuedUrls[pvUrl] = true;
          preloadQueue.push(f);
        }
      }
    }
    var aheadLimit = playing ? (imageCount <= 60 ? frames.length : (bufferN + 8)) : bufferN;
    pushRange(from, aheadLimit);
    if (playing && imageCount <= 60) {
      pushRange(0, from);
    } else if (!playing && !isLiveTail()) {
      var wrapStart = playStartIndex();
      if (wrapStart >= 0 && wrapStart !== from) {
        pushRange(wrapStart, bufferN);
      }
    }
    pumpPreload();
    refreshPlay();
  }
  var stageEl = document.getElementById("stage");
  var expandBtn = document.getElementById("stageexpand");
  var pinLayerEl = document.getElementById("pinlayer");
  var stageExpanded = false;
  var shownOnce = false;
  (function setStageRatio() {
    // One fixed stage box for every entry so playback never resizes the page.
    var first = null;
    for (var i = 0; i < frames.length; i++) {
      if (frames[i].kind === "frame" && frames[i].monitor && frames[i].monitor.w && frames[i].monitor.h) { first = frames[i]; break; }
    }
    var sw = doc.screen_w || (first && first.monitor.w) || 16;
    var sh = doc.screen_h || (first && first.monitor.h) || 10;
    if (stageEl) stageEl.style.setProperty("--stage-ratio", sw + " / " + sh);
  })();
  function activeCard() {
    var f = frames[index];
    if (!f) return null;
    if (f.kind === "command") return term;
    if (f.kind === "telemetry") return traceBox;
    return null;
  }
  function mediaRect() {
    var bw = stageEl ? stageEl.clientWidth : 0;
    var bh = stageEl ? stageEl.clientHeight : 0;
    if (!bw || !bh) return {l: 0, t: 0, w: img.clientWidth || 640, h: img.clientHeight || 360};
    if (activeCard()) {
      return {l: 0, t: 0, w: bw, h: bh};
    }
    var f = frames[index];
    var isFullLoaded = !!(f && f.image_url && img.getAttribute("src") === f.image_url && img.complete && img.naturalWidth > 0);
    var nw = (isFullLoaded && img.naturalWidth) || (f && f.width) || (f && f.monitor && f.monitor.w) || doc.screen_w || img.naturalWidth || bw;
    var nh = (isFullLoaded && img.naturalHeight) || (f && f.height) || (f && f.monitor && f.monitor.h) || doc.screen_h || img.naturalHeight || bh;
    var k = Math.min(bw / nw, bh / nh);
    var w = nw * k;
    var h = nh * k;
    return {l: (bw - w) / 2, t: (bh - h) / 2, w: w, h: h};
  }
  function stageContentMetrics() {
    var card = activeCard();
    var viewH = Math.max(1, ink.height || 1);
    if (card && !card.hidden) {
      var contentH = Math.max(viewH, card.scrollHeight || viewH);
      return {isText: true, scrollTop: card.scrollTop || 0, contentH: contentH, viewH: viewH};
    }
    return {isText: false, scrollTop: 0, contentH: viewH, viewH: viewH};
  }
  function syncStagePinPositions() {
    var layer = document.getElementById("pinlayer");
    if (!layer) return;
    var m = stageContentMetrics();
    Array.prototype.forEach.call(layer.querySelectorAll(".pin[data-pin-index]"), function (mark) {
      var idx = Number(mark.getAttribute("data-pin-index"));
      var pin = pins[idx];
      if (!pin) return;
      var py = Math.max(0, Math.min(1, pin.y));
      var topPct = m.isText ? (((py * m.contentH - m.scrollTop) / m.viewH) * 100) : (py * 100);
      mark.style.top = topPct + "%";
    });
  }
  function fit() {
    // The screenshot is letterboxed inside the fixed stage, while text cards
    // fill the stage box so drawing and pins work across both text and images.
    var r = mediaRect();
    ink.style.left = r.l + "px";
    ink.style.top = r.t + "px";
    ink.style.width = r.w + "px";
    ink.style.height = r.h + "px";
    if (pinLayerEl) {
      if (activeCard()) {
        pinLayerEl.style.cssText = "";
      } else {
        pinLayerEl.style.inset = "auto";
        pinLayerEl.style.left = r.l + "px";
        pinLayerEl.style.top = r.t + "px";
        pinLayerEl.style.width = r.w + "px";
        pinLayerEl.style.height = r.h + "px";
      }
    }
    var pw = Math.max(1, Math.round(r.w));
    var ph = Math.max(1, Math.round(r.h));
    if (ink.width !== pw) ink.width = pw;
    if (ink.height !== ph) ink.height = ph;
    draw();
    syncStagePinPositions();
    syncExpand();
    if (typeof syncAsideStretch === "function") syncAsideStretch();
  }
  function syncExpand() {
    if (!expandBtn) return;
    var card = activeCard();
    var show = !!card && !card.hidden && (stageExpanded || card.scrollHeight > card.clientHeight + 2);
    expandBtn.hidden = !show;
    expandBtn.textContent = stageExpanded ? "Collapse" : "Expand";
    expandBtn.setAttribute("aria-expanded", stageExpanded ? "true" : "false");
  }
  function setExpanded(on) {
    on = !!on && !!activeCard();
    if (on !== stageExpanded && stageEl) {
      if (on) stageEl.style.minHeight = stageEl.offsetHeight + "px";
      else stageEl.style.minHeight = "";
      stageExpanded = on;
      stageEl.classList.toggle("expanded", on);
    }
    syncExpand();
    if (typeof syncAsideStretch === "function") syncAsideStretch();
  }
  if (expandBtn) {
    expandBtn.addEventListener("click", function () {
      var collapsing = stageExpanded;
      setExpanded(!stageExpanded);
      if (collapsing && stageEl && stageEl.getBoundingClientRect().top < 0 && stageEl.scrollIntoView) stageEl.scrollIntoView({block: "start"});
    });
  }
  img.addEventListener("load", function () {
    if (stageEl) stageEl.classList.remove("loading");
    var cur = frames[index];
    if (cur && cur.kind === "frame") img.alt = "frame " + (cur.seq || "");
    fit();
  });
  img.addEventListener("error", function () {
    var cur = frames[index];
    var fullUrl = (cur && cur.kind === "frame" && cur.image_url) ? cur.image_url : "";
    if (fullUrl && img.getAttribute("src") !== fullUrl) {
      img.src = fullUrl;
      return;
    }
    if (stageEl) stageEl.classList.remove("loading");
  });
  function cancelStageFullUpgrade() {
    if (stageUpgradeTimer) {
      clearTimeout(stageUpgradeTimer);
      stageUpgradeTimer = null;
    }
    if (stageFullProbe) {
      stageFullProbe.onload = null;
      stageFullProbe.onerror = null;
      stageFullProbe.src = "";
      stageFullProbe = null;
    }
  }
  function isStageStillWatched() {
    if (playing || !stageEl || stageEl.hidden || !img || img.hidden) return false;
    if (document.visibilityState === "hidden") return false;
    var r = stageEl.getBoundingClientRect();
    if (r.width <= 0 || r.height <= 0) return false;
    var vh = window.innerHeight || document.documentElement.clientHeight || 0;
    var vw = window.innerWidth || document.documentElement.clientWidth || 0;
    return r.bottom > 0 && r.top < vh && r.right > 0 && r.left < vw;
  }
  function scheduleStageFullUpgrade(targetIdx, token) {
    cancelStageFullUpgrade();
    var f = frames[targetIdx];
    if (!f || f.kind !== "frame" || !f.image_url) return;
    var fullUrl = f.image_url;
    var previewUrl = framePreviewURL(f);
    if (!fullUrl || fullUrl === previewUrl) return;
    if (img.getAttribute("src") === fullUrl && img.complete && img.naturalWidth > 0) return;
    if (fullDecodedByUrl[fullUrl]) {
      if (token === showToken && index === targetIdx && !img.hidden) {
        img.setAttribute("data-upgraded", "1");
        img.src = fullUrl;
        if (img.complete && img.naturalWidth > 0) fit();
      }
      return;
    }
    function armTimer() {
      if (token !== showToken || index !== targetIdx || !isStageStillWatched()) return;
      if (img.getAttribute("src") === fullUrl) return;
      stageUpgradeTimer = setTimeout(function () {
        stageUpgradeTimer = null;
        if (token !== showToken || index !== targetIdx || !isStageStillWatched()) return;
        var probe = new Image();
        probe.decoding = "async";
        stageFullProbe = probe;
        var applyFull = function () {
          if (stageFullProbe !== probe) return;
          stageFullProbe = null;
          rememberFullDecoded(fullUrl, probe);
          if (token !== showToken || index !== targetIdx || !isStageStillWatched()) return;
          img.setAttribute("data-upgraded", "1");
          img.src = fullUrl;
          if (img.complete && img.naturalWidth > 0) fit();
        };
        probe.onload = function () {
          if (probe.decode) probe.decode().then(applyFull, applyFull);
          else applyFull();
        };
        probe.onerror = function () {
          if (stageFullProbe === probe) stageFullProbe = null;
        };
        probe.src = fullUrl;
      }, STAGE_FULL_DWELL_MS);
    }
    if (img.complete && img.naturalWidth > 0) {
      armTimer();
    } else {
      img.addEventListener("load", function onStagePreviewLoad() {
        img.removeEventListener("load", onStagePreviewLoad);
        armTimer();
      });
    }
  }
  if (stageEl && typeof IntersectionObserver === "function") {
    var stageWatchIO = trackObserver(new IntersectionObserver(function (entries) {
      for (var si = 0; si < entries.length; si++) {
        if (entries[si].isIntersecting) scheduleStageFullUpgrade(index, showToken);
        else cancelStageFullUpgrade();
      }
    }, {threshold: 0.15}));
    stageWatchIO.observe(stageEl);
  }
  if (term) {
    term.addEventListener("scroll", function () {
      if (activeCard() === term) { draw(); syncStagePinPositions(); }
    });
  }
  if (traceBox) {
    traceBox.addEventListener("scroll", function () {
      if (activeCard() === traceBox) { draw(); syncStagePinPositions(); }
    });
  }
  ink.addEventListener("wheel", function (ev) {
    var card = activeCard();
    if (!card || card.hidden) return;
    if (card.scrollHeight > card.clientHeight + 1 || card.scrollWidth > card.clientWidth + 1) {
      var prevTop = card.scrollTop;
      card.scrollTop += ev.deltaY;
      card.scrollLeft += ev.deltaX;
      if (card.scrollTop !== prevTop) {
        ev.preventDefault();
        draw();
        syncStagePinPositions();
      }
    }
  }, {passive: false});
  function syncStageInkPointerEvents() {
    if (!ink) return;
    var cur = frames[index];
    var isTxt = !!(cur && (cur.kind === "command" || cur.kind === "telemetry"));
    ink.style.pointerEvents = (isTxt && (tool === "select" || tool === "pin")) ? "none" : "";
  }
  if (stageEl) {
    stageEl.addEventListener("pointerdown", function (ev) {
      if (!doc.can_write || tool !== "select") return;
      var cur = frames[index];
      if (!cur || (cur.kind !== "command" && cur.kind !== "telemetry")) return;
      if (ev.target && ev.target.closest && ev.target.closest("button, a, mark.pin-quote-mark, #text-sel-pop, #composer")) return;
      var p = pos(ev);
      var pinHit = hitPinAtEvent(ev, p);
      if (pinHit >= 0 && pins[pinHit]) {
        ev.preventDefault();
        selected = {kind: "pin", i: pinHit, mIdx: index};
        api.selected = selected;
        draw();
        renderPins();
        syncDeleteBtn();
        refreshActiveModeViews();
        return;
      }
      for (var si = strokes.length - 1; si >= 0; si--) {
        if (hitStroke(strokes[si], p)) {
          ev.preventDefault();
          selected = {kind: "stroke", i: si, mIdx: index};
          api.selected = selected;
          draw();
          renderPins();
          syncDeleteBtn();
          refreshActiveModeViews();
          return;
        }
      }
    });
  }
  function frameIdentity(f) {
    if (!f) return "";
    if (f.kind === "telemetry") return "tel:" + (f.id || (f.event_kind + "#" + f.ts));
    return f.kind + ":" + (f.branch || "") + "#" + String(f.seq || 0);
  }
  function isInlineImgStillWatched(im) {
    if (!im || !im.isConnected || im.hidden) return false;
    if (document.visibilityState === "hidden") return false;
    var r = im.getBoundingClientRect();
    if (r.width <= 0 || r.height <= 0) return false;
    var vh = window.innerHeight || document.documentElement.clientHeight || 0;
    var vw = window.innerWidth || document.documentElement.clientWidth || 0;
    if (!(r.bottom > 0 && r.top < vh && r.right > 0 && r.left < vw)) return false;
    var scroller = im.closest ? im.closest("#textlist, #contextscroll") : null;
    if (scroller) {
      var sr = scroller.getBoundingClientRect();
      if (sr.height > 0 && !(r.bottom > sr.top && r.top < sr.bottom)) return false;
    }
    return true;
  }
  function cancelInlineImgUpgrade(im) {
    if (!im) return;
    if (im.__stepWatchTimer) {
      clearTimeout(im.__stepWatchTimer);
      im.__stepWatchTimer = null;
    }
    if (im.__stepFullProbe) {
      im.__stepFullProbe.onload = null;
      im.__stepFullProbe.onerror = null;
      im.__stepFullProbe.src = "";
      im.__stepFullProbe = null;
    }
  }
  function startInlineImgUpgrade(im) {
    if (!im || im.getAttribute("data-upgraded") === "1") return;
    var fullUrl = safeSameOriginImgURL(im.getAttribute("data-full-src") || "");
    if (!fullUrl || im.getAttribute("src") === fullUrl) return;
    if (im.__stepWatchTimer || im.__stepFullProbe) return;
    if (!isInlineImgStillWatched(im)) return;
    if (fullDecodedByUrl[fullUrl]) {
      im.setAttribute("data-upgraded", "1");
      im.src = fullUrl;
      if (inlineProgressiveIO) inlineProgressiveIO.unobserve(im);
      return;
    }
    if (!(im.complete && im.naturalWidth > 0)) {
      if (!im.__stepWaitPreview) {
        im.__stepWaitPreview = true;
        im.addEventListener("load", function onPreviewLoad() {
          im.removeEventListener("load", onPreviewLoad);
          im.__stepWaitPreview = false;
          startInlineImgUpgrade(im);
        });
      }
      return;
    }
    im.__stepWatchTimer = setTimeout(function () {
      im.__stepWatchTimer = null;
      if (!isInlineImgStillWatched(im) || im.getAttribute("data-upgraded") === "1") return;
      var targetFull = safeSameOriginImgURL(im.getAttribute("data-full-src") || "");
      if (!targetFull) return;
      var probe = new Image();
      probe.decoding = "async";
      im.__stepFullProbe = probe;
      var applyFull = function () {
        if (im.__stepFullProbe !== probe) return;
        im.__stepFullProbe = null;
        rememberFullDecoded(targetFull, probe);
        if (!isInlineImgStillWatched(im)) return;
        im.setAttribute("data-upgraded", "1");
        im.src = targetFull;
        if (inlineProgressiveIO) inlineProgressiveIO.unobserve(im);
      };
      probe.onload = function () {
        if (probe.decode) probe.decode().then(applyFull, applyFull);
        else applyFull();
      };
      probe.onerror = function () {
        if (im.__stepFullProbe === probe) im.__stepFullProbe = null;
      };
      probe.src = targetFull;
    }, INLINE_FULL_DWELL_MS);
  }
  var inlineProgressiveIO = typeof IntersectionObserver === "function"
    ? trackObserver(new IntersectionObserver(function (entries) {
      for (var ii = 0; ii < entries.length; ii++) {
        var entry = entries[ii];
        if (entry.isIntersecting) startInlineImgUpgrade(entry.target);
        else cancelInlineImgUpgrade(entry.target);
      }
    }, {threshold: 0.15}))
    : null;
  function watchInlineProgressiveImg(im) {
    if (!im) return;
    var fullUrl = safeSameOriginImgURL(im.getAttribute("data-full-src") || "");
    if (!fullUrl || im.getAttribute("data-upgraded") === "1" || im.getAttribute("src") === fullUrl) return;
    if (!im.__stepProgBound) {
      im.__stepProgBound = true;
      im.addEventListener("error", function () {
        var fallback = safeSameOriginImgURL(im.getAttribute("data-full-src") || "");
        if (fallback && im.getAttribute("src") !== fallback) {
          cancelInlineImgUpgrade(im);
          im.setAttribute("data-upgraded", "1");
          im.src = fallback;
        }
      });
    }
    if (inlineProgressiveIO) inlineProgressiveIO.observe(im);
    else startInlineImgUpgrade(im);
  }
  function watchInlineProgressiveImgsIn(root) {
    if (!root || !root.querySelectorAll) return;
    Array.prototype.forEach.call(root.querySelectorAll("img[data-full-src]"), watchInlineProgressiveImg);
  }
  var inlineScrollRecheckTimer = null;
  function scheduleInlineScrollRecheck() {
    if (inlineScrollRecheckTimer) clearTimeout(inlineScrollRecheckTimer);
    inlineScrollRecheckTimer = setTimeout(function () {
      inlineScrollRecheckTimer = null;
      Array.prototype.forEach.call(document.querySelectorAll("img[data-full-src]"), function (im) {
        if (isInlineImgStillWatched(im)) startInlineImgUpgrade(im);
        else cancelInlineImgUpgrade(im);
      });
    }, 120);
  }
  listenGlobal(window, "scroll", scheduleInlineScrollRecheck, {passive: true});
  listenGlobal(document, "scroll", scheduleInlineScrollRecheck, {capture: true, passive: true});
  listenGlobal(document, "visibilitychange", function () {
    if (document.visibilityState === "hidden") {
      cancelStageFullUpgrade();
      Array.prototype.forEach.call(document.querySelectorAll("img[data-full-src]"), cancelInlineImgUpgrade);
    } else {
      scheduleStageFullUpgrade(index, showToken);
      Array.prototype.forEach.call(document.querySelectorAll("img[data-full-src]"), startInlineImgUpgrade);
    }
  });
  function harvestImagesBySrc(root, selector, skipIn) {
    var map = Object.create(null);
    if (!root) return map;
    Array.prototype.forEach.call(root.querySelectorAll(selector), function (im) {
      var key = im.getAttribute("data-full-src") || im.getAttribute("src");
      if (!key) return;
      if (skipIn && skipIn.length && skipIn.indexOf(im.closest(".text-entry")) >= 0) return;
      if (!map[key]) map[key] = [];
      map[key].push(im);
    });
    return map;
  }
  function applyStableTextShotDims(im, cls, dims) {
    if (!im) return;
    if (cls === "text-shot" && dims && dims.w > 0 && dims.h > 0) {
      var targetW = dims.h > 360 ? Math.round(dims.w * 360 / dims.h) : Math.round(dims.w);
      im.style.width = targetW + "px";
      im.style.aspectRatio = dims.w + " / " + dims.h;
    } else if (cls !== "text-shot") {
      im.style.width = "";
      im.style.aspectRatio = "";
    }
  }
  function takeHarvestedImage(map, fullUrl, cls, altText, thumbUrl, dims) {
    var safeFull = safeSameOriginImgURL(fullUrl);
    var pvUrl = safeSameOriginImgURL(thumbUrl || deriveThumbURL(safeFull) || safeFull);
    var pool = safeFull && map ? map[safeFull] : null;
    var im = (pool && pool.length) ? pool.shift() : null;
    if (!im) {
      im = document.createElement("img");
      im.loading = "lazy";
      im.decoding = "async";
      if (pvUrl) im.setAttribute("data-thumb-src", pvUrl);
      if (safeFull && safeFull !== pvUrl) {
        im.setAttribute("data-full-src", safeFull);
      }
      if (safeFull && fullDecodedByUrl[safeFull]) {
        im.setAttribute("data-upgraded", "1");
        im.src = safeFull;
      } else if (pvUrl) {
        im.src = pvUrl;
      }
    }
    if (cls) im.className = cls;
    else im.removeAttribute("class");
    applyStableTextShotDims(im, cls, dims);
    im.alt = altText || "";
    watchInlineProgressiveImg(im);
    return im;
  }
  function replaceContainerChildren(el, frag) {
    if (!el) return;
    if (typeof el.replaceChildren === "function") {
      el.replaceChildren(frag);
    } else {
      el.textContent = "";
      el.appendChild(frag);
    }
  }
  // reconcileChildren makes nodes the children of el and moves only what is out
  // of place, so nodes that stay keep their layout.
  function reconcileChildren(el, nodes) {
    var at = 0;
    var stay = new Set(nodes);
    Array.prototype.slice.call(el.childNodes).forEach(function (kid) {
      if (!stay.has(kid)) el.removeChild(kid);
    });
    for (at = 0; at < nodes.length; at++) {
      var cur = el.childNodes[at] || null;
      if (cur !== nodes[at]) el.insertBefore(nodes[at], cur);
    }
  }
  function captureScrollState(scrollEl, itemSelector) {
    if (!scrollEl) return null;
    var top = scrollEl.scrollTop || 0;
    var left = scrollEl.scrollLeft || 0;
    var anchorKey = "";
    var anchorOffset = 0;
    if (top > 0 && itemSelector) {
      var sRect = scrollEl.getBoundingClientRect();
      if (sRect.height > 0) {
        var items = scrollEl.querySelectorAll(itemSelector);
        for (var i = 0; i < items.length; i++) {
          var r = items[i].getBoundingClientRect();
          if (r.bottom > sRect.top + 4) {
            anchorKey = items[i].getAttribute("data-frame-key") || "";
            anchorOffset = r.top - sRect.top;
            break;
          }
        }
      }
    }
    return {top: top, left: left, anchorKey: anchorKey, anchorOffset: anchorOffset};
  }
  function restoreScrollState(scrollEl, itemSelector, state) {
    if (!scrollEl || !state) return;
    scrollEl.scrollTop = state.top;
    scrollEl.scrollLeft = state.left;
    if (state.top > 0 && state.anchorKey && itemSelector) {
      var sRect = scrollEl.getBoundingClientRect();
      if (sRect.height > 0) {
        var items = scrollEl.querySelectorAll(itemSelector);
        for (var i = 0; i < items.length; i++) {
          if (items[i].getAttribute("data-frame-key") === state.anchorKey) {
            var r = items[i].getBoundingClientRect();
            var delta = (r.top - sRect.top) - state.anchorOffset;
            if (Math.abs(delta) >= 1) {
              scrollEl.scrollTop = Math.max(0, scrollEl.scrollTop + delta);
            }
            break;
          }
        }
      }
    }
  }
  function show(i, opts) {
    var isLiveSync = !!(opts && opts.liveSync);
    if (dirty && !isLiveSync) save();
    var prevIndex = index;
    var prevIdentity = frames[prevIndex] ? frameIdentity(frames[prevIndex]) : "";
    index = Math.max(0, Math.min(frames.length - 1, i));
    var f = frames[index] || {annotations: {strokes: []}};
    var sameLiveMoment = isLiveSync && shownOnce && !!(opts.sameMoment || (prevIdentity && frameIdentity(f) === prevIdentity));
    var isCmd = f.kind === "command";
    var isTrace = f.kind === "telemetry";
    var isTextStage = isCmd || isTrace;
    strokes = (f.annotations && f.annotations.strokes) ? f.annotations.strokes.slice() : [];
    pins = (f.annotations && f.annotations.notes) ? f.annotations.notes.map(function (n) { return n; }) : [];
    var filteredOutOnStage = !momentMatchesStageFilter(index);
    if (!sameLiveMoment) selected = null;
    var empty = document.getElementById("empty");
    var stage = document.getElementById("stage");
    if (empty) empty.hidden = frames.length > 0;
    if (stage) stage.hidden = frames.length === 0;
    if (stageEmptyShotsEl) {
      stageEmptyShotsEl.hidden = !filteredOutOnStage;
      if (filteredOutOnStage) {
        if (isErrorsFilterActive() && isInteractionFilterActive()) {
          stageEmptyShotsEl.textContent = "No errors with user interactions in this run";
        } else if (isErrorsFilterActive()) {
          stageEmptyShotsEl.textContent = isEventFilterActiveOnStage()
            ? "No errors match the current filter in this run"
            : (hasStepOutcomeOnlyError()
              ? "No timeline steps with errors — see run error below"
              : "No errors in this run");
        } else if (isScreenshotsFilterActive() && isInteractionFilterActive()) {
          stageEmptyShotsEl.textContent = "No screenshots with user interactions in this run";
        } else if (isScreenshotsFilterActive()) {
          stageEmptyShotsEl.textContent = "No screenshots in this run";
        } else if (isInteractionFilterActive()) {
          stageEmptyShotsEl.textContent = (promptHasInteraction() || stepCommentsList().length > 0)
            ? "No timeline steps with comments or drawings — see comments below"
            : "No user comments or drawings in this run";
        } else {
          stageEmptyShotsEl.textContent = "No steps match the current filter in this run";
        }
      }
    }
    img.hidden = isTextStage || filteredOutOnStage;
    ink.hidden = frames.length === 0 || filteredOutOnStage;
    if (pinLayerEl) pinLayerEl.hidden = filteredOutOnStage;
    term.hidden = !isCmd || filteredOutOnStage;
    if (traceBox) traceBox.hidden = !isTrace || filteredOutOnStage;
    if (isCmd) {
      cancelStageFullUpgrade();
      if (stage) stage.classList.remove("loading");
      var prevTermScrollTop = (sameLiveMoment && term) ? term.scrollTop : 0;
      var prevTermScrollLeft = (sameLiveMoment && term) ? term.scrollLeft : 0;
      var nextCmdHTML = renderCommand(f);
      if (term.innerHTML !== nextCmdHTML) term.innerHTML = nextCmdHTML;
      if (sameLiveMoment && term) {
        term.scrollTop = prevTermScrollTop;
        term.scrollLeft = prevTermScrollLeft;
      }
      img.removeAttribute("src");
      img.alt = "command " + (f.seq || "");
    } else if (isTrace) {
      cancelStageFullUpgrade();
      if (stage) stage.classList.remove("loading");
      if (traceBox) {
        var prevTraceScrollTop = sameLiveMoment ? traceBox.scrollTop : 0;
        var prevTraceScrollLeft = sameLiveMoment ? traceBox.scrollLeft : 0;
        traceBox.setAttribute("data-kind", f.event_kind || "session");
        var nextTraceHTML = renderTelemetry(f);
        if (traceBox.innerHTML !== nextTraceHTML) traceBox.innerHTML = nextTraceHTML;
        if (sameLiveMoment) {
          traceBox.scrollTop = prevTraceScrollTop;
          traceBox.scrollLeft = prevTraceScrollLeft;
        }
        if (!playing && f.id && (f.args_deferred || f.result_deferred)) {
          hydrateEventByID(f.id);
        }
      }
      img.removeAttribute("src");
      img.alt = (f.event_kind || "event") + " " + (f.seq || "");
    } else {
      var token = ++showToken;
      cancelStageFullUpgrade();
      var fullUrl = f.image_url || "";
      var previewUrl = framePreviewURL(f);
      var curSrc = img.getAttribute("src") || "";
      var alreadyFull = !!(fullUrl && curSrc === fullUrl && img.complete && img.naturalWidth > 0);
      var alreadyPreview = !!(previewUrl && curSrc === previewUrl && img.complete && img.naturalWidth > 0);
      if (!fullUrl) {
        img.alt = "";
        img.removeAttribute("data-upgraded");
        img.removeAttribute("src");
        if (stage) stage.classList.remove("loading");
      } else if (alreadyFull) {
        img.setAttribute("data-upgraded", "1");
        img.alt = "frame " + (f.seq || "");
        if (stage) stage.classList.remove("loading");
      } else if (alreadyPreview) {
        img.alt = "frame " + (f.seq || "");
        if (stage) stage.classList.remove("loading");
        scheduleStageFullUpgrade(index, token);
      } else {
        if (!(img.complete && img.naturalWidth > 0)) {
          img.alt = "";
          if (stage) stage.classList.add("loading");
        }
        ensureDecoded(index).then(function () {
          if (token !== showToken) return;
          if (!fullDecodedByUrl[fullUrl] && !previewDecodedByUrl[previewUrl]) {
            if (stage) stage.classList.remove("loading");
            return;
          }
          var initialSrc = safeSameOriginImgURL(fullDecodedByUrl[fullUrl] ? fullUrl : (previewDecodedByUrl[previewUrl] ? previewUrl : fullUrl));
          if (initialSrc && initialSrc === safeSameOriginImgURL(fullUrl)) img.setAttribute("data-upgraded", "1");
          else img.removeAttribute("data-upgraded");
          img.setAttribute("data-thumb-src", safeSameOriginImgURL(previewUrl));
          img.setAttribute("data-full-src", safeSameOriginImgURL(fullUrl));
          if (initialSrc) img.src = initialSrc;
          if (img.complete && img.naturalWidth > 0) {
            if (stage) stage.classList.remove("loading");
            img.alt = "frame " + (f.seq || "");
            fit();
          }
          if (initialSrc !== fullUrl) {
            scheduleStageFullUpgrade(index, token);
          }
        });
      }
    }
    if (!isTextStage || filteredOutOnStage) setExpanded(false);
    if ((!sameLiveMoment && index !== prevIndex) || !shownOnce) {
      if (term) term.scrollTop = 0;
      if (traceBox) traceBox.scrollTop = 0;
    }
    shownOnce = true;
    syncStageInkPointerEvents();
    setDrawTools(!filteredOutOnStage, !filteredOutOnStage);
    syncScrubReadout();
    if (!sameLiveMoment) dirty = false;
    if (!sameLiveMoment) closeTextSelPop();
    renderPins();
    syncDeleteBtn();
    renderChips(f);
    markTextActive(opts);
    syncContextView(opts);
    syncPreviewView(opts);
    syncMarkerCurrent();
    syncSearchPosToMoment(index);
    kickPreload(index);
    if (!sameLiveMoment) closeComposer();
    meta(f);
    renderAgentNote(f, {preserveOpen: sameLiveMoment});
    fit();
    api.index = index;
    api.strokes = strokes;
    api.pins = pins;
    api.selected = selected;
    if (opts && opts.initialOpen) {
      if (hadExplicitStepQueryParam && frames.length) syncSelectedStepInURL(false);
      else syncTopbarSteplink();
    } else if (opts && opts.preserveStepPin) {
      if (stepPinnedInURL && frames.length) syncSelectedStepInURL(false);
      else syncTopbarSteplink();
    } else if (!isLiveSync && !playing && frames.length) {
      syncSelectedStepInURL(true);
    } else {
      syncTopbarSteplink();
    }
    drawJourney();
    if (typeof syncToolGraphCurrent === "function") syncToolGraphCurrent();
  }
  function syncScrubReadout() {
    scrub.value = String(index);
    var pct = frames.length <= 1 ? (frames.length === 1 ? 100 : 0) : (index / (frames.length - 1)) * 100;
    scrub.style.setProperty("--pct", pct + "%");
    var fc = document.getElementById("framecount");
    if (fc) {
      if (!frames.length) {
        fc.textContent = "0 / 0";
      } else if (hasActiveStageFilter()) {
        var allowedCount = 0;
        var allowedPos = 0;
        for (var fi = 0; fi < frames.length; fi++) {
          if (momentMatchesPlayerFilter(fi)) {
            allowedCount++;
            if (fi === index) allowedPos = allowedCount;
          }
        }
        fc.textContent = allowedCount ? (String(allowedPos || 1).padStart(2, "0") + " / " + String(allowedCount).padStart(2, "0")) : "0 / 0";
      } else {
        fc.textContent = String(index + 1).padStart(2, "0") + " / " + String(frames.length).padStart(2, "0");
      }
    }
  }
  function formatTime(ts) {
    var d = new Date(ts);
    if (isNaN(d.getTime())) return escapeText(ts || "");
    var start = frames.length ? new Date(frames[0].ts) : d;
    var off = (d.getTime() - start.getTime()) / 1000;
    var rel = (off >= 0 ? "+" : "") + off.toFixed(1) + "s";
    return '<time class="localtime" datetime="' + escapeAttr(ts) + '">' + escapeText(d.toLocaleString(undefined, {day:"numeric", month:"short", year:"numeric", hour:"2-digit", minute:"2-digit"}) + " (" + rel + ")") + "</time>";
  }
  function durationText(ms) {
    if (ms == null || ms === "") return "";
    var n = Number(ms);
    if (!isFinite(n) || n < 0) return "";
    if (n < 1000) return Math.round(n) + "ms";
    return (n / 1000).toFixed(1) + "s";
  }
  function findMarkdownTolerantSpan(s, q) {
    var stripped = stripMarkdownSyntax(q);
    if (!stripped) return null;
    var tokens = stripped.split(/\s+/).filter(Boolean);
    if (!tokens.length) return null;
    var escRe = function (tok) { return tok.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"); };
    var pat = tokens.map(escRe).join("[*_~\\x60\\s#>|\\-\\d.)\\[\\]xX]*");
    try {
      var re = new RegExp(pat);
      var m = re.exec(s);
      if (m && m[0]) return {start: m.index, len: m[0].length};
    } catch (e) {}
    return null;
  }
  function highlightWithPinQuotes(raw, terms, entryPins, mIdx, fieldName) {
    var s = String(raw == null ? "" : raw);
    if (!s) return "";
    if (terms && terms.length) return highlightHTML(s, terms);
    var quotes = [];
    (entryPins || []).forEach(function (pn, pi) {
      if (!pn || !pn.selected_text) return;
      if (fieldName && pn.field && pn.field !== fieldName) return;
      var q = String(pn.selected_text);
      if (q) quotes.push({q: q, idx: pi, text: pn.text || "", sel: isSelectedAnn(mIdx, "pin", pi)});
    });
    if (!quotes.length) return escapeText(s);
    var pinAtChar = new Array(s.length);
    quotes.forEach(function (item) {
      var at = s.indexOf(item.q);
      var matchLen = item.q.length;
      if (at < 0) {
        var trimmedQ = trimStr(item.q);
        if (trimmedQ) {
          at = s.indexOf(trimmedQ);
          if (at >= 0) matchLen = trimmedQ.length;
        }
        if (at < 0 && trimmedQ) {
          var noWs = findNoWhitespaceSpan(s, trimmedQ);
          if (noWs) { at = noWs.start; matchLen = noWs.end - noWs.start; }
        }
        if (at < 0 && trimmedQ) {
          var tol = findMarkdownTolerantSpan(s, trimmedQ);
          if (tol) { at = tol.start; matchLen = tol.len; }
        }
      }
      if (at >= 0) {
        for (var k = at; k < at + matchLen && k < s.length; k++) {
          pinAtChar[k] = item;
        }
      }
    });
    var out = "";
    var pos = 0;
    while (pos < s.length) {
      var cur = pinAtChar[pos] || null;
      var end = pos + 1;
      while (end < s.length && (pinAtChar[end] || null) === cur) end++;
      var chunk = escapeText(s.slice(pos, end));
      if (cur) {
        out += '<mark class="pin-quote-mark' + (cur.sel ? ' is-selected' : '') + '" data-pin-moment="' + String(mIdx) + '" data-pin-idx="' + String(cur.idx) + '" title="' + escapeAttr("Pin #" + (cur.idx + 1) + ": " + cur.text) + '">' + chunk + '</mark>';
      } else {
        out += chunk;
      }
      pos = end;
    }
    return out;
  }
  function renderCommand(f) {
    var exit = f.exit_code == null ? "<span class=\"muted\">exit —</span>" : "<span class=\"" + (Number(f.exit_code) === 0 ? "ok" : "bad") + "\">exit " + escapeText(String(f.exit_code)) + "</span>";
    var bits = [];
    if (f.cwd) bits.push("<span>" + highlightHTML(f.cwd, activeTerms) + "</span>");
    if (f.shell) bits.push("<span>" + highlightHTML(f.shell, activeTerms) + "</span>");
    bits.push(exit);
    var dur = durationText(f.duration_ms);
    if (dur) bits.push("<span>" + escapeText(dur) + "</span>");
    if (f.redacted) bits.push("<span>redacted</span>");
    if (f.truncated) bits.push("<span>truncated</span>");
    var entryPins = (frames[index] === f) ? pins : ((f.annotations && f.annotations.notes) || []);
    return "<span class=\"term-prompt\">$ </span><span class=\"term-cmd code-hl\" data-trace-field=\"command\">" + renderHighlightedCodeHTML(f.command || "", "sh", activeTerms, entryPins, index, "command") + "</span>\n<span class=\"term-meta\">" + bits.join("  ") + "</span>";
  }
  function isTraceErrorStatus(status) {
    var st = trimStr(status).toLowerCase();
    if (!st) return false;
    return st.indexOf("err") >= 0 || st.indexOf("fail") >= 0 || st.indexOf("deny") >= 0 || st.indexOf("denied") >= 0 || st === "max_invocations" || st === "max_forced_invocations";
  }
  function frameIsError(f) {
    if (!f) return false;
    if (f.kind === "command") return f.exit_code != null && f.exit_code !== 0;
    if (f.kind === "telemetry") {
      if (f.event_kind === "security_gate") {
        var sgSt = trimStr(f.status).toLowerCase();
        return sgSt === "denied" || sgSt === "upvoted" || sgSt === "timed_out" || isTraceErrorStatus(f.status);
      }
      return isTraceErrorStatus(f.status);
    }
    return false;
  }
  function telemetryBadge(ek, status) {
    var isErr = isTraceErrorStatus(status);
    if (ek === "user_prompt") return {label: "USER PROMPT", err: isErr};
    if (ek === "thought") return {label: "THOUGHT", err: isErr};
    if (ek === "tool_call") return {label: "TOOL CALL", err: isErr};
    if (ek === "tool_result") return {label: isErr ? "TOOL ERROR" : "TOOL RESULT", err: isErr};
    if (ek === "assistant_response") return {label: "RESPONSE", err: isErr};
    if (ek === "subagent") return {label: "SUBAGENT", err: isErr};
    if (ek === "security_gate") {
      var stLow = trimStr(status).toLowerCase();
      var sgErr = stLow === "denied" || stLow === "timed_out" || stLow === "upvoted" || stLow === "pending";
      var sgLabel = "SECURITY GATE";
      if (stLow === "pending") sgLabel = "SECURITY ASK";
      else if (stLow === "denied" || stLow === "upvoted") sgLabel = "SECURITY DENIED";
      else if (stLow === "approved") sgLabel = "SECURITY APPROVED";
      else if (stLow === "approved_downvoted") sgLabel = "APPROVED · DOWNVOTED";
      else if (stLow === "timed_out") sgLabel = "SECURITY TIMED OUT";
      return {label: sgLabel, err: sgErr};
    }
    return {label: String(ek || "EVENT").replace(/_/g, " ").toUpperCase(), err: isErr};
  }
  function parseSecurityGateMeta(f) {
    if (!f || f.kind !== "telemetry" || f.event_kind !== "security_gate") return null;
    var meta = {};
    var res = {};
    try { if (f.args) meta = JSON.parse(f.args) || {}; } catch (_) {}
    try { if (f.result) res = JSON.parse(f.result) || {}; } catch (_) {}
    var action = trimStr(meta.action || "ask").toLowerCase() || "ask";
    var status = trimStr(res.status || f.status || meta.status || (action === "deny" ? "denied" : "pending")).toLowerCase();
    var source = trimStr(meta.source || "policy").toLowerCase() || "policy";
    var configFile = trimStr(meta.config_file || (source === "network" ? "domains.yaml" : "policy.yaml"));
    var ruleId = trimStr(meta.rule_id || f.tool_name || "");
    var ruleName = trimStr(meta.rule_name || ruleId || "Watchtower gate");
    var severity = trimStr(meta.severity || "medium").toLowerCase();
    var resolvedBy = trimStr(res.resolved_by || meta.resolved_by || "");
    var resolvedAt = trimStr(res.resolved_at || meta.resolved_at || "");
    var downvotes = Math.max(0, Number(res.downvotes != null ? res.downvotes : (meta.downvotes || 0)) || 0);
    var upvotes = Math.max(0, Number(res.upvotes != null ? res.upvotes : (meta.upvotes || 0)) || 0);
    var alertId = trimStr(meta.alert_id || "");
    return {
      alertId: alertId,
      action: action,
      status: status,
      source: source,
      configFile: configFile,
      ruleId: ruleId,
      ruleName: ruleName,
      severity: severity,
      resolvedBy: resolvedBy,
      resolvedAt: resolvedAt,
      downvotes: downvotes,
      upvotes: upvotes,
      meta: meta,
      res: res
    };
  }
  function isSecurityGateUpvoted(sg) {
    if (!sg) return false;
    return sg.status === "upvoted" || (sg.alertId ? !!wtGateUpvotedAlerts[sg.alertId] : false);
  }
  function securityGateUpvoteBtnText(sg, compact) {
    if (!sg) return "👍 Upvote";
    if (sg.alertId && wtGateVoteInFlight[sg.alertId] === "upvote") return "Upvoting…";
    var upvoted = isSecurityGateUpvoted(sg);
    var countSuffix = sg.upvotes > 0 ? (" (" + sg.upvotes + ")") : "";
    if (upvoted) return "👍 Upvoted" + countSuffix;
    return (compact ? "👍 Upvote" : "👍 Upvote for admin") + countSuffix;
  }
  function applySecurityGateResolutionToFrames(alertId, updated, fallbackDecision) {
    if (!updated) return;
    var nextStatus = trimStr(updated.status || (fallbackDecision === "upvote" ? "upvoted" : ""));
    var nextUp = Math.max(0, Number(updated.upvotes) || 0);
    var nextDown = Math.max(0, Number(updated.downvotes) || 0);
    var nextBy = trimStr(updated.resolved_by || "");
    var nextAt = trimStr(updated.resolved_at || "");
    var src = trimStr(updated.source || "").toLowerCase();
    var cfg = trimStr(updated.config_file || "");
    var rid = trimStr(updated.rule_id || "");
    function patchItem(item) {
      if (!item || item.event_kind !== "security_gate" && item.kind !== "security_gate") return;
      var meta = {};
      var res = {};
      try { if (item.args) meta = JSON.parse(item.args) || {}; } catch (_) {}
      try { if (item.result) res = JSON.parse(item.result) || {}; } catch (_) {}
      var itemAlertId = trimStr(meta.alert_id || "");
      var sameAlert = !!(alertId && itemAlertId === alertId);
      var sameRule = !!(rid && trimStr(meta.rule_id || item.tool_name || "") === rid &&
        (!src || trimStr(meta.source || "policy").toLowerCase() === src) &&
        (!cfg || trimStr(meta.config_file || "") === cfg));
      if (!sameAlert && !sameRule) return;
      if (sameAlert) {
        if (nextStatus) {
          item.status = nextStatus;
          res.status = nextStatus;
        }
        if (fallbackDecision) res.decision = fallbackDecision;
        if (nextBy) res.resolved_by = nextBy;
        if (nextAt) res.resolved_at = nextAt;
      }
      res.upvotes = nextUp;
      res.downvotes = nextDown;
      item.result = JSON.stringify(res);
    }
    frames.forEach(function (fr) {
      if (fr && fr.kind === "telemetry" && fr.event_kind === "security_gate") patchItem(fr);
    });
    if (Array.isArray(doc.events)) {
      doc.events.forEach(function (ev) {
        if (ev && ev.kind === "security_gate") patchItem(ev);
      });
    }
  }
  function refreshSecurityGateUI() {
    ctxDirty = true;
    textDirty = true;
    previewDirty = true;
    if (traceBox && frames[index] && frames[index].kind === "telemetry") {
      var prevTop = traceBox.scrollTop;
      var prevLeft = traceBox.scrollLeft;
      traceBox.innerHTML = renderTelemetry(frames[index]);
      traceBox.scrollTop = prevTop;
      traceBox.scrollLeft = prevLeft;
    }
    if (frames[index]) {
      meta(frames[index]);
      renderChips(frames[index]);
    }
    renderEventFilters();
    updateModeSummary();
    refreshActiveModeViews();
  }
  function submitSecurityGateDecision(stepIdx, alertId, decision) {
    if (!canFlagWatchtower || !alertId || !decision) return;
    if (wtGateVoteInFlight[alertId]) return;
    wtGateVoteInFlight[alertId] = decision;
    delete wtGateVoteNotice[alertId];
    refreshSecurityGateUI();
    fetch("/api/watchtower/alerts/" + encodeURIComponent(alertId) + "/resolve", {
      method: "POST",
      credentials: "same-origin",
      headers: {"Content-Type": "application/json", "Accept": "application/json"},
      body: JSON.stringify({decision: decision})
    })
      .then(function (res) {
        return res.text().then(function (txt) {
          var body = null;
          try { body = txt ? JSON.parse(txt) : null; } catch (_) {}
          if (!res.ok) throw new Error((body && (body.error || body.message)) || ("HTTP " + res.status));
          return body;
        });
      })
      .then(function (updated) {
        delete wtGateVoteInFlight[alertId];
        if (decision === "upvote") {
          wtGateUpvotedAlerts[alertId] = true;
          wtGateVoteNotice[alertId] = {
            kind: "ok",
            text: "Upvoted for admin approval in Watchtower (relax DENY → ASK).",
            href: "/app/watchtower#alerts",
            linkText: "Review in Watchtower →"
          };
        } else if (decision === "downvote") {
          wtGateVoteNotice[alertId] = {
            kind: "ok",
            text: "Approved once & downvoted rule in Watchtower.",
            href: "/app/watchtower#alerts",
            linkText: "Open Watchtower →"
          };
        } else {
          wtGateVoteNotice[alertId] = {
            kind: "ok",
            text: "Decision recorded (" + decision + ").",
            href: "/app/watchtower#alerts",
            linkText: "Open Watchtower →"
          };
        }
        applySecurityGateResolutionToFrames(alertId, updated, decision);
        refreshSecurityGateUI();
      })
      .catch(function (err) {
        delete wtGateVoteInFlight[alertId];
        wtGateVoteNotice[alertId] = {
          kind: "err",
          text: "Could not submit vote: " + (err && err.message ? err.message : String(err))
        };
        refreshSecurityGateUI();
      });
  }
  function renderSecurityGateHTML(f, stepIdx) {
    var sg = parseSecurityGateMeta(f);
    if (!sg) return "";
    var meta = sg.meta;
    var action = sg.action;
    var status = sg.status;
    var source = sg.source;
    var cfgFile = sg.configFile;
    var ruleID = sg.ruleId;
    var ruleName = sg.ruleName;
    var severity = sg.severity;
    var resolvedBy = sg.resolvedBy;
    var down = sg.downvotes;
    var up = sg.upvotes;
    var resolvedStepIdx = (typeof stepIdx === "number" && stepIdx >= 0) ? stepIdx : index;
    var tone = (status === "approved" || status === "approved_downvoted") ? "is-approved" : (action === "ask" ? "is-ask" : "is-deny");
    var srcLabel = source === "network" ? ("NETWORK · " + cfgFile) : ("POLICY · " + cfgFile);
    var wtHash = source === "network" ? "#network" : "#policy";
    var pills = [
      "<span class=\"wt-sg-badge " + escapeAttr(tone) + "\">! " + escapeText(action.toUpperCase()) + "</span>",
      "<span class=\"wt-sg-pill\">" + escapeText(status.replace(/_/g, " ")) + "</span>",
      "<span class=\"wt-sg-pill " + (source === "network" ? "is-net" : "is-pol") + "\">" + escapeText(srcLabel) + "</span>",
      "<span class=\"wt-sg-pill\">" + escapeText(severity) + "</span>"
    ];
    if (meta.event_type) pills.push("<code class=\"trace-pill\">" + escapeText(meta.event_type) + "</code>");
    if (meta.tool_name) pills.push("<code class=\"trace-pill\">" + escapeText(meta.tool_name) + "</code>");
    if (down > 0) pills.push("<span class=\"wt-sg-pill is-vote\">👎 " + escapeText(String(down)) + " remove</span>");
    if (up > 0) pills.push("<span class=\"wt-sg-pill is-vote\">👍 " + escapeText(String(up)) + " → ASK</span>");
    var out = "<div class=\"wt-sg-card " + escapeAttr(tone) + "\" data-security-gate=\"" + escapeAttr(sg.alertId || f.id || "") + "\">";
    out += "<div class=\"trace-head\">" + pills.join("") + "<a class=\"wt-sg-link\" data-ui-chrome=\"1\" href=\"/app/watchtower" + wtHash + "\">Watchtower →</a></div>";
    out += "<div class=\"wt-sg-title\"><strong>" + highlightHTML(ruleName, activeTerms) + "</strong>" + (ruleID ? (" <code class=\"wt-sg-id\">" + escapeText(ruleID) + "</code>") : "") + "</div>";
    if (meta.message || f.text) out += "<p class=\"wt-sg-msg\">" + highlightHTML(meta.message || f.text, activeTerms) + "</p>";
    if (meta.target) out += "<div class=\"wt-sg-row\"><span class=\"wt-sg-k\">Target</span><code>" + escapeText(meta.target) + "</code></div>";
    if (meta.pattern) out += "<div class=\"wt-sg-row\"><span class=\"wt-sg-k\">Pattern</span><code>" + escapeText(meta.pattern) + "</code></div>";
    if (meta.match_preview) out += "<div class=\"wt-sg-row\"><span class=\"wt-sg-k\">Matched</span><pre class=\"wt-sg-pre\">" + highlightHTML(meta.match_preview, activeTerms) + "</pre></div>";
    if (Array.isArray(meta.taint_tags) && meta.taint_tags.length) {
      out += "<div class=\"wt-sg-row\"><span class=\"wt-sg-k\">Taint tags</span><code>" + escapeText(meta.taint_tags.join(", ")) + "</code></div>";
    }
    if (meta.schema_hash) {
      out += "<div class=\"wt-sg-row\"><span class=\"wt-sg-k\">Schema hash</span><code>" + escapeText(meta.schema_hash.slice(0, 16)) + (meta.prev_schema_hash ? (" (prev " + escapeText(String(meta.prev_schema_hash).slice(0, 16)) + ")") : "") + "</code></div>";
    }
    if (resolvedBy) out += "<div class=\"wt-sg-row\"><span class=\"wt-sg-k\">Resolved by</span><span>" + escapeText(resolvedBy) + "</span></div>";
    if (canFlagWatchtower && sg.alertId) {
      var busyDec = wtGateVoteInFlight[sg.alertId] || "";
      var actHtml = "";
      if (action === "deny") {
        var upvoted = isSecurityGateUpvoted(sg);
        actHtml += "<button type=\"button\" class=\"wt-sg-btn is-upvote" + (upvoted ? " is-voted" : "") + "\" data-wt-sg-decision=\"upvote\" data-wt-sg-alert=\"" + escapeAttr(sg.alertId) + "\" data-wt-sg-step-idx=\"" + escapeAttr(String(resolvedStepIdx)) + "\"" + (busyDec ? " disabled" : "") + " title=\"Upvote this blocked step so an admin can approve relaxing the DENY rule to ASK in Watchtower\">" + escapeText(securityGateUpvoteBtnText(sg, false)) + "</button>";
        if (upvoted) {
          actHtml += "<span class=\"wt-sg-hint\">Upvoted — ready for admin approval in <a href=\"/app/watchtower#alerts\">Watchtower Alerts →</a></span>";
        } else {
          actHtml += "<span class=\"wt-sg-hint\">Upvote to request admin approval in Watchtower (relax DENY → ASK)</span>";
        }
      } else if (action === "ask" && status === "pending") {
        actHtml += "<button type=\"button\" class=\"wt-sg-btn is-approve\" data-wt-sg-decision=\"approve\" data-wt-sg-alert=\"" + escapeAttr(sg.alertId) + "\" data-wt-sg-step-idx=\"" + escapeAttr(String(resolvedStepIdx)) + "\"" + (busyDec ? " disabled" : "") + ">" + escapeText(busyDec === "approve" ? "Approving…" : "Approve") + "</button>";
        actHtml += "<button type=\"button\" class=\"wt-sg-btn is-deny\" data-wt-sg-decision=\"deny\" data-wt-sg-alert=\"" + escapeAttr(sg.alertId) + "\" data-wt-sg-step-idx=\"" + escapeAttr(String(resolvedStepIdx)) + "\"" + (busyDec ? " disabled" : "") + ">" + escapeText(busyDec === "deny" ? "Denying…" : "Deny") + "</button>";
        actHtml += "<button type=\"button\" class=\"wt-sg-btn is-upvote\" data-wt-sg-decision=\"downvote\" data-wt-sg-alert=\"" + escapeAttr(sg.alertId) + "\" data-wt-sg-step-idx=\"" + escapeAttr(String(resolvedStepIdx)) + "\"" + (busyDec ? " disabled" : "") + " title=\"Approve once &amp; vote to remove noisy ASK rule\">" + escapeText(busyDec === "downvote" ? "Voting…" : "👎 Downvote") + "</button>";
      }
      if (actHtml) {
        out += "<div class=\"wt-sg-actions\" data-ui-chrome=\"1\">" + actHtml + "</div>";
      }
      var notice = wtGateVoteNotice[sg.alertId];
      if (notice && notice.text) {
        out += "<div class=\"wt-sg-vote-status " + (notice.kind === "err" ? "is-err" : "is-ok") + "\" data-ui-chrome=\"1\" data-wt-sg-status=\"" + escapeAttr(sg.alertId) + "\">" + escapeText(notice.text) + (notice.href ? (" <a href=\"" + escapeAttr(notice.href) + "\">" + escapeText(notice.linkText || "Open Watchtower →") + "</a>") : "") + "</div>";
      }
    }
    out += "</div>";
    return out;
  }
  function renderTelemetry(f) {
    if (f && f.event_kind === "security_gate") {
      return renderSecurityGateHTML(f);
    }
    var b = telemetryBadge(f.event_kind, f.status);
    var pills = [];
    var toolName = f.tool_name || ((f.event_kind === "tool_call" || f.event_kind === "tool_result") ? f.text : "");
    if (toolName) pills.push("<code class=\"trace-pill\">" + highlightHTML(toolName, activeTerms) + "</code>");
    if (f.harness) pills.push("<a class=\"trace-sub trace-tag-link\" href=\"" + escapeAttr(buildFilterNavURL("runs", {harness: f.harness})) + "\" title=\"" + escapeAttr("Filter runs by harness: " + f.harness) + "\">" + highlightHTML(f.harness, activeTerms) + "</a>");
    if (f.model) pills.push("<a class=\"trace-sub trace-tag-link\" href=\"" + escapeAttr(buildFilterNavURL("runs", {model: f.model})) + "\" title=\"" + escapeAttr("Filter runs by model: " + f.model) + "\">" + highlightHTML(f.model, activeTerms) + "</a>");
    var tokLbl = tokenPillLabel(eventTotalTokens(f));
    if (tokLbl) pills.push("<span class=\"trace-tokens\" title=\"" + escapeAttr(tokenBreakdownText(f)) + "\">" + escapeText(tokLbl) + "</span>");
    if (f.status && String(f.status).toUpperCase() !== "STATUS_CODE_UNSET") {
      pills.push("<span class=\"" + (b.err ? "bad" : "trace-sub") + "\">" + highlightHTML(f.status, activeTerms) + "</span>");
    }
    var dur = durationText(f.duration_ms);
    if (dur) pills.push("<span class=\"trace-sub\">" + escapeText(dur) + "</span>");
    if (f.redacted) pills.push("<span class=\"trace-sub\">redacted</span>");
    if (f.truncated) pills.push("<span class=\"trace-sub\">truncated</span>");
    var html = "<div class=\"trace-head\"><span class=\"trace-badge" + (b.err ? " is-err" : "") + "\">" + highlightHTML(b.label, activeTerms) + "</span>" + pills.join("") + "</div>";
    var mainText = f.text || "";
    var entryPins = (frames[index] === f) ? pins : ((f.annotations && f.annotations.notes) || []);
    if ((f.event_kind === "tool_call" || f.event_kind === "tool_result") && mainText === toolName) mainText = "";
    if (mainText) {
      var mainInfo = detectStructuredBlock(mainText, false);
      if (mainInfo.isCode) {
        html += "<div class=\"trace-body\">" + renderCodePanelHTML(mainInfo, "trace-code-panel", "trace-code", activeTerms, entryPins, index, "text", "") + "</div>";
      } else {
        html += "<div class=\"trace-body md-body\" data-trace-field=\"text\">" + renderMarkdownHTML(mainText, activeTerms, entryPins, index, "text") + "</div>";
      }
    }
    if (f.args) {
      var argInfo = detectStructuredBlock(f.args, true);
      html += "<div class=\"trace-sec\"><span class=\"trace-sec-label\">Arguments</span>" + renderCodePanelHTML(argInfo, "trace-code-panel", "trace-code", activeTerms, entryPins, index, "args", "") + (f.args_deferred ? renderDeferredBarHTML(f.id, "args", f.args_bytes) : "") + "</div>";
    }
    if (f.result) {
      var resInfo = detectStructuredBlock(f.result, false);
      if (resInfo.isCode) {
        html += "<div class=\"trace-sec\"><span class=\"trace-sec-label\">Result</span>" + renderCodePanelHTML(resInfo, "trace-code-panel", "trace-code", activeTerms, entryPins, index, "result", "") + (f.result_deferred ? renderDeferredBarHTML(f.id, "output", f.result_bytes) : "") + "</div>";
      } else {
        html += "<div class=\"trace-sec\"><span class=\"trace-sec-label\">Result</span><div class=\"trace-result md-body\" data-trace-field=\"result\">" + renderMarkdownHTML(f.result, activeTerms, entryPins, index, "result") + "</div>" + (f.result_deferred ? renderDeferredBarHTML(f.id, "output", f.result_bytes) : "") + "</div>";
      }
    }
    if (!mainText && !f.args && !f.result) {
      html += "<p class=\"muted trace-empty\">" + escapeText(f.harness ? ("Session active (" + f.harness + ")") : "Telemetry event recorded") + "</p>";
    }
    var telemetryIdx = Array.isArray(frames) ? frames.indexOf(f) : -1;
    if (shouldShowAskUpsellForFrame(f, telemetryIdx)) {
      html += renderAskUpsellHTML(false);
    }
    return html;
  }
  function setDrawTools(on, allowPin) {
    if (!on && (tool === "pen" || tool === "arrow" || tool === "rect")) {
      tool = "select";
    }
    document.querySelectorAll("[data-tool]").forEach(function (btn) {
      var name = btn.getAttribute("data-tool");
      var draw = name === "pen" || name === "arrow" || name === "rect";
      if (name === "pin") {
        btn.disabled = allowPin === false;
        btn.title = on ? "Pin comment on image" : "Select text to comment";
      } else {
        btn.disabled = !on && draw;
      }
      btn.setAttribute("aria-pressed", name === tool ? "true" : "false");
    });
  }
  function formatElement(el) {
    if (!el) return "";
    var kind = el.role || (el.tag ? String(el.tag).toLowerCase() : "");
    if (el.type && el.type !== kind) kind = kind ? (kind + " (" + el.type + ")") : el.type;
    var parts = [];
    if (kind) parts.push("<code>" + highlightHTML(kind, activeTerms) + "</code>");
    if (el.name) parts.push(highlightHTML(el.name, activeTerms));
    return parts.join(" ");
  }
  function renderAgentNote(f, opts) {
    if (!agentNoteCard) return;
    var preserveOpen = !!(opts && opts.preserveOpen);
    var noteText = trimStr((f && f.description) || (doc && doc.agent_note) || "");
    var hasNote = noteText.length > 0;
    agentNoteCard.classList.toggle("has-note", hasNote);
    if (agentNoteBadge) agentNoteBadge.textContent = hasNote ? "From agent" : "None";
    if (agentNoteTextEl) {
      agentNoteTextEl.hidden = !hasNote;
      agentNoteTextEl.innerHTML = hasNote ? highlightHTML(noteText, activeTerms) : "";
    }
    if (agentNoteHintEl) agentNoteHintEl.hidden = !hasNote;
    if (agentNoteEmptyEl) agentNoteEmptyEl.hidden = hasNote;
    if (hasNote) {
      if (!preserveOpen || !lastRenderedAgentNote) agentNoteCard.open = true;
    } else if (!preserveOpen) {
      agentNoteCard.open = false;
    }
    lastRenderedAgentNote = noteText;
  }
  function meta(f) {
    var rt = resolveRunTags();
    var hostVal = (f && f.hostname) || rt.hostname || "";
    var modelVal = (f && f.model) || rt.model || "";
    var harnessVal = (f && f.harness) || rt.harness || "";
    var hostRow = ["hostname", hostVal ? ("<a class=\"meta-filter-link\" href=\"" + escapeAttr(buildFilterNavURL("runs", {hostname: hostVal})) + "\" title=\"" + escapeAttr("Filter runs by host: " + hostVal) + "\"><code>" + highlightHTML(hostVal, activeTerms) + "</code></a>") : ""];
    var modelRow = ["model", modelVal ? ("<a class=\"meta-filter-link\" href=\"" + escapeAttr(buildFilterNavURL("runs", {model: modelVal})) + "\" title=\"" + escapeAttr("Filter runs by model: " + modelVal) + "\"><code>" + highlightHTML(modelVal, activeTerms) + "</code></a>") : ""];
    var harnessRow = ["harness", harnessVal ? ("<a class=\"meta-filter-link\" href=\"" + escapeAttr(buildFilterNavURL("runs", {harness: harnessVal})) + "\" title=\"" + escapeAttr("Filter runs by harness: " + harnessVal) + "\"><code>" + highlightHTML(harnessVal, activeTerms) + "</code></a>") : ""];
    var rows = !f ? [
      modelRow,
      harnessRow,
      hostRow,
      ["source", highlightHTML(doc.source || "", activeTerms)]
    ] : f.kind === "command" ? [
      ["command", "<code>" + highlightHTML(f.command || "", activeTerms) + "</code>"],
      ["cwd", highlightHTML(f.cwd || "", activeTerms)],
      ["shell", highlightHTML(f.shell || "", activeTerms)],
      modelRow,
      harnessRow,
      hostRow,
      ["exit", f.exit_code == null ? "" : escapeText(String(f.exit_code))],
      ["duration", durationText(f.duration_ms)],
      ["note", (f.annotations && f.annotations.comment) ? highlightHTML(f.annotations.comment, activeTerms) : ""],
      ["time", formatTime(f.ts)]
    ] : f.kind === "telemetry" ? [
      ["event", "<code>" + highlightHTML(f.event_kind || "event", activeTerms) + "</code>"],
      ["tool", f.tool_name ? "<code>" + highlightHTML(f.tool_name, activeTerms) + "</code>" : ""],
      modelRow,
      harnessRow,
      hostRow,
      ["tokens", tokenBreakdownText(f) ? escapeText(tokenBreakdownText(f)) : ""],
      ["step tokens", stepTokens.total_tokens > 0 ? escapeText(tokenBreakdownText(stepTokens)) : ""],
      ["status", (f.status && String(f.status).toUpperCase() !== "STATUS_CODE_UNSET") ? highlightHTML(f.status, activeTerms) : ""],
      ["duration", durationText(f.duration_ms)],
      ["flags", [f.redacted ? "redacted" : "", f.truncated ? "truncated" : ""].filter(Boolean).join(", ")],
      ["time", formatTime(f.ts)]
    ] : f.artifact ? [
      ["artifact", "<code>" + highlightHTML(f.artifact.name || f.window_title || "", activeTerms) + "</code>"],
      ["type", highlightHTML(artifactKindLabel(f.artifact), activeTerms)],
      ["page", f.artifact.pages > 1 ? escapeText(String(f.artifact.page) + " of " + String(f.artifact.pages)) : ""],
      modelRow,
      harnessRow,
      hostRow,
      ["note", (f.annotations && f.annotations.comment) ? highlightHTML(f.annotations.comment, activeTerms) : ""],
      ["time", formatTime(f.ts)]
    ] : [
      ["trigger", highlightHTML(f.trigger || "", activeTerms)],
      ["window", highlightHTML(f.window_title || "", activeTerms)],
      ["app", highlightHTML(f.app || "", activeTerms)],
      ["url", f.url ? ("<button type=\"button\" class=\"link text-url\" data-url=\"" + escapeAttr(f.url) + "\">" + highlightHTML(f.url, activeTerms) + "</button>") : ""],
      modelRow,
      harnessRow,
      hostRow,
      ["element", formatElement(f.element)],
      ["key", highlightHTML(f.key_category || "", activeTerms)],
      ["source", highlightHTML(f.source || doc.source || "", activeTerms)],
      ["button", f.button == null ? "" : escapeText(String(f.button))],
      ["note", (f.annotations && f.annotations.comment) ? highlightHTML(f.annotations.comment, activeTerms) : ""],
      ["time", formatTime(f.ts)]
    ];
    var repoVal = doc.git_repo ? (doc.git_branch ? (doc.git_repo + "@" + doc.git_branch) : doc.git_repo) : (doc.git_branch || "");
    var agentVal = doc.agent_name ? (doc.agent_role ? (doc.agent_name + " (" + doc.agent_role + ")") : doc.agent_name) : (doc.agent_role || "");
    if (doc.session_title || doc.session_id) {
      rows.push(["session", "<a href=\"/app/sessions/" + escapeAttr(encodeURIComponent(doc.session_id || ("run:" + doc.run_id))) + "\">" + escapeText(doc.session_title || doc.session_id) + "</a>"]);
    }
    if (doc.conversation_id && doc.conversation_id !== doc.session_id) {
      rows.push(["conversation", "<code>" + escapeText(doc.conversation_id) + "</code>"]);
    }
    if (agentVal) {
      rows.push(["agent", "<code>" + escapeText(agentVal) + "</code>"]);
    }
    if (doc.killed) {
      rows.push(["killed", "<span class=\"chip chip-killed chip-compact\">true</span>"]);
    }
    if (repoVal) {
      var repoTarget = (doc.session_id || (doc.session && doc.session.length > 1)) ? "sessions" : "runs";
      rows.push(["repo", "<a class=\"meta-filter-link\" href=\"" + escapeAttr(buildFilterNavURL(repoTarget, {q: doc.git_repo || doc.git_branch})) + "\"><code>" + escapeText(repoVal) + "</code></a>"]);
    }
    if (doc.workspace) {
      rows.push(["workspace", "<code>" + escapeText(doc.workspace) + "</code>"]);
    }
    if (f && f.kind === "telemetry" && f.event_kind === "security_gate") {
      var sgMeta = parseSecurityGateMeta(f);
      if (sgMeta) {
        var wtBits = [];
        if (sgMeta.upvotes > 0) wtBits.push("👍 " + sgMeta.upvotes + " → ASK");
        if (sgMeta.downvotes > 0) wtBits.push("👎 " + sgMeta.downvotes + " remove");
        wtBits.push("<a href=\"/app/watchtower#alerts\">Watchtower Alerts →</a>");
        rows.push(["watchtower", wtBits.join(" · ")]);
      }
    }
    document.getElementById("meta").innerHTML = rows.filter(function (r) { return r[1]; }).map(function (r) {
      return "<dt>" + r[0] + "</dt><dd>" + r[1] + "</dd>";
    }).join("");
  }
  document.getElementById("meta").addEventListener("click", function (ev) {
    var btn = ev.target && ev.target.closest ? ev.target.closest("button.link") : null;
    if (!btn) return;
    var url = btn.getAttribute("data-url");
    if (url) window.open(url, "_blank", "noopener,noreferrer");
  });
  function drawStroke(s) {
    ctx.strokeStyle = s.color || color;
    ctx.fillStyle = s.color || color;
    ctx.lineWidth = 2;
    var m = stageContentMetrics();
    var W = ink.width, H = m.contentH;
    if (s.tool === "pen" && s.points && s.points.length) {
      ctx.beginPath();
      s.points.forEach(function (p, i) {
        var x = p[0] * W, y = p[1] * H;
        if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
      });
      ctx.stroke();
    } else if (s.tool === "arrow") {
      var x1 = s.x * W, y1 = s.y * H, x2 = s.x2 * W, y2 = s.y2 * H;
      ctx.beginPath(); ctx.moveTo(x1, y1); ctx.lineTo(x2, y2); ctx.stroke();
      var a = Math.atan2(y2 - y1, x2 - x1);
      ctx.beginPath();
      ctx.moveTo(x2, y2);
      ctx.lineTo(x2 - 10 * Math.cos(a - 0.4), y2 - 10 * Math.sin(a - 0.4));
      ctx.lineTo(x2 - 10 * Math.cos(a + 0.4), y2 - 10 * Math.sin(a + 0.4));
      ctx.closePath(); ctx.fill();
    } else if (s.tool === "rect") {
      ctx.strokeRect(s.x * W, s.y * H, s.w * W, s.h * H);
    } else if (s.tool === "text") {
      var px = Math.max(12, (s.size || 0.045) * H);
      ctx.font = px + "px sans-serif";
      ctx.fillText(s.text || "", s.x * W, s.y * H);
    }
  }
  function clamp01(v) { return Math.max(0, Math.min(1, v)); }
  function newID() {
    var alphabet = "abcdefghijklmnopqrstuvwxyz0123456789";
    var s = "";
    for (var i = 0; i < 16; i++) s += alphabet.charAt(Math.floor(Math.random() * alphabet.length));
    return s;
  }
  function strokeBox(s) {
    if (!s) return {x: 0, y: 0, w: 0.02, h: 0.02};
    if (s.tool === "pen" && s.points && s.points.length) {
      var minx = 1, miny = 1, maxx = 0, maxy = 0;
      s.points.forEach(function (p) {
        minx = Math.min(minx, p[0]); miny = Math.min(miny, p[1]);
        maxx = Math.max(maxx, p[0]); maxy = Math.max(maxy, p[1]);
      });
      return {x: minx, y: miny, w: Math.max(0.01, maxx - minx), h: Math.max(0.01, maxy - miny)};
    }
    if (s.tool === "arrow") {
      return {x: Math.min(s.x, s.x2), y: Math.min(s.y, s.y2), w: Math.max(0.01, Math.abs(s.x2 - s.x)), h: Math.max(0.01, Math.abs(s.y2 - s.y))};
    }
    if (s.tool === "rect") return {x: s.x, y: s.y, w: Math.max(0.01, s.w || 0), h: Math.max(0.01, s.h || 0)};
    var m = stageContentMetrics();
    var W = Math.max(1, ink.width || 640);
    var H = Math.max(1, m.contentH || 360);
    var size = s.size || 0.045;
    var px = Math.max(12, size * H);
    var measuredW = 0;
    try {
      ctx.save();
      ctx.font = px + "px sans-serif";
      measuredW = ctx.measureText(s.text || " ").width / W;
      ctx.restore();
    } catch (e) {}
    var hNorm = Math.max(size, px / H);
    var wNorm = measuredW > 0 ? Math.min(0.95, Math.max(0.04, measuredW)) : Math.min(0.6, Math.max(0.08, ((s.text || " ").length) * size * 0.45));
    return {x: s.x, y: Math.max(0, s.y - hNorm), w: wNorm, h: hNorm};
  }
  function near(p, x, y) {
    var m = stageContentMetrics();
    var dx = (p[0] - x) * (ink.width || 1), dy = (p[1] - y) * m.contentH;
    return dx * dx + dy * dy <= 16 * 16;
  }
  function distToSegmentSqPx(px, py, x1, y1, x2, y2) {
    var vx = x2 - x1, vy = y2 - y1;
    var len2 = vx * vx + vy * vy;
    if (len2 <= 0.0001) {
      var dx0 = px - x1, dy0 = py - y1;
      return dx0 * dx0 + dy0 * dy0;
    }
    var t = ((px - x1) * vx + (py - y1) * vy) / len2;
    t = Math.max(0, Math.min(1, t));
    var dx = px - (x1 + t * vx), dy = py - (y1 + t * vy);
    return dx * dx + dy * dy;
  }
  function hitHandle(s, p) {
    if (!s) return "";
    if (s.tool === "arrow") {
      if (near(p, s.x, s.y)) return "start";
      if (near(p, s.x2, s.y2)) return "end";
      return "";
    }
    var b = strokeBox(s);
    var corners = [["nw", b.x, b.y], ["ne", b.x + b.w, b.y], ["sw", b.x, b.y + b.h], ["se", b.x + b.w, b.y + b.h]];
    for (var i = 0; i < corners.length; i++) if (near(p, corners[i][1], corners[i][2])) return corners[i][0];
    return "";
  }
  function hitStroke(s, p) {
    if (!s) return false;
    var m = stageContentMetrics();
    var W = Math.max(1, ink.width || 1);
    var H = Math.max(1, m.contentH || 1);
    var px = p[0] * W, py = p[1] * H;
    if (s.tool === "arrow") {
      if (distToSegmentSqPx(px, py, s.x * W, s.y * H, s.x2 * W, s.y2 * H) <= 14 * 14) return true;
    } else if (s.tool === "pen" && s.points && s.points.length) {
      for (var k = 1; k < s.points.length; k++) {
        if (distToSegmentSqPx(px, py, s.points[k - 1][0] * W, s.points[k - 1][1] * H, s.points[k][0] * W, s.points[k][1] * H) <= 14 * 14) return true;
      }
    }
    var b = strokeBox(s);
    var padX = 12 / W;
    var padY = 12 / H;
    return p[0] >= b.x - padX && p[0] <= b.x + b.w + padX && p[1] >= b.y - padY && p[1] <= b.y + b.h + padY;
  }
  function hitPinAtEvent(ev, p) {
    var layer = document.getElementById("pinlayer");
    if (layer && ev && typeof ev.clientX === "number" && typeof ev.clientY === "number") {
      var marks = layer.querySelectorAll(".pin[data-pin-index]");
      for (var m = marks.length - 1; m >= 0; m--) {
        var el = marks[m];
        var idx = Number(el.getAttribute("data-pin-index"));
        var dotEl = el.querySelector(".dot");
        var bubEl = el.querySelector(".bubble");
        if (dotEl) {
          var dr = dotEl.getBoundingClientRect();
          if (ev.clientX >= dr.left - 4 && ev.clientX <= dr.right + 4 && ev.clientY >= dr.top - 4 && ev.clientY <= dr.bottom + 4) return idx;
        }
        if (bubEl) {
          var br = bubEl.getBoundingClientRect();
          if (ev.clientX >= br.left - 2 && ev.clientX <= br.right + 2 && ev.clientY >= br.top - 2 && ev.clientY <= br.bottom + 2) return idx;
        }
      }
    }
    for (var i = pins.length - 1; i >= 0; i--) {
      if (near(p, pins[i].x, pins[i].y)) return i;
    }
    return -1;
  }
  function syncDeleteBtn() {
    if (!deleteBtn) return;
    deleteBtn.classList.toggle("has-selection", !!selected);
    if (selected) {
      deleteBtn.title = selected.kind === "pin" ? "Delete selected comment (Delete)" : "Delete selected shape (Delete)";
    } else {
      deleteBtn.title = "Select a comment or shape to delete";
    }
  }
  function translateStroke(s, dx, dy) {
    if (s.points) s.points = s.points.map(function (p) { return [clamp01(p[0] + dx), clamp01(p[1] + dy)]; });
    if (typeof s.x === "number") s.x = clamp01(s.x + dx);
    if (typeof s.y === "number") s.y = clamp01(s.y + dy);
    if (typeof s.x2 === "number") s.x2 = clamp01(s.x2 + dx);
    if (typeof s.y2 === "number") s.y2 = clamp01(s.y2 + dy);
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
    var nb = {x: Math.min(x1, x2), y: Math.min(y1, y2), w: Math.max(0.01, Math.abs(x2 - x1)), h: Math.max(0.01, Math.abs(y2 - y1))};
    if (s.tool === "rect") { s.x = nb.x; s.y = nb.y; s.w = nb.w; s.h = nb.h; return s; }
    if (s.tool === "text") { s.x = nb.x; s.y = nb.y + nb.h; s.size = Math.max(0.02, Math.min(0.25, nb.h)); return s; }
    if (s.points) {
      s.points = origin.points.map(function (pt) {
        var nx = b.w ? nb.x + (pt[0] - b.x) / b.w * nb.w : nb.x;
        var ny = b.h ? nb.y + (pt[1] - b.y) / b.h * nb.h : nb.y;
        return [clamp01(nx), clamp01(ny)];
      });
    }
    return s;
  }
  // One formatter each: toLocaleString with options builds a new one per call.
  var shortDateFmt, shortClockFmt;
  function shortDate(ts) {
    if (!ts) return "";
    var d = new Date(ts);
    if (isNaN(d.getTime())) return ts;
    if (!shortDateFmt) shortDateFmt = new Intl.DateTimeFormat(undefined, {month:"short", day:"numeric", hour:"2-digit", minute:"2-digit"});
    return shortDateFmt.format(d);
  }
  function shortClock(ts) {
    if (!ts) return "";
    var d = new Date(ts);
    if (isNaN(d.getTime())) return ts;
    if (!shortClockFmt) shortClockFmt = new Intl.DateTimeFormat(undefined, {hour:"2-digit", minute:"2-digit", second:"2-digit"});
    return shortClockFmt.format(d);
  }
  function shapeLabel(s, idx) {
    if (!s) return "Shape #" + (idx + 1);
    if (s.tool === "text") return "Text: \"" + (s.text || "") + "\"";
    if (s.tool === "rect") return "Rectangle #" + (idx + 1);
    if (s.tool === "arrow") return "Arrow #" + (idx + 1);
    if (s.tool === "pen") return "Pen drawing #" + (idx + 1);
    return String(s.tool || "Shape") + " #" + (idx + 1);
  }
  function momentPinsRef(mIdx) {
    if (mIdx === -1) return promptAnn.notes;
    if (mIdx === index && shownOnce) return pins;
    var f = frames[mIdx];
    if (!f) return [];
    if (!f.annotations) f.annotations = cloneAnnotationObj(null, f.seq);
    return f.annotations.notes;
  }
  function momentStrokesRef(mIdx) {
    if (mIdx === -1) return promptAnn.strokes;
    if (mIdx === index && shownOnce) return strokes;
    var f = frames[mIdx];
    if (!f) return [];
    if (!f.annotations) f.annotations = cloneAnnotationObj(null, f.seq);
    return f.annotations.strokes;
  }
  function isSelectedAnn(mIdx, kind, itemIdx) {
    if (!selected || selected.kind !== kind || selected.i !== itemIdx) return false;
    var selM = selected.mIdx == null ? index : selected.mIdx;
    return selM === mIdx;
  }
  function deleteMomentPin(mIdx, i) {
    if (!doc.can_write) return;
    var arr = momentPinsRef(mIdx);
    if (!arr || i < 0 || i >= arr.length) return;
    arr.splice(i, 1);
    var selM = selected ? (selected.mIdx == null ? index : selected.mIdx) : -999;
    if (selected && selected.kind === "pin" && selM === mIdx) {
      if (selected.i === i) selected = null;
      else if (selected.i > i) selected = {kind: "pin", i: selected.i - 1, mIdx: mIdx};
    }
    api.pins = pins;
    api.selected = selected;
    if (mIdx === index) dirty = true;
    draw();
    refreshStageTextQuotes();
    renderPins();
    syncDeleteBtn();
    renderPromptSurface();
    refreshActiveModeViews();
    enqueueSave(mIdx);
  }
  function deleteMomentStroke(mIdx, j) {
    if (!doc.can_write) return;
    var arr = momentStrokesRef(mIdx);
    if (!arr || j < 0 || j >= arr.length) return;
    arr.splice(j, 1);
    var selM = selected ? (selected.mIdx == null ? index : selected.mIdx) : -999;
    if (selected && selected.kind === "stroke" && selM === mIdx) {
      if (selected.i === j) selected = null;
      else if (selected.i > j) selected = {kind: "stroke", i: selected.i - 1, mIdx: mIdx};
    }
    api.strokes = strokes;
    api.selected = selected;
    if (mIdx === index) dirty = true;
    draw();
    renderPins();
    syncDeleteBtn();
    renderPromptSurface();
    refreshActiveModeViews();
    enqueueSave(mIdx);
  }
  function deletePinAt(i) { deleteMomentPin(index, i); }
  function deleteStrokeAt(j) { deleteMomentStroke(index, j); }
  function renderPins() {
    var ul = document.getElementById("pinlist");
    var pc = document.getElementById("pincount");
    var sec = document.getElementById("pinsec");
    var allItems = [];
    function collectFrom(mIdx, prefix) {
      var pArr = momentPinsRef(mIdx) || [];
      var sArr = momentStrokesRef(mIdx) || [];
      pArr.forEach(function (pin, i) {
        allItems.push({mIdx: mIdx, kind: "pin", i: i, pin: pin, prefix: prefix});
      });
      sArr.forEach(function (s, j) {
        allItems.push({mIdx: mIdx, kind: "stroke", i: j, stroke: s, prefix: prefix});
      });
    }
    collectFrom(-1, "Prompt · ");
    frames.forEach(function (_f, mIdx) {
      var pfx = frames.length > 1 ? ("M" + String(mIdx + 1).padStart(2, "0") + " · ") : "";
      collectFrom(mIdx, pfx);
    });
    var totalItems = allItems.length;
    if (pc) pc.textContent = String(totalItems);
    if (sec) sec.hidden = !doc.can_write && totalItems === 0;
    if (frames.length) refreshMarkerComments(index);
    syncTopFiltersUI();
    updateModeSummary();
    renderEventFilters();
    if (shownOnce && frames.length && isInteractionFilterActive()) {
      if (playing && !momentMatchesPlayerFilter(index)) {
        var nearPinPlay = nearestAllowedMomentIndex(index);
        if (nearPinPlay >= 0) show(nearPinPlay, {instant: true, preserveStepPin: true});
        else pause();
      }
      syncScrubReadout();
      syncMarkerCurrent();
      refreshPlay();
    }
    if (ul) {
      ul.textContent = "";
      if (!totalItems) {
        var none = document.createElement("li");
        none.className = "empty-row";
        none.textContent = isLiveWritable()
          ? "No comments or shapes — pins & text comments cause the running agent to react"
          : "No comments or shapes";
        ul.appendChild(none);
      }
      allItems.forEach(function (item) {
        var isSel = isSelectedAnn(item.mIdx, item.kind, item.i);
        var li = document.createElement("li");
        li.setAttribute("data-ann-kind", item.kind);
        li.setAttribute("data-ann-moment", String(item.mIdx));
        li.setAttribute("data-ann-index", String(item.i));
        if (isSel) li.className = "is-selected";
        var row = document.createElement("div");
        row.className = "ann-row";
        var btn = document.createElement("button");
        btn.type = "button";
        btn.className = "ann-select";
        if (item.kind === "stroke") {
          var sw = document.createElement("span");
          sw.className = "ann-swatch";
          sw.style.background = (item.stroke && item.stroke.color) || "#ff2a2a";
          btn.appendChild(sw);
        }
        var tag = document.createElement("span");
        tag.className = "ann-kind-tag";
        tag.textContent = item.prefix + (item.kind === "pin" ? ("Pin #" + (item.i + 1)) : "Shape");
        var txt = document.createElement("span");
        txt.textContent = item.kind === "pin" ? (item.pin.text || "") : shapeLabel(item.stroke, item.i);
        btn.appendChild(tag);
        btn.appendChild(txt);
        btn.addEventListener("click", function () {
          pause();
          if (item.mIdx >= 0 && item.mIdx !== index) {
            show(item.mIdx);
          }
          selected = {kind: item.kind, i: item.i, mIdx: item.mIdx};
          api.selected = selected;
          draw();
          refreshStageTextQuotes();
          renderPins();
          syncDeleteBtn();
          renderPromptSurface();
          refreshActiveModeViews();
        });
        row.appendChild(btn);
        if (doc.can_write) {
          var del = document.createElement("button");
          del.type = "button";
          del.className = "ann-del write-control";
          del.setAttribute("aria-label", "Delete " + (item.kind === "pin" ? "comment " : "shape ") + (item.i + 1));
          del.textContent = "Delete";
          del.addEventListener("click", function (ev) {
            ev.stopPropagation();
            if (item.kind === "pin") deleteMomentPin(item.mIdx, item.i);
            else deleteMomentStroke(item.mIdx, item.i);
          });
          row.appendChild(del);
        }
        li.appendChild(row);
        if (item.kind === "pin" && item.pin && item.pin.selected_text) {
          var qChip = document.createElement("div");
          qChip.className = "pin-quote-chip";
          qChip.textContent = "“" + item.pin.selected_text + "”";
          li.appendChild(qChip);
        }
        if (item.kind === "pin") {
          var meta = document.createElement("div");
          meta.className = "pin-meta";
          var when = shortDate(item.pin.created_at);
          meta.textContent = [item.pin.author || "", when].filter(Boolean).join(" · ");
          if (meta.textContent) li.appendChild(meta);
        }
        ul.appendChild(li);
      });
    }
    var layer = document.getElementById("pinlayer");
    if (!layer) return;
    layer.textContent = "";
    var m = stageContentMetrics();
    pins.forEach(function (pin, i) {
      if (m.isText && pin.selected_text) return;
      var px = Math.max(0, Math.min(1, pin.x));
      var py = Math.max(0, Math.min(1, pin.y));
      var topPct = m.isText ? (((py * m.contentH - m.scrollTop) / m.viewH) * 100) : (py * 100);
      var cls = ["pin"];
      if (isSelectedAnn(index, "pin", i)) cls.push("on");
      if (px > 0.6) cls.push("pin-end");
      if (py > 0.65) cls.push("pin-up");
      var mark = document.createElement("div");
      mark.className = cls.join(" ");
      mark.setAttribute("data-pin-index", String(i));
      mark.style.left = (px * 100) + "%";
      mark.style.top = topPct + "%";
      var dot = document.createElement("span");
      dot.className = "dot";
      dot.textContent = String(i + 1);
      var bubble = document.createElement("span");
      bubble.className = "bubble";
      var bTxt = document.createElement("span");
      bTxt.textContent = pin.text || "";
      bubble.appendChild(bTxt);
      if (doc.can_write) {
        var pDel = document.createElement("button");
        pDel.type = "button";
        pDel.className = "pin-del write-control";
        pDel.setAttribute("aria-label", "Delete comment " + (i + 1));
        pDel.title = "Delete comment";
        pDel.textContent = "×";
        pDel.addEventListener("click", function (ev) {
          ev.stopPropagation();
          deletePinAt(i);
        });
        bubble.appendChild(pDel);
      }
      mark.appendChild(dot);
      mark.appendChild(bubble);
      layer.appendChild(mark);
    });
  }
  function artifactKindLabel(a) {
    if (!a) return "";
    return a.kind === "markdown" ? "Markdown" : "Image";
  }
  function renderChips(f) {
    var host = document.getElementById("chips");
    if (!host) return;
    host.textContent = "";
    var rt = resolveRunTags();
    var hostName = (f && f.hostname) || rt.hostname || "";
    var harnessName = (f && f.harness) || rt.harness || "";
    var modelName = (f && f.model) || rt.model || "";
    var pairs = !f ? [["Harness", harnessName], ["Model", modelName], ["Host", hostName]] : (f.kind === "command" ? [["Harness", harnessName], ["Model", modelName], ["Host", hostName]] : (f.kind === "telemetry" ? [["Harness", harnessName], ["Model", modelName], ["Tool", f.tool_name], ["Host", hostName]] : (f.artifact ? [["Artifact", f.artifact.name || f.window_title], ["Type", artifactKindLabel(f.artifact)], ["Page", f.artifact.pages > 1 ? (f.artifact.page + " / " + f.artifact.pages) : ""], ["Harness", harnessName], ["Model", modelName], ["Host", hostName]] : [["App", f.app], ["Window", f.window_title], ["URL", f.url], ["Harness", harnessName], ["Model", modelName], ["Host", hostName]])));
    pairs.forEach(function (pair) {
      if (!pair[1]) return;
      var filterHref = "";
      var filterTitle = "";
      if (pair[0] === "Harness") {
        filterHref = buildFilterNavURL("runs", {harness: pair[1]});
        filterTitle = "Filter runs by harness: " + pair[1];
      } else if (pair[0] === "Model") {
        filterHref = buildFilterNavURL("runs", {model: pair[1]});
        filterTitle = "Filter runs by model: " + pair[1];
      } else if (pair[0] === "Host") {
        filterHref = buildFilterNavURL("runs", {hostname: pair[1]});
        filterTitle = "Filter runs by host: " + pair[1];
      }
      var chip = document.createElement(filterHref ? "a" : "span");
      chip.className = filterHref ? "chip chip-tag-link" : "chip";
      if (filterHref) {
        chip.href = filterHref;
        chip.title = filterTitle;
      }
      var name = document.createElement("b");
      name.textContent = pair[0];
      chip.appendChild(name);
      if (pair[0] === "URL") {
        var link = document.createElement("button");
        link.type = "button";
        link.className = "link";
        link.setAttribute("data-url", pair[1]);
        link.textContent = pair[1];
        link.addEventListener("click", function () {
          window.open(pair[1], "_blank", "noopener,noreferrer");
        });
        chip.appendChild(link);
      } else {
        var value = document.createElement("span");
        value.textContent = pair[1];
        chip.appendChild(value);
      }
      host.appendChild(chip);
    });
  }
  function scrollContainerToChild(container, child) {
    if (!container || !child) return;
    var cRect = container.getBoundingClientRect();
    var eRect = child.getBoundingClientRect();
    if (!cRect.height) return;
    var relTop = eRect.top - cRect.top + container.scrollTop;
    var target;
    if (eRect.height >= cRect.height * 0.85) {
      target = Math.max(0, relTop - 12);
    } else {
      target = Math.max(0, relTop - Math.max(12, (cRect.height - eRect.height) * 0.35));
    }
    var maxScroll = Math.max(0, container.scrollHeight - container.clientHeight);
    if (target > maxScroll) target = maxScroll;
    if (Math.abs(container.scrollTop - target) >= 1) {
      container.scrollTop = target;
    }
    if (container.scrollWidth > container.clientWidth + 2) {
      var relLeft = eRect.left - cRect.left + container.scrollLeft;
      var maxLeft = Math.max(0, container.scrollWidth - container.clientWidth);
      var targetLeft = eRect.width >= cRect.width * 0.9 ? Math.max(0, relLeft - 12) : Math.max(0, relLeft - (cRect.width - eRect.width) / 2);
      container.scrollLeft = Math.min(maxLeft, targetLeft);
    }
  }
  var textRendered = false;
  var textDirty = false;
  var ctxRendered = false;
  var ctxDirty = false;
  var ctxZoom1x = false;
  var previewRendered = false;
  var previewDirty = false;
  var activeInlinePop = null;

  function closeInlinePinPop() {
    if (activeInlinePop && activeInlinePop.parentElement) {
      activeInlinePop.parentElement.removeChild(activeInlinePop);
    }
    activeInlinePop = null;
  }

  function svgStrokeElement(ns, s, idx, isSelected) {
    var col = s.color || "#ff2a2a";
    var g = document.createElementNS(ns, "g");
    if (idx != null) g.setAttribute("data-stroke-idx", String(idx));
    if (s.tool === "pen" && s.points && s.points.length) {
      var d = s.points.map(function (pt, pi) {
        return (pi === 0 ? "M " : "L ") + (pt[0] * 1000).toFixed(1) + " " + (pt[1] * 1000).toFixed(1);
      }).join(" ");
      var path = document.createElementNS(ns, "path");
      path.setAttribute("d", d);
      path.setAttribute("fill", "none");
      path.setAttribute("stroke", col);
      path.setAttribute("stroke-width", isSelected ? "3.5" : "2.2");
      path.setAttribute("vector-effect", "non-scaling-stroke");
      if (idx != null) path.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(path);
    } else if (s.tool === "arrow") {
      var x1 = s.x * 1000, y1 = s.y * 1000, x2 = s.x2 * 1000, y2 = s.y2 * 1000;
      var ln = document.createElementNS(ns, "line");
      ln.setAttribute("x1", x1.toFixed(1));
      ln.setAttribute("y1", y1.toFixed(1));
      ln.setAttribute("x2", x2.toFixed(1));
      ln.setAttribute("y2", y2.toFixed(1));
      ln.setAttribute("stroke", col);
      ln.setAttribute("stroke-width", isSelected ? "3.5" : "2.2");
      ln.setAttribute("vector-effect", "non-scaling-stroke");
      if (idx != null) ln.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(ln);
      var ang = Math.atan2(y2 - y1, x2 - x1);
      var headLen = 22;
      var poly = document.createElementNS(ns, "polygon");
      poly.setAttribute("points", [
        x2.toFixed(1) + "," + y2.toFixed(1),
        (x2 - headLen * Math.cos(ang - 0.42)).toFixed(1) + "," + (y2 - headLen * Math.sin(ang - 0.42)).toFixed(1),
        (x2 - headLen * Math.cos(ang + 0.42)).toFixed(1) + "," + (y2 - headLen * Math.sin(ang + 0.42)).toFixed(1)
      ].join(" "));
      poly.setAttribute("fill", col);
      if (idx != null) poly.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(poly);
    } else if (s.tool === "rect") {
      var rx = Math.min(s.x, s.x + (s.w || 0)) * 1000;
      var ry = Math.min(s.y, s.y + (s.h || 0)) * 1000;
      var rw = Math.abs(s.w || 0) * 1000;
      var rh = Math.abs(s.h || 0) * 1000;
      var rc = document.createElementNS(ns, "rect");
      rc.setAttribute("x", rx.toFixed(1));
      rc.setAttribute("y", ry.toFixed(1));
      rc.setAttribute("width", Math.max(2, rw).toFixed(1));
      rc.setAttribute("height", Math.max(2, rh).toFixed(1));
      rc.setAttribute("fill", isSelected ? "rgba(240,193,74,0.08)" : "rgba(0,0,0,0)");
      rc.setAttribute("stroke", col);
      rc.setAttribute("stroke-width", isSelected ? "3.5" : "2.2");
      rc.setAttribute("vector-effect", "non-scaling-stroke");
      if (idx != null) rc.setAttribute("data-stroke-idx", String(idx));
      g.appendChild(rc);
    } else if (s.tool === "text") {
      var tx = document.createElementNS(ns, "text");
      tx.setAttribute("x", (s.x * 1000).toFixed(1));
      tx.setAttribute("y", (s.y * 1000).toFixed(1));
      tx.setAttribute("fill", col);
      tx.setAttribute("font-size", String(Math.round(Math.max(28, (s.size || 0.045) * 1000))));
      tx.setAttribute("font-family", "sans-serif");
      tx.setAttribute("font-weight", "600");
      if (idx != null) tx.setAttribute("data-stroke-idx", String(idx));
      tx.textContent = s.text || "";
      g.appendChild(tx);
    }
    return g;
  }

  function appendFrameClickMarkerSVG(ns, svg, f) {
    if (!f || f.kind !== "frame" || (f.trigger !== "click" && f.trigger !== "key")) return;
    var sw = f.width || (f.monitor && f.monitor.w) || doc.screen_w || 1600;
    var sh = f.height || (f.monitor && f.monitor.h) || doc.screen_h || 1000;
    if (!(sw > 0 && sh > 0)) return;
    var cx = Math.max(0, Math.min(sw - 1, Number(f.x) || 0)) / sw * 1000;
    var cy = Math.max(0, Math.min(sh - 1, Number(f.y) || 0)) / sh * 1000;
    var ry = 16;
    var rx = Math.max(4, Math.min(60, ry * (sh / sw)));
    if (f.trigger === "click") {
      var c = document.createElementNS(ns, "ellipse");
      c.setAttribute("cx", cx.toFixed(1));
      c.setAttribute("cy", cy.toFixed(1));
      c.setAttribute("rx", rx.toFixed(1));
      c.setAttribute("ry", ry.toFixed(1));
      c.setAttribute("fill", "none");
      c.setAttribute("stroke", "#f87171");
      c.setAttribute("stroke-width", "2");
      c.setAttribute("vector-effect", "non-scaling-stroke");
      svg.appendChild(c);
    } else if (f.trigger === "key") {
      var sq = document.createElementNS(ns, "rect");
      sq.setAttribute("x", (cx - rx * 0.85).toFixed(1));
      sq.setAttribute("y", (cy - ry * 0.85).toFixed(1));
      sq.setAttribute("width", (rx * 1.7).toFixed(1));
      sq.setAttribute("height", (ry * 1.7).toFixed(1));
      sq.setAttribute("fill", "none");
      sq.setAttribute("stroke", f.element ? "#93c5fd" : "#fbbf24");
      sq.setAttribute("stroke-width", "2");
      sq.setAttribute("vector-effect", "non-scaling-stroke");
      svg.appendChild(sq);
    }
  }

  function attachEntryAnnotationSurface(surfaceEl, tIdx) {
    if (!surfaceEl || tIdx < 0 || tIdx >= frames.length) return;
    var f = frames[tIdx];
    if (!f || f.kind !== "frame") {
      surfaceEl.classList.remove("entry-surface", "is-drawing-tool");
      Array.prototype.slice.call(surfaceEl.children).forEach(function (ch) {
        if (ch.classList && (ch.classList.contains("entry-ink-svg") || ch.classList.contains("entry-pins-overlay"))) {
          surfaceEl.removeChild(ch);
        }
      });
      return;
    }
    if (!f.annotations) f.annotations = cloneAnnotationObj(null, f.seq);
    Array.prototype.slice.call(surfaceEl.children).forEach(function (ch) {
      if (ch.classList && (ch.classList.contains("entry-ink-svg") || ch.classList.contains("entry-pins-overlay"))) {
        surfaceEl.removeChild(ch);
      }
    });
    surfaceEl.classList.add("entry-surface");
    surfaceEl.classList.toggle("is-drawing-tool", !!(doc.can_write && tool !== "select"));

    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "entry-ink-svg" + (tool === "select" ? " is-selectable" : ""));
    svg.setAttribute("viewBox", "0 0 1000 1000");
    svg.setAttribute("preserveAspectRatio", "none");
    if (f) appendFrameClickMarkerSVG(ns, svg, f);

    var entryStrokes = momentStrokesRef(tIdx) || [];
    var entryPins = momentPinsRef(tIdx) || [];
    entryStrokes.forEach(function (s, si) {
      var isSel = isSelectedAnn(tIdx, "stroke", si);
      var node = svgStrokeElement(ns, s, si, isSel);
      node.addEventListener("click", function (ev) {
        if (tool !== "select") return;
        ev.stopPropagation();
        pause();
        if (tIdx >= 0 && index !== tIdx) show(tIdx, {keepTextScroll: true, keepContextScroll: true});
        selected = {kind: "stroke", i: si, mIdx: tIdx};
        api.selected = selected;
        draw();
        renderPins();
        syncDeleteBtn();
        renderPromptSurface();
        refreshActiveModeViews();
      });
      svg.appendChild(node);
    });
    surfaceEl.appendChild(svg);
    surfaceEl._annSvg = svg;
    surfaceEl._annTargetIdx = tIdx;

    var pinWrap = document.createElement("div");
    pinWrap.className = "entry-pins-overlay";
    entryPins.forEach(function (pin, pi) {
      var pBtn = document.createElement("button");
      pBtn.type = "button";
      var isSel = isSelectedAnn(tIdx, "pin", pi);
      pBtn.className = "entry-pin-dot" + (isSel ? " is-selected" : "");
      pBtn.setAttribute("data-pin-idx", String(pi));
      pBtn.style.left = (clamp01(pin.x) * 100) + "%";
      pBtn.style.top = (clamp01(pin.y) * 100) + "%";
      pBtn.title = (pi + 1) + ". " + (pin.text || "");
      pBtn.textContent = String(pi + 1);
      pBtn.addEventListener("click", function (ev) {
        ev.stopPropagation();
        pause();
        if (tIdx >= 0 && index !== tIdx) show(tIdx, {keepTextScroll: true, keepContextScroll: true});
        selected = {kind: "pin", i: pi, mIdx: tIdx};
        api.selected = selected;
        draw();
        renderPins();
        syncDeleteBtn();
        renderPromptSurface();
        refreshActiveModeViews();
      });
      pinWrap.appendChild(pBtn);
    });
    surfaceEl.appendChild(pinWrap);

    if (!doc.can_write || surfaceEl._annBound) return;
    surfaceEl._annBound = true;
    var localDraft = null;
    var localDraftEl = null;
    function relPos(ev) {
      var r = surfaceEl.getBoundingClientRect();
      return [
        clamp01((ev.clientX - r.left) / (r.width || 1)),
        clamp01((ev.clientY - r.top) / (r.height || 1))
      ];
    }
    surfaceEl.addEventListener("pointerdown", function (ev) {
      if (!doc.can_write || tool === "select") return;
      if (ev.target && ev.target.closest && ev.target.closest("button, a, summary, textarea, input, .inline-pin-pop")) return;
      var curIdx = surfaceEl._annTargetIdx;
      ev.stopPropagation();
      pause();
      if (curIdx >= 0 && index !== curIdx) show(curIdx, {keepTextScroll: true, keepContextScroll: true});
      var p = relPos(ev);
      if (tool === "pin") {
        closeInlinePinPop();
        var livePin = isLiveWritable();
        var pop = document.createElement("div");
        pop.className = "inline-pin-pop";
        pop.style.left = Math.max(2, Math.min(55, p[0] * 100)) + "%";
        pop.style.top = Math.max(4, Math.min(livePin ? 60 : 68, p[1] * 100 + 4)) + "%";
        var liveBanner = document.createElement("div");
        liveBanner.className = "composer-live-note";
        liveBanner.hidden = !livePin;
        liveBanner.innerHTML = '<i class="run-dot" aria-hidden="true"></i><span>Running agent will react to this comment</span>';
        var ta = document.createElement("textarea");
        ta.placeholder = livePin ? "Comment — running agent will react…" : "Add pinned comment…";
        ta.maxLength = 2000;
        var acts = document.createElement("div");
        acts.className = "inline-pin-actions";
        var cancelBtn = document.createElement("button");
        cancelBtn.type = "button";
        cancelBtn.className = "ghost btn-xs";
        cancelBtn.textContent = "Cancel";
        var savePopBtn = document.createElement("button");
        savePopBtn.type = "button";
        savePopBtn.className = "btn-xs";
        savePopBtn.setAttribute("data-inline-pin-save", "1");
        savePopBtn.textContent = livePin ? "Pin & notify agent" : "Pin";
        var submitInline = function () {
          var val = trimStr(ta.value);
          if (!val) { closeInlinePinPop(); return; }
          if (curIdx >= 0 && index !== curIdx) show(curIdx, {keepTextScroll: true, keepContextScroll: true});
          var pDest = momentPinsRef(curIdx);
          pDest.push({id: newID(), author: doc.viewer || "", text: val, created_at: new Date().toISOString(), x: p[0], y: p[1]});
          selected = {kind: "pin", i: pDest.length - 1, mIdx: curIdx};
          api.strokes = strokes;
          api.pins = pins;
          api.selected = selected;
          closeInlinePinPop();
          if (curIdx === index) dirty = true;
          draw();
          renderPins();
          syncDeleteBtn();
          renderPromptSurface();
          refreshActiveModeViews();
          enqueueSave(curIdx);
        };
        cancelBtn.addEventListener("click", function (e2) { e2.stopPropagation(); closeInlinePinPop(); });
        savePopBtn.addEventListener("click", function (e2) { e2.stopPropagation(); submitInline(); });
        ta.addEventListener("keydown", function (ke) {
          if (ke.key === "Escape") { ke.preventDefault(); closeInlinePinPop(); }
          else if (ke.key === "Enter" && !ke.shiftKey) { ke.preventDefault(); submitInline(); }
        });
        acts.appendChild(cancelBtn);
        acts.appendChild(savePopBtn);
        pop.appendChild(liveBanner);
        pop.appendChild(ta);
        pop.appendChild(acts);
        pop.addEventListener("click", function (e2) { e2.stopPropagation(); });
        surfaceEl.appendChild(pop);
        var surfW = surfaceEl.clientWidth || 260;
        var surfH = surfaceEl.clientHeight || 180;
        var popW = pop.offsetWidth || 236;
        var popH = pop.offsetHeight || 140;
        var maxPopLeft = Math.max(4, surfW - popW - 4);
        var maxPopTop = Math.max(4, surfH - popH - 4);
        pop.style.left = Math.round(Math.max(4, Math.min(maxPopLeft, p[0] * surfW))) + "px";
        pop.style.top = Math.round(Math.max(4, Math.min(maxPopTop, (p[1] + 0.04) * surfH))) + "px";
        activeInlinePop = pop;
        ta.focus();
        return;
      }
      try { surfaceEl.setPointerCapture(ev.pointerId); } catch (e) {}
      if (tool === "pen") localDraft = {tool: "pen", color: color, points: [p, p]};
      else localDraft = {tool: tool, color: color, x: p[0], y: p[1], x2: p[0], y2: p[1], w: 0, h: 0};
      var activeSvg = surfaceEl._annSvg || svg;
      localDraftEl = svgStrokeElement(ns, localDraft, null, false);
      activeSvg.appendChild(localDraftEl);
    });
    surfaceEl.addEventListener("pointermove", function (ev) {
      if (!localDraft) return;
      var q = relPos(ev);
      if (localDraft.tool === "pen") localDraft.points.push(q);
      else if (localDraft.tool === "rect") { localDraft.w = q[0] - localDraft.x; localDraft.h = q[1] - localDraft.y; }
      else { localDraft.x2 = q[0]; localDraft.y2 = q[1]; }
      var activeSvg = surfaceEl._annSvg || svg;
      if (localDraftEl && localDraftEl.parentNode === activeSvg) activeSvg.removeChild(localDraftEl);
      localDraftEl = svgStrokeElement(ns, localDraft, null, false);
      activeSvg.appendChild(localDraftEl);
    });
    surfaceEl.addEventListener("pointerup", function (ev) {
      if (!localDraft) return;
      var curIdx = surfaceEl._annTargetIdx;
      ev.stopPropagation();
      if (localDraft.tool === "rect" && localDraft.w < 0) { localDraft.x += localDraft.w; localDraft.w = -localDraft.w; }
      if (localDraft.tool === "rect" && localDraft.h < 0) { localDraft.y += localDraft.h; localDraft.h = -localDraft.h; }
      localDraft.id = newID();
      var committed = localDraft;
      localDraft = null;
      localDraftEl = null;
      if (curIdx >= 0 && index !== curIdx) show(curIdx, {keepTextScroll: true, keepContextScroll: true});
      var sDest = momentStrokesRef(curIdx);
      sDest.push(committed);
      selected = {kind: "stroke", i: sDest.length - 1, mIdx: curIdx};
      api.strokes = strokes;
      api.selected = selected;
      if (curIdx === index) dirty = true;
      draw();
      renderPins();
      syncDeleteBtn();
      renderPromptSurface();
      refreshActiveModeViews();
      enqueueSave(curIdx);
    });
  }

  function refreshStageTextQuotes() {
    if (!frames.length) return;
    var cur = frames[index];
    if (!cur) return;
    if (cur.kind === "command" && term && !term.hidden) {
      term.innerHTML = renderCommand(cur);
    } else if (cur.kind === "telemetry" && traceBox && !traceBox.hidden) {
      traceBox.innerHTML = renderTelemetry(cur);
    }
  }

  function renderPromptSurface() {
    var card = document.getElementById("promptcard");
    var promptBoxEl = document.getElementById("promptbox");
    var pt = document.getElementById("prompttext");
    var pList = document.getElementById("promptpins");
    if (!card || card.hidden) return;
    var text = doc.prompt || "";
    var pNotes = promptAnn.notes || [];
    if (promptBoxEl) promptBoxEl.hidden = !text && !pNotes.length;
    if (pt) {
      pt.hidden = !text;
      pt.setAttribute("data-trace-field", "prompt");
      if (text) renderMarkdownInto(pt, text, activeTerms, pNotes, -1, "prompt");
      else pt.textContent = "";
    }
    syncPromptClamp();
    if (!pList) return;
    pList.textContent = "";
    if (!pNotes.length) {
      pList.hidden = true;
      return;
    }
    pList.hidden = false;
    pNotes.forEach(function (pn, pi) {
      if (!pn || !pn.text) return;
      var li = document.createElement("li");
      var leftCol = document.createElement("div");
      leftCol.style.minWidth = "0";
      leftCol.style.flex = "1 1 auto";
      if (pn.selected_text) {
        var qc = document.createElement("div");
        qc.className = "pin-quote-chip";
        qc.textContent = "“" + pn.selected_text + "”";
        leftCol.appendChild(qc);
      }
      var body = document.createElement("div");
      body.style.marginTop = pn.selected_text ? "3px" : "0";
      body.textContent = pn.text;
      leftCol.appendChild(body);
      li.appendChild(leftCol);
      if (doc.can_write) {
        var dBtn = document.createElement("button");
        dBtn.type = "button";
        dBtn.className = "ann-del write-control";
        dBtn.textContent = "Delete";
        dBtn.addEventListener("click", function (ev) {
          ev.stopPropagation();
          deleteMomentPin(-1, pi);
        });
        li.appendChild(dBtn);
      }
      pList.appendChild(li);
    });
  }

  function refreshSurfaceCursors() {
    var drawingOn = !!(doc.can_write && tool !== "select");
    document.querySelectorAll(".entry-surface").forEach(function (el) {
      el.classList.toggle("is-drawing-tool", drawingOn);
    });
    document.querySelectorAll(".entry-ink-svg").forEach(function (el) {
      el.classList.toggle("is-selectable", tool === "select");
    });
  }

  function refreshActiveModeViews() {
    textDirty = true;
    ctxDirty = true;
    previewDirty = true;
    if (typeof syncEventFilterButtons === "function") syncEventFilterButtons();
    if (viewMode === "raw") renderTextList();
    else if (viewMode === "context") renderContextView();
    else if (viewMode === "preview") renderPreviewView();
  }

  function entryAccentKind(f) {
    if (!f) return "session";
    if (f.kind === "telemetry") {
      var tb = telemetryBadge(f.event_kind, f.status);
      return tb.err ? "error" : (f.event_kind || "session");
    }
    if (f.kind === "command") return (f.exit_code != null && f.exit_code !== 0) ? "error" : "command";
    if (f.artifact) return "artifact";
    if (f.trigger === "click") return "click";
    if (f.trigger === "key") return "key";
    if (f.trigger === "timer") return "timer";
    return "frame";
  }

  function createChevronSVG() {
    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "collapse-chevron");
    svg.setAttribute("viewBox", "0 0 12 12");
    svg.setAttribute("width", "12");
    svg.setAttribute("height", "12");
    svg.setAttribute("aria-hidden", "true");
    var path = document.createElementNS(ns, "path");
    path.setAttribute("d", "M4.25 2.5L8 6l-3.75 3.5");
    path.setAttribute("fill", "none");
    path.setAttribute("stroke", "currentColor");
    path.setAttribute("stroke-width", "1.65");
    path.setAttribute("stroke-linecap", "round");
    path.setAttribute("stroke-linejoin", "round");
    svg.appendChild(path);
    return svg;
  }

  function countTextLines(raw) {
    var s = trimStr(String(raw == null ? "" : raw).replace(/\r\n?/g, "\n"));
    if (!s) return 0;
    return s.split("\n").length;
  }

  function summarizeCollapsePreview(raw, maxLen) {
    var s = trimStr(String(raw == null ? "" : raw)).replace(/\s+/g, " ");
    if (!s) return "";
    var lim = maxLen || 84;
    if (s.length > lim) return s.slice(0, lim).replace(/\s+$/, "") + "…";
    return s;
  }

  function frameCollapsedPreview(f) {
    if (!f) return "";
    if (f.kind === "command") {
      return f.command ? ("$ " + summarizeCollapsePreview(f.command, 84)) : "";
    }
    if (f.kind === "telemetry") {
      var tName = f.tool_name || ((f.event_kind === "tool_call" || f.event_kind === "tool_result") ? f.text : "");
      var bodyTxt = (f.text && f.text !== tName) ? f.text : "";
      var src = bodyTxt ? stripMarkdownSyntax(bodyTxt) : (f.args ? f.args : (f.result ? stripMarkdownSyntax(f.result) : ""));
      return summarizeCollapsePreview(src, 84);
    }
    if (f.artifact && f.artifact.text) {
      return summarizeCollapsePreview(stripMarkdownSyntax(f.artifact.text), 84);
    }
    if (f.description) {
      return summarizeCollapsePreview(f.description, 84);
    }
    return "";
  }

  function createCtxSection(secFullKey, secShortName, labelText, metaText, previewText, contentNode) {
    var isCollapsed = !!collapsedCtxSections[secFullKey];
    var sec = document.createElement("div");
    sec.className = "ctx-sec" + (isCollapsed ? " is-collapsed" : "");
    sec.setAttribute("data-ctx-sec", secShortName);
    sec.setAttribute("data-sec-key", secFullKey);
    sec.setAttribute("data-collapsed", isCollapsed ? "true" : "false");

    var head = document.createElement("div");
    head.className = "ctx-sec-head";
    head.setAttribute("data-ui-chrome", "1");

    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "ctx-sec-toggle";
    btn.setAttribute("data-ctx-sec-toggle", secFullKey);
    btn.setAttribute("data-ui-chrome", "1");
    btn.setAttribute("aria-expanded", isCollapsed ? "false" : "true");
    var ariaLbl = (isCollapsed ? "Expand " : "Collapse ") + labelText + " section";
    btn.setAttribute("aria-label", ariaLbl);
    btn.appendChild(createChevronSVG());

    var lblEl = document.createElement("span");
    lblEl.className = "ctx-sec-label";
    lblEl.textContent = labelText;
    btn.appendChild(lblEl);

    if (metaText) {
      var mEl = document.createElement("span");
      mEl.className = "ctx-sec-meta";
      mEl.textContent = metaText;
      btn.appendChild(mEl);
    }

    var prevEl = document.createElement("span");
    prevEl.className = "ctx-sec-preview";
    prevEl.setAttribute("data-ui-chrome", "1");
    setHighlightedText(prevEl, (isCollapsed && previewText) ? previewText : "", activeTerms);
    prevEl.hidden = !(isCollapsed && previewText);
    btn.appendChild(prevEl);

    head.appendChild(btn);
    sec.appendChild(head);

    var body = document.createElement("div");
    body.className = "ctx-sec-body";
    body.hidden = isCollapsed;
    if (contentNode) body.appendChild(contentNode);
    sec.appendChild(body);

    btn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      var nextCol = !collapsedCtxSections[secFullKey];
      if (nextCol) collapsedCtxSections[secFullKey] = true;
      else delete collapsedCtxSections[secFullKey];
      sec.classList.toggle("is-collapsed", nextCol);
      sec.setAttribute("data-collapsed", nextCol ? "true" : "false");
      body.hidden = nextCol;
      btn.setAttribute("aria-expanded", nextCol ? "false" : "true");
      var nextAria = (nextCol ? "Expand " : "Collapse ") + labelText + " section";
      btn.setAttribute("aria-label", nextAria);
      prevEl.textContent = (nextCol && previewText) ? previewText : "";
      prevEl.hidden = !(nextCol && previewText);
      if (!nextCol) {
        var hydrateBtn = body.querySelector("[data-hydrate-event]");
        if (hydrateBtn) hydrateEventByID(hydrateBtn.getAttribute("data-hydrate-event"));
      }
      refreshContextVirtualLayout();
    });
    return sec;
  }

  function makeCtxCodePanelCollapsible(panelEl, secFullKey, secShortName, labelForAria, rawCodeForPreview) {
    if (!panelEl) return panelEl;
    var head = panelEl.querySelector(".md-codehead");
    var pre = panelEl.querySelector("pre");
    if (!head || !pre) return panelEl;

    var rawStr = rawCodeForPreview != null ? String(rawCodeForPreview) : (pre.textContent || "");
    var lineCount = countTextLines(rawStr);
    var previewStr = summarizeCollapsePreview(rawStr, 72);
    var isCollapsed = !!collapsedCtxSections[secFullKey];

    panelEl.classList.add("ctx-sec");
    panelEl.setAttribute("data-ctx-sec", secShortName);
    panelEl.setAttribute("data-sec-key", secFullKey);
    panelEl.classList.toggle("is-collapsed", isCollapsed);
    panelEl.setAttribute("data-collapsed", isCollapsed ? "true" : "false");
    pre.hidden = isCollapsed;
    var initDefBar = panelEl.querySelector(".trace-deferred-bar");
    if (initDefBar) initDefBar.hidden = isCollapsed;

    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "ctx-code-collapse-btn";
    btn.setAttribute("data-ctx-sec-toggle", secFullKey);
    btn.setAttribute("data-ui-chrome", "1");
    btn.setAttribute("aria-expanded", isCollapsed ? "false" : "true");
    var initAria = (isCollapsed ? "Expand " : "Collapse ") + labelForAria;
    btn.setAttribute("aria-label", initAria);
    btn.appendChild(createChevronSVG());
    head.insertBefore(btn, head.firstChild);

    var copyBtn = head.querySelector("[data-copy-code]");
    if (lineCount > 1 && !head.querySelector(".code-lines-pill")) {
      var linesPill = document.createElement("span");
      linesPill.className = "code-lines-pill";
      linesPill.textContent = lineCount + " lines";
      head.insertBefore(linesPill, copyBtn || null);
    }

    var prevEl = document.createElement("span");
    prevEl.className = "ctx-sec-preview";
    prevEl.setAttribute("data-ui-chrome", "1");
    prevEl.textContent = (isCollapsed && previewStr) ? previewStr : "";
    prevEl.hidden = !(isCollapsed && previewStr);
    head.insertBefore(prevEl, copyBtn || null);

    function togglePanel(ev) {
      if (ev) ev.stopPropagation();
      var nextCol = !collapsedCtxSections[secFullKey];
      if (nextCol) collapsedCtxSections[secFullKey] = true;
      else delete collapsedCtxSections[secFullKey];
      panelEl.classList.toggle("is-collapsed", nextCol);
      panelEl.setAttribute("data-collapsed", nextCol ? "true" : "false");
      pre.hidden = nextCol;
      var defBar = panelEl.querySelector(".trace-deferred-bar");
      if (defBar) {
        defBar.hidden = nextCol;
        if (!nextCol) {
          var hydrateBtn = defBar.querySelector("[data-hydrate-event]");
          if (hydrateBtn) hydrateEventByID(hydrateBtn.getAttribute("data-hydrate-event"));
        }
      }
      btn.setAttribute("aria-expanded", nextCol ? "false" : "true");
      var nextAria = (nextCol ? "Expand " : "Collapse ") + labelForAria;
      btn.setAttribute("aria-label", nextAria);
      prevEl.textContent = (nextCol && previewStr) ? previewStr : "";
      prevEl.hidden = !(nextCol && previewStr);
      refreshContextVirtualLayout();
    }
    btn.addEventListener("click", togglePanel);
    head.addEventListener("click", function (ev) {
      if (ev.target && ev.target.closest && ev.target.closest("[data-copy-code], .ctx-code-collapse-btn")) return;
      togglePanel(ev);
    });
    return panelEl;
  }

  function headingLevelOf(node) {
    if (!node || node.nodeType !== 1 || !node.tagName) return 0;
    var m = /^H([1-6])$/i.exec(node.tagName);
    return m ? Number(m[1]) : 0;
  }

  function enhanceContextMarkdownSections(mdContainer, keyPrefix) {
    if (!mdContainer) return;
    Array.prototype.forEach.call(mdContainer.querySelectorAll(".md-codeblock"), function (cb, cbIdx) {
      var langTag = cb.getAttribute("data-code-lang") || "code";
      makeCtxCodePanelCollapsible(cb, keyPrefix + "::code:" + cbIdx, "code", langTag + " code block", null);
    });
    var hCounter = 0;
    function groupHeadingsIn(parent) {
      var children = Array.prototype.slice.call(parent.childNodes);
      var idx = 0;
      while (idx < children.length) {
        var node = children[idx];
        var lvl = headingLevelOf(node);
        if (!lvl) {
          idx++;
          continue;
        }
        var end = idx + 1;
        var hasContent = false;
        while (end < children.length) {
          var sib = children[end];
          var sibLvl = headingLevelOf(sib);
          if (sibLvl > 0 && sibLvl <= lvl) break;
          if (sib.nodeType === 1 || (sib.nodeType === 3 && trimStr(sib.nodeValue))) {
            hasContent = true;
          }
          end++;
        }
        if (!hasContent) {
          idx++;
          continue;
        }
        (function (headingEl, startChildIdx, endChildIdx) {
          var hIdx = hCounter++;
          var secKey = keyPrefix + "::h:" + hIdx;
          var hTitle = summarizeCollapsePreview(headingEl.textContent || "", 48) || "section";
          var secBody = document.createElement("div");
          secBody.className = "ctx-md-sec-body";
          secBody.setAttribute("data-sec-body-for", secKey);
          parent.insertBefore(secBody, children[startChildIdx]);
          for (var m = startChildIdx; m < endChildIdx; m++) {
            secBody.appendChild(children[m]);
          }
          groupHeadingsIn(secBody);

          var isHCollapsed = !!collapsedCtxSections[secKey];
          headingEl.classList.add("ctx-collapsible-heading");
          headingEl.setAttribute("data-sec-key", secKey);
          headingEl.classList.toggle("is-collapsed", isHCollapsed);
          secBody.hidden = isHCollapsed;

          var hBtn = document.createElement("button");
          hBtn.type = "button";
          hBtn.className = "ctx-heading-toggle";
          hBtn.setAttribute("data-ctx-sec-toggle", secKey);
          hBtn.setAttribute("data-ui-chrome", "1");
          hBtn.setAttribute("aria-expanded", isHCollapsed ? "false" : "true");
          var initLbl = (isHCollapsed ? "Expand " : "Collapse ") + hTitle;
          hBtn.setAttribute("aria-label", initLbl);
          hBtn.appendChild(createChevronSVG());
          hBtn.addEventListener("click", function (ev) {
            ev.stopPropagation();
            var nextCol = !collapsedCtxSections[secKey];
            if (nextCol) collapsedCtxSections[secKey] = true;
            else delete collapsedCtxSections[secKey];
            headingEl.classList.toggle("is-collapsed", nextCol);
            secBody.hidden = nextCol;
            hBtn.setAttribute("aria-expanded", nextCol ? "false" : "true");
            var nextLbl = (nextCol ? "Expand " : "Collapse ") + hTitle;
            hBtn.setAttribute("aria-label", nextLbl);
            refreshContextVirtualLayout();
          });
          headingEl.appendChild(hBtn);
        })(node, idx + 1, end);
        idx = end;
      }
    }
    groupHeadingsIn(mdContainer);
  }

  var CTX_VIRTUAL_MIN_ITEMS = 100;
  var CTX_VIRTUAL_MIN_CHARS = 128000;
  var CTX_LIST_GAP = 4;
  var CTX_OVERSCAN_PX = 900;
  var CTX_GUARD_PX = 280;
  var CTX_CARD_CACHE_LIMIT = 80;

  var ctxItems = [];
  var ctxSlotByFrameIndex = Object.create(null);
  var ctxSlotByFrameKey = Object.create(null);
  var ctxPrefixTops = [0];
  var ctxVirtualActive = false;
  var ctxMountStart = 0;
  var ctxMountEnd = 0;
  var ctxMountedBySlot = Object.create(null);
  var ctxCardCache = Object.create(null);
  var ctxCardCacheOrder = [];
  var ctxHeightCache = Object.create(null);
  var ctxReusedImgs = null;
  var ctxBannerEl = null;
  var ctxTopSpacerEl = null;
  var ctxBottomSpacerEl = null;
  var ctxNeedsVisibleMeasure = false;
  var ctxUpdatingWindow = false;

  function clearCtxCardCache() {
    ctxCardCache = Object.create(null);
    ctxCardCacheOrder = [];
  }

  function harvestAllContextImages() {
    var map = harvestImagesBySrc(contextListEl, ".ctx-subimage img");
    Object.keys(ctxCardCache).forEach(function (k) {
      var cachedEl = ctxCardCache[k];
      if (!cachedEl || cachedEl.parentNode) return;
      Array.prototype.forEach.call(cachedEl.querySelectorAll(".ctx-subimage img"), function (im) {
        var key = im.getAttribute("data-full-src") || im.getAttribute("src");
        if (!key) return;
        if (!map[key]) map[key] = [];
        map[key].push(im);
      });
    });
    return map;
  }

  function momentCtxNoteStrings(f, i) {
    var curAnn = (i === index) ? {comment: (f.annotations && f.annotations.comment) || "", notes: pins, strokes: strokes} : (f.annotations || {});
    var noteStrings = [];
    if (!interactionOnly && f.description) noteStrings.push("agent note: " + f.description);
    formatUserInteractionLines(i, curAnn, "lower").forEach(function (uln) {
      noteStrings.push(uln);
    });
    return noteStrings;
  }

  function momentHasCtxBody(f, noteStrings) {
    return !!(
      (noteStrings && noteStrings.length) ||
      (f.kind === "frame" && f.image_url) ||
      f.kind === "command" ||
      f.kind === "telemetry" ||
      (f.artifact && f.artifact.text)
    );
  }

  function momentCtxPayloadChars(f) {
    var total = 0;
    if (f.command) total += String(f.command).length;
    if (f.text) total += String(f.text).length;
    if (f.args) total += String(f.args).length;
    if (f.result) total += String(f.result).length;
    if (f.artifact && f.artifact.text) total += String(f.artifact.text).length;
    if (f.description) total += String(f.description).length;
    return total;
  }

  function estimateTextBlockHeight(raw, secKey) {
    if (!raw) return 0;
    if (secKey && collapsedCtxSections[secKey]) return 30;
    var s = String(raw);
    var nlCount = countTextLines(s);
    var wrapExtra = Math.floor(s.length / 110);
    var lines = Math.max(1, Math.max(nlCount, Math.ceil((nlCount + wrapExtra) * 0.75)));
    return 28 + lines * 17;
  }

  function estimateCtxItemHeight(item) {
    if (item.kind === "step_comments") {
      return 38 + (item.comments ? item.comments.length : 1) * 20;
    }
    var f = item.frame;
    if (!item.collapsible) return 32;
    if (collapsedCtxEvents[item.fKey]) return 32;
    var h = 34;
    if (f.kind === "frame" && f.image_url) {
      if (collapsedCtxSections[item.fKey + "::media"]) {
        h += 30;
      } else {
        var srcW = f.width || (f.monitor && f.monitor.w) || doc.screen_w || 1600;
        var srcH = f.height || (f.monitor && f.monitor.h) || doc.screen_h || 1000;
        var halfW = Math.min(764, Math.max(220, Math.round(srcW / 2)));
        var estImgH = Math.round(halfW * (srcH / Math.max(1, srcW)));
        h += Math.max(120, Math.min(620, estImgH)) + 16;
      }
    }
    if (f.kind === "command") {
      h += estimateTextBlockHeight(f.command || " ", item.noteStrings.length ? (item.fKey + "::command") : "");
    } else if (f.kind === "telemetry") {
      var tName = f.tool_name || ((f.event_kind === "tool_call" || f.event_kind === "tool_result") ? f.text : "");
      var bodyTxt = f.text || "";
      if ((f.event_kind === "tool_call" || f.event_kind === "tool_result") && bodyTxt === tName) bodyTxt = "";
      if (f.event_kind === "security_gate") {
        h += 180;
      } else {
        if (tName && (f.event_kind === "tool_call" || f.event_kind === "tool_result")) h += 20;
        if (bodyTxt) h += estimateTextBlockHeight(bodyTxt, item.fKey + "::text");
      }
      if (f.args) h += estimateTextBlockHeight(f.args, item.fKey + "::args");
      if (f.result) h += estimateTextBlockHeight(f.result, item.fKey + "::result");
      if (!tName && !bodyTxt && !f.args && !f.result) h += 20;
    } else if (f.artifact && f.artifact.text) {
      h += estimateTextBlockHeight(f.artifact.text, item.fKey + "::content");
    }
    if (item.noteStrings && item.noteStrings.length) {
      if (collapsedCtxSections[item.fKey + "::notes"]) h += 30;
      else h += 28 + item.noteStrings.length * 19;
    }
    return Math.max(32, h);
  }

  function ctxHeightCacheKey(item) {
    var wBucket = (contextScrollEl && contextScrollEl.clientWidth > 0) ? Math.round(contextScrollEl.clientWidth / 16) : 0;
    return item.cacheId + "|z:" + (ctxZoom1x ? "1" : "0") + "|i:" + (interactionOnly ? "1" : "0") + "|e:" + (errorsOnly ? "1" : "0") + "|c:" + (collapsedCtxEvents[item.fKey] ? "1" : "0") + "|w:" + wBucket;
  }

  function rebuildCtxPrefixTops() {
    var n = ctxItems.length;
    ctxPrefixTops = new Array(n + 1);
    ctxPrefixTops[0] = 0;
    for (var s = 0; s < n; s++) {
      ctxPrefixTops[s + 1] = ctxPrefixTops[s] + ctxItems[s].height + (s + 1 < n ? CTX_LIST_GAP : 0);
    }
  }

  function updateCtxVirtualSpacers() {
    if (!ctxVirtualActive || !ctxTopSpacerEl || !ctxBottomSpacerEl) return;
    var n = ctxItems.length;
    if (ctxMountStart > 0 && n > 0) {
      var topH = Math.max(0, ctxPrefixTops[ctxMountStart] - CTX_LIST_GAP);
      ctxTopSpacerEl.hidden = false;
      ctxTopSpacerEl.style.height = topH + "px";
    } else {
      ctxTopSpacerEl.hidden = true;
      ctxTopSpacerEl.style.height = "0px";
    }
    if (ctxMountEnd < n && n > 0) {
      var botH = Math.max(0, ctxPrefixTops[n] - ctxPrefixTops[ctxMountEnd]);
      ctxBottomSpacerEl.hidden = false;
      ctxBottomSpacerEl.style.height = botH + "px";
    } else {
      ctxBottomSpacerEl.hidden = true;
      ctxBottomSpacerEl.style.height = "0px";
    }
  }

  function ctxItemsOriginInScroll() {
    var padTop = contextCanvasEl ? (contextCanvasEl.offsetTop || 8) : 8;
    var bannerH = (ctxBannerEl && ctxBannerEl.parentNode === contextListEl) ? ((ctxBannerEl.offsetHeight || 48) + CTX_LIST_GAP) : 0;
    return padTop + bannerH;
  }

  function findCtxSlotAtOffset(targetY) {
    var n = ctxItems.length;
    if (!n || targetY <= 0) return 0;
    var lo = 0;
    var hi = n - 1;
    var ans = n - 1;
    while (lo <= hi) {
      var mid = (lo + hi) >> 1;
      var itemBottom = ctxPrefixTops[mid] + ctxItems[mid].height;
      if (itemBottom >= targetY) {
        ans = mid;
        hi = mid - 1;
      } else {
        lo = mid + 1;
      }
    }
    return ans;
  }

  function syncCtxCardActiveDom(cardEl, item) {
    if (!cardEl || !item || item.kind !== "moment") return;
    var match = item.frameIndex === index;
    cardEl.classList.toggle("is-active", match);
    var tag = cardEl.querySelector(".ctx-active-tag");
    if (tag) tag.hidden = !match;
  }

  function buildContextMomentCard(item) {
    var f = item.frame;
    var i = item.frameIndex;
    var fKey = item.fKey;
    var hasSub = !!(f.kind === "frame" && f.image_url);
    var noteStrings = item.noteStrings || [];
    var hasNotes = noteStrings.length > 0;

    var card = document.createElement("div");
    var accKind = entryAccentKind(f);
    card.className = "ctx-card" + (i === index ? " is-active" : "");
    card.setAttribute("data-index", String(i));
    card.setAttribute("data-frame-key", fKey);
    card.setAttribute("data-entry-kind", accKind);
    card.setAttribute("data-highlight-kind", hasSub ? "subimage" : "text");
    if (activeTerms.length && matchedFrames[i]) card.setAttribute("data-match", "true");
    card.addEventListener("click", function (ev) {
      if (ev.target && ev.target.closest && ev.target.closest("button, a, .inline-pin-pop")) return;
      var sel = window.getSelection && window.getSelection();
      if (sel && !sel.isCollapsed && trimStr(sel.toString())) return;
      pause();
      show(i, {keepContextScroll: true});
    });

    var bodyWrap = document.createElement("div");
    bodyWrap.className = "ctx-body";

    if (hasSub) {
      var srcW = f.width || (f.monitor && f.monitor.w) || doc.screen_w || 1600;
      var srcH = f.height || (f.monitor && f.monitor.h) || doc.screen_h || 1000;
      var halfW = Math.min(764, Math.max(220, Math.round(srcW / 2)));
      var subWrap = document.createElement("div");
      subWrap.className = "ctx-subimage";
      subWrap.style.width = halfW + "px";
      var sImg = takeHarvestedImage(ctxReusedImgs, f.image_url, "", "frame " + (f.seq || (i + 1)), framePreviewURL(f), null);
      if (srcW > 0 && srcH > 0) sImg.style.aspectRatio = srcW + " / " + srcH;
      subWrap.appendChild(sImg);
      attachEntryAnnotationSurface(subWrap, i);
      if ((f.artifact && f.artifact.text) || hasNotes) {
        bodyWrap.appendChild(createCtxSection(fKey + "::media", "media", f.artifact ? "preview" : "screenshot", "", "", subWrap));
      } else {
        bodyWrap.appendChild(subWrap);
      }
    }

    var linesBox = document.createElement("div");
    linesBox.className = "ctx-lines";
    function addCtxLines(rawText, cls, targetHost) {
      var host = targetHost || linesBox;
      String(rawText == null ? "" : rawText).split(/\r?\n/).forEach(function (ln) {
        var row = document.createElement("div");
        row.className = "ctx-ln " + cls;
        setHighlightedText(row, ln, activeTerms);
        host.appendChild(row);
      });
    }

    var curEntryPins = momentPinsRef(i) || [];
    if (f.kind === "command") {
      var cmdPre = document.createElement("pre");
      cmdPre.className = "ctx-code ctx-cmd code-hl";
      cmdPre.setAttribute("data-trace-field", "command");
      cmdPre.innerHTML = "<span class=\"term-prompt\" data-ui-chrome=\"1\">$ </span>" + renderHighlightedCodeHTML(f.command || "", "sh", activeTerms, curEntryPins, i, "command");
      if (hasNotes) {
        var cmdLineCnt = countTextLines(f.command);
        linesBox.appendChild(createCtxSection(fKey + "::command", "command", "command", cmdLineCnt > 1 ? (cmdLineCnt + " lines") : "", "$ " + summarizeCollapsePreview(f.command, 72), cmdPre));
      } else {
        linesBox.appendChild(cmdPre);
      }
    } else if (f.kind === "telemetry") {
      var tName = f.tool_name || ((f.event_kind === "tool_call" || f.event_kind === "tool_result") ? f.text : "");
      var bodyTxt = f.text || "";
      if ((f.event_kind === "tool_call" || f.event_kind === "tool_result") && bodyTxt === tName) bodyTxt = "";
      var wroteAny = false;
      var hasMultiTelSec = !!(f.args || f.result || hasNotes);
      if (f.event_kind === "security_gate") {
        var ctxSgWrap = document.createElement("div");
        ctxSgWrap.className = "ctx-sg-wrap";
        ctxSgWrap.innerHTML = renderSecurityGateHTML(f, i);
        ctxSgWrap.addEventListener("click", function (ev) {
          var sgBtn = ev.target && ev.target.closest ? ev.target.closest("[data-wt-sg-decision]") : null;
          if (sgBtn) {
            ev.stopPropagation();
            var sgDec = sgBtn.getAttribute("data-wt-sg-decision") || "";
            var sgAlert = sgBtn.getAttribute("data-wt-sg-alert") || "";
            var sgIdx = parseInt(sgBtn.getAttribute("data-wt-sg-step-idx") || "", 10);
            if (isNaN(sgIdx) || sgIdx < 0) sgIdx = i;
            submitSecurityGateDecision(sgIdx, sgAlert, sgDec);
            return;
          }
          if (ev.target && ev.target.closest && ev.target.closest("a")) {
            ev.stopPropagation();
          }
        });
        linesBox.appendChild(ctxSgWrap);
        bodyTxt = "";
        wroteAny = true;
      }
      if (tName && (f.event_kind === "tool_call" || f.event_kind === "tool_result")) {
        addCtxLines("tool: " + tName, "ctx-ln-sec");
        wroteAny = true;
      }
      if (bodyTxt) {
        var ctxBodyInfo = detectStructuredBlock(bodyTxt, false);
        if (ctxBodyInfo.isCode) {
          var bodyCodeNode = createCodePanelNode(ctxBodyInfo, "ctx-code-panel", "ctx-code", activeTerms, curEntryPins, i, "text", hasMultiTelSec ? "text" : "");
          makeCtxCodePanelCollapsible(bodyCodeNode, fKey + "::text", "text", "text section", ctxBodyInfo.code);
          linesBox.appendChild(bodyCodeNode);
        } else {
          var bodyDiv = document.createElement("div");
          bodyDiv.className = "ctx-md md-body";
          bodyDiv.setAttribute("data-trace-field", "text");
          renderMarkdownInto(bodyDiv, bodyTxt, activeTerms, curEntryPins, i, "text");
          enhanceContextMarkdownSections(bodyDiv, fKey + "::text");
          if (hasMultiTelSec) {
            var bLines = countTextLines(bodyTxt);
            linesBox.appendChild(createCtxSection(fKey + "::text", "text", "text", bLines > 1 ? (bLines + " lines") : "", summarizeCollapsePreview(stripMarkdownSyntax(bodyTxt), 72), bodyDiv));
          } else {
            linesBox.appendChild(bodyDiv);
          }
        }
        wroteAny = true;
      }
      if (f.args) {
        var ctxArgInfo = detectStructuredBlock(f.args, true);
        var argCodeNode = createCodePanelNode(ctxArgInfo, "ctx-code-panel", "ctx-code", activeTerms, curEntryPins, i, "args", "args");
        if (f.args_deferred) argCodeNode.appendChild(createDeferredBarNode(f.id, "args", f.args_bytes));
        makeCtxCodePanelCollapsible(argCodeNode, fKey + "::args", "args", "arguments section", ctxArgInfo.code);
        linesBox.appendChild(argCodeNode);
        wroteAny = true;
      }
      if (f.result) {
        var ctxResInfo = detectStructuredBlock(f.result, false);
        if (ctxResInfo.isCode) {
          var resCodeNode = createCodePanelNode(ctxResInfo, "ctx-code-panel", "ctx-code", activeTerms, curEntryPins, i, "result", "result");
          if (f.result_deferred) resCodeNode.appendChild(createDeferredBarNode(f.id, "output", f.result_bytes));
          makeCtxCodePanelCollapsible(resCodeNode, fKey + "::result", "result", "result section", ctxResInfo.code);
          linesBox.appendChild(resCodeNode);
        } else {
          var resDiv = document.createElement("div");
          resDiv.className = "ctx-md md-body";
          resDiv.setAttribute("data-trace-field", "result");
          renderMarkdownInto(resDiv, f.result, activeTerms, curEntryPins, i, "result");
          enhanceContextMarkdownSections(resDiv, fKey + "::result");
          if (f.result_deferred) resDiv.appendChild(createDeferredBarNode(f.id, "output", f.result_bytes));
          var rLines = countTextLines(f.result);
          linesBox.appendChild(createCtxSection(fKey + "::result", "result", "result", rLines > 1 ? (rLines + " lines") : "", summarizeCollapsePreview(stripMarkdownSyntax(f.result), 72), resDiv));
        }
        wroteAny = true;
      }
      if (shouldShowAskUpsellForFrame(f, i)) {
        var ctxUpsellWrap = document.createElement("div");
        ctxUpsellWrap.className = "ask-upsell-wrap";
        ctxUpsellWrap.innerHTML = renderAskUpsellHTML(false);
        ctxUpsellWrap.addEventListener("click", function (ev) {
          if (ev.target && ev.target.closest && ev.target.closest("a, button")) {
            ev.stopPropagation();
          }
        });
        linesBox.appendChild(ctxUpsellWrap);
        wroteAny = true;
      }
      if (!wroteAny) {
        addCtxLines("(empty)", "ctx-ln-muted");
      }
    } else if (f.artifact && f.artifact.text) {
      var artDiv = document.createElement("div");
      artDiv.className = "ctx-md md-body";
      artDiv.setAttribute("data-trace-field", "text");
      renderMarkdownInto(artDiv, f.artifact.text, activeTerms, curEntryPins, i, "text");
      enhanceContextMarkdownSections(artDiv, fKey + "::artifact");
      var aLines = countTextLines(f.artifact.text);
      linesBox.appendChild(createCtxSection(fKey + "::content", "content", "content", aLines > 1 ? (aLines + " lines") : "", summarizeCollapsePreview(stripMarkdownSyntax(f.artifact.text), 72), artDiv));
    }

    if (hasNotes) {
      var notesWrap = document.createElement("div");
      notesWrap.className = "ctx-notes-list";
      noteStrings.forEach(function (ns) {
        addCtxLines(ns, "ctx-ln-note", notesWrap);
      });
      linesBox.appendChild(createCtxSection(fKey + "::notes", "notes", "notes", noteStrings.length > 1 ? (noteStrings.length + " items") : "", summarizeCollapsePreview(noteStrings[0], 72), notesWrap));
    }

    if (linesBox.childNodes.length > 0) {
      bodyWrap.appendChild(linesBox);
    }

    var hasBody = bodyWrap.childNodes.length > 0;
    var isEventCollapsed = hasBody && !!collapsedCtxEvents[fKey];
    var previewText = frameCollapsedPreview(f);
    card.setAttribute("data-collapsible", hasBody ? "true" : "false");
    card.setAttribute("data-collapsed", isEventCollapsed ? "true" : "false");
    if (isEventCollapsed) card.classList.add("is-collapsed");

    var head = document.createElement("div");
    head.className = "ctx-head";

    var collapseBtn = null;
    if (hasBody) {
      collapseBtn = document.createElement("button");
      collapseBtn.type = "button";
      collapseBtn.className = "ctx-collapse-btn";
      collapseBtn.setAttribute("data-ctx-event-toggle", "1");
      collapseBtn.setAttribute("data-ui-chrome", "1");
      collapseBtn.setAttribute("aria-expanded", isEventCollapsed ? "false" : "true");
      var evAria = (isEventCollapsed ? "Expand" : "Collapse") + " event";
      collapseBtn.setAttribute("aria-label", evAria);
      collapseBtn.appendChild(createChevronSVG());
      head.appendChild(collapseBtn);
    }

    var ord = document.createElement("span");
    ord.className = "ctx-ord";
    ord.textContent = String(i + 1).padStart(2, "0");
    head.appendChild(ord);

    var badge = document.createElement("span");
    badge.className = "ctx-badge";
    var metaParts = [];
    var shortLbl = "";
    var clk = shortClock(f.ts);
    var rel = relativeOffset(f.ts);
    var stamp = [clk, rel ? ("(" + rel + ")") : ""].filter(Boolean).join(" ");

    if (f.kind === "frame") {
      if (f.artifact) {
        badge.textContent = "ARTIFACT #" + f.seq;
        var aName = f.artifact.name || f.window_title || "artifact";
        shortLbl = "#" + f.seq + " " + aName;
        metaParts.push(aName);
        if (f.artifact.kind) metaParts.push(f.artifact.kind);
        if (f.artifact.pages > 1) metaParts.push("p." + f.artifact.page + "/" + f.artifact.pages);
      } else {
        var trig = f.trigger || "frame";
        badge.textContent = "SCREENSHOT #" + f.seq;
        shortLbl = "#" + f.seq + " " + trig;
        if (trig === "click" && (f.x || f.y)) metaParts.push("click (" + f.x + "," + f.y + ")");
        else metaParts.push(trig);
        if (f.key_category) metaParts.push("key:" + f.key_category);
        if (f.element) {
          var er = f.element.role || (f.element.tag ? String(f.element.tag).toLowerCase() : "");
          var en = [er, f.element.name].filter(Boolean).join(" ");
          if (en) metaParts.push(en);
        }
        if (f.app) metaParts.push(f.app);
        if (f.window_title) metaParts.push(f.window_title);
        if (f.url) metaParts.push(f.url);
      }
    } else if (f.kind === "command") {
      var failed = f.exit_code != null && f.exit_code !== 0;
      badge.textContent = (failed ? "COMMAND FAILED #" : "SHELL COMMAND #") + f.seq;
      shortLbl = "cmd #" + f.seq;
      metaParts.push(f.exit_code == null ? "exit —" : ("exit " + f.exit_code));
      var cdur = durationText(f.duration_ms);
      if (cdur) metaParts.push(cdur);
      if (f.cwd) metaParts.push(f.cwd);
      if (f.shell) metaParts.push(f.shell);
    } else {
      var tb = telemetryBadge(f.event_kind, f.status);
      badge.textContent = tb.label;
      shortLbl = tb.label.toLowerCase();
      if (f.tool_name) metaParts.push(f.tool_name);
      if (f.harness) metaParts.push(f.harness);
      if (f.model) metaParts.push(f.model);
      var tokLbl = tokenPillLabel(eventTotalTokens(f));
      if (tokLbl) metaParts.push(tokLbl);
      if (f.status && String(f.status).toUpperCase() !== "STATUS_CODE_UNSET") metaParts.push(f.status);
      var tdur = durationText(f.duration_ms);
      if (tdur) metaParts.push(tdur);
    }
    if (stamp) metaParts.push(stamp);
    setHighlightedText(badge, badge.textContent, activeTerms);
    head.appendChild(badge);

    if (metaParts.length) {
      var metaEl = document.createElement("span");
      metaEl.className = "ctx-meta";
      for (var mpi = 0; mpi < metaParts.length; mpi++) {
        if (mpi > 0) metaEl.appendChild(document.createTextNode(" · "));
        var mp = metaParts[mpi];
        var mpFilter = null;
        if (f.kind === "telemetry" && f.harness && mp === f.harness) mpFilter = {harness: f.harness};
        else if (f.kind === "telemetry" && f.model && mp === f.model) mpFilter = {model: f.model};
        if (mpFilter) {
          var mpLink = document.createElement("a");
          mpLink.className = "trace-tag-link";
          mpLink.href = buildFilterNavURL("runs", mpFilter);
          setHighlightedText(mpLink, mp, activeTerms);
          mpLink.addEventListener("click", function (ev) { ev.stopPropagation(); });
          metaEl.appendChild(mpLink);
        } else {
          var mpSpan = document.createElement("span");
          setHighlightedText(mpSpan, mp, activeTerms);
          metaEl.appendChild(mpSpan);
        }
      }
      head.appendChild(metaEl);
    }

    var previewEl = document.createElement("span");
    previewEl.className = "ctx-collapsed-preview";
    previewEl.setAttribute("data-ui-chrome", "1");
    setHighlightedText(previewEl, (isEventCollapsed && previewText) ? previewText : "", activeTerms);
    previewEl.hidden = !(isEventCollapsed && previewText);
    head.appendChild(previewEl);

    var activeTag = document.createElement("span");
    activeTag.className = "ctx-active-tag";
    activeTag.hidden = i !== index;
    activeTag.textContent = String(i + 1).padStart(2, "0") + " · " + shortLbl;
    head.appendChild(activeTag);

    var ctxShareWrap = document.createElement("span");
    ctxShareWrap.className = "ctx-step-actions";
    ctxShareWrap.setAttribute("data-ui-chrome", "1");
    var ctxCopyBtn = document.createElement("button");
    ctxCopyBtn.type = "button";
    ctxCopyBtn.className = "ctx-step-act-btn copy-url-btn";
    ctxCopyBtn.setAttribute("data-ui-chrome", "1");
    ctxCopyBtn.setAttribute("data-copy-step-idx", String(i));
    ctxCopyBtn.title = "Copy URL to step #" + (i + 1) + " (?step=" + (i + 1) + ")";
    ctxCopyBtn.textContent = "Copy URL";
    ctxCopyBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      copyViewerTarget(ctxCopyBtn, {scope: "step", stepIndex: i, preserveQuery: true}, "Copy URL");
    });
    var ctxShareBtn = document.createElement("button");
    ctxShareBtn.type = "button";
    ctxShareBtn.className = "ctx-step-act-btn share-url-btn";
    ctxShareBtn.setAttribute("data-ui-chrome", "1");
    ctxShareBtn.setAttribute("data-share-step-idx", String(i));
    ctxShareBtn.setAttribute("aria-haspopup", "dialog");
    ctxShareBtn.title = "Share step #" + (i + 1);
    ctxShareBtn.textContent = "Share";
    ctxShareBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      pause();
      if (index !== i) show(i, {keepContextScroll: true});
      else syncSelectedStepInURL(true);
      if (typeof openViewerSharePopover === "function") {
        openViewerSharePopover(ctxShareBtn, {scope: "step", stepIndex: i});
      }
    });
    ctxShareWrap.appendChild(ctxCopyBtn);
    ctxShareWrap.appendChild(ctxShareBtn);
    if (canFlagWatchtower && f.kind === "telemetry" && f.event_kind === "security_gate") {
      var ctxSg = parseSecurityGateMeta(f);
      if (ctxSg && ctxSg.alertId && ctxSg.action === "deny") {
        var ctxUpBtn = document.createElement("button");
        ctxUpBtn.type = "button";
        ctxUpBtn.className = "ctx-step-act-btn wt-upvote-step-btn" + (isSecurityGateUpvoted(ctxSg) ? " is-upvoted" : "");
        ctxUpBtn.setAttribute("data-ui-chrome", "1");
        ctxUpBtn.setAttribute("data-wt-sg-decision", "upvote");
        ctxUpBtn.setAttribute("data-wt-sg-alert", ctxSg.alertId);
        ctxUpBtn.setAttribute("data-wt-sg-step-idx", String(i));
        ctxUpBtn.disabled = !!wtGateVoteInFlight[ctxSg.alertId];
        ctxUpBtn.title = "Upvote blocked step for admin approval in Watchtower (relax DENY → ASK)";
        ctxUpBtn.textContent = securityGateUpvoteBtnText(ctxSg, true);
        ctxUpBtn.addEventListener("click", function (ev) {
          ev.stopPropagation();
          submitSecurityGateDecision(i, ctxSg.alertId, "upvote");
        });
        ctxShareWrap.appendChild(ctxUpBtn);
      }
    }
    if (canFlagWatchtower) {
      var ctxFlagBtn = document.createElement("button");
      ctxFlagBtn.type = "button";
      ctxFlagBtn.className = "ctx-step-act-btn flag-step-btn" + (isStepIndexFlagged(i) ? " is-flagged" : "");
      ctxFlagBtn.setAttribute("data-ui-chrome", "1");
      ctxFlagBtn.setAttribute("data-flag-step-idx", String(i));
      ctxFlagBtn.setAttribute("aria-haspopup", "dialog");
      ctxFlagBtn.title = "Flag step #" + (i + 1) + " for Watchtower review";
      ctxFlagBtn.textContent = isStepIndexFlagged(i) ? "Flagged" : "Flag";
      ctxFlagBtn.addEventListener("click", function (ev) {
        ev.stopPropagation();
        pause();
        if (index !== i) show(i, {keepContextScroll: true});
        openWatchtowerFlagPopover(ctxFlagBtn, i);
      });
      ctxShareWrap.appendChild(ctxFlagBtn);
    }
    head.appendChild(ctxShareWrap);

    card.appendChild(head);

    if (hasBody) {
      bodyWrap.hidden = isEventCollapsed;
      card.appendChild(bodyWrap);
      collapseBtn.addEventListener("click", function (ev) {
        ev.stopPropagation();
        var nextCol = !collapsedCtxEvents[fKey];
        if (nextCol) collapsedCtxEvents[fKey] = true;
        else delete collapsedCtxEvents[fKey];
        card.classList.toggle("is-collapsed", nextCol);
        card.setAttribute("data-collapsed", nextCol ? "true" : "false");
        bodyWrap.hidden = nextCol;
        collapseBtn.setAttribute("aria-expanded", nextCol ? "false" : "true");
        var nextEvAria = (nextCol ? "Expand" : "Collapse") + " event";
        collapseBtn.setAttribute("aria-label", nextEvAria);
        previewEl.textContent = (nextCol && previewText) ? previewText : "";
        previewEl.hidden = !(nextCol && previewText);
        if (!nextCol && f.kind === "telemetry" && f.id && (f.args_deferred || f.result_deferred)) {
          hydrateEventByID(f.id);
        }
        syncCtxCollapseAllBtn();
        refreshContextVirtualLayout();
      });
    }
    return card;
  }

  function buildContextStepCommentsCard(item) {
    var ctxStepCmts = item.comments || [];
    var cmtCard = document.createElement("div");
    cmtCard.className = "ctx-card ctx-step-comments";
    cmtCard.setAttribute("data-entry-kind", "comment");
    cmtCard.setAttribute("data-highlight-kind", "text");
    cmtCard.setAttribute("data-collapsible", "false");
    cmtCard.addEventListener("click", function () {
      var th = document.getElementById("threadsec");
      if (th && th.scrollIntoView) th.scrollIntoView({block: "nearest"});
    });
    var cmtHead = document.createElement("div");
    cmtHead.className = "ctx-head";
    var cmtBadge = document.createElement("span");
    cmtBadge.className = "ctx-badge";
    cmtBadge.textContent = "STEP COMMENTS";
    cmtHead.appendChild(cmtBadge);
    var cmtMeta = document.createElement("span");
    cmtMeta.className = "ctx-meta";
    cmtMeta.textContent = ctxStepCmts.length === 1 ? "1 comment" : (ctxStepCmts.length + " comments");
    cmtHead.appendChild(cmtMeta);
    cmtCard.appendChild(cmtHead);
    var cmtBody = document.createElement("div");
    cmtBody.className = "ctx-body";
    var cmtNotes = document.createElement("div");
    cmtNotes.className = "ctx-notes-list";
    ctxStepCmts.forEach(function (c) {
      var when = shortDate(c.created_at);
      var prefix = [c.author || "user", when].filter(Boolean).join(" · ");
      var ln = document.createElement("div");
      ln.className = "ctx-ln ctx-ln-note";
      setHighlightedText(ln, (prefix ? (prefix + ": ") : "") + trimStr(c.text), activeTerms);
      cmtNotes.appendChild(ln);
    });
    cmtBody.appendChild(cmtNotes);
    cmtCard.appendChild(cmtBody);
    return cmtCard;
  }

  function buildContextStepErrorCard(item) {
    var errCard = document.createElement("div");
    errCard.className = "ctx-card ctx-step-error";
    errCard.setAttribute("data-entry-kind", "error");
    errCard.setAttribute("data-highlight-kind", "text");
    errCard.setAttribute("data-collapsible", "false");
    var errHead = document.createElement("div");
    errHead.className = "ctx-head";
    var errBadge = document.createElement("span");
    errBadge.className = "ctx-badge";
    errBadge.textContent = "STEP ERROR";
    errHead.appendChild(errBadge);
    if (item.label) {
      var errMeta = document.createElement("span");
      errMeta.className = "ctx-meta";
      errMeta.textContent = item.label;
      errHead.appendChild(errMeta);
    }
    errCard.appendChild(errHead);
    var errBody = document.createElement("div");
    errBody.className = "ctx-body";
    var errLines = document.createElement("div");
    errLines.className = "ctx-lines";
    var errRow = document.createElement("div");
    errRow.className = "ctx-ln";
    setHighlightedText(errRow, item.detail || "Step ended with an error", activeTerms);
    errLines.appendChild(errRow);
    errBody.appendChild(errLines);
    errCard.appendChild(errBody);
    return errCard;
  }

  function buildContextItemCard(item) {
    var el = item.kind === "step_comments" ? buildContextStepCommentsCard(item) : (item.kind === "step_error" ? buildContextStepErrorCard(item) : buildContextMomentCard(item));
    el.setAttribute("data-ctx-slot", String(item.slot));
    return el;
  }

  function getOrBuildContextCard(slot) {
    var item = ctxItems[slot];
    var cacheKey = String(slot) + "::" + item.cacheId;
    var el = ctxCardCache[cacheKey];
    if (el) {
      syncCtxCardActiveDom(el, item);
      watchInlineProgressiveImgsIn(el);
      return el;
    }
    el = buildContextItemCard(item);
    ctxCardCache[cacheKey] = el;
    ctxCardCacheOrder.push(cacheKey);
    while (ctxCardCacheOrder.length > CTX_CARD_CACHE_LIMIT) {
      var evictKey = ctxCardCacheOrder.shift();
      var evictEl = ctxCardCache[evictKey];
      if (evictEl && evictEl.parentNode === contextListEl) {
        ctxCardCacheOrder.push(evictKey);
        break;
      }
      delete ctxCardCache[evictKey];
    }
    return el;
  }

  function measureMountedContextCards(relViewTop, prevStartSlot) {
    if (!ctxVirtualActive || !contextViewEl || contextViewEl.hidden || !contextScrollEl || !contextScrollEl.clientHeight) {
      ctxNeedsVisibleMeasure = true;
      return;
    }
    ctxNeedsVisibleMeasure = false;
    var anyChanged = false;
    var aboveScrollDelta = 0;
    for (var s = ctxMountStart; s < ctxMountEnd; s++) {
      var el = ctxMountedBySlot[s];
      if (!el) continue;
      var h = el.offsetHeight;
      if (h <= 0) continue;
      var item = ctxItems[s];
      var prevH = item.height;
      var wasMeasured = item.measured;
      item.measured = true;
      ctxHeightCache[ctxHeightCacheKey(item)] = h;
      if (Math.abs(h - prevH) >= 1) {
        var itemTopBefore = ctxPrefixTops[s];
        item.height = h;
        anyChanged = true;
        if (typeof prevStartSlot === "number" && s < prevStartSlot && typeof relViewTop === "number" && itemTopBefore + prevH <= relViewTop + 4) {
          aboveScrollDelta += (h - prevH);
        }
      }
    }
    if (anyChanged) {
      rebuildCtxPrefixTops();
      updateCtxVirtualSpacers();
      if (aboveScrollDelta !== 0 && contextScrollEl.scrollTop > 4) {
        contextScrollEl.scrollTop = Math.max(0, contextScrollEl.scrollTop + aboveScrollDelta);
      }
    }
  }

  function updateContextVirtualWindow(force) {
    if (!ctxVirtualActive || !contextListEl || !ctxTopSpacerEl || !ctxBottomSpacerEl) return;
    if (ctxUpdatingWindow) return;
    var n = ctxItems.length;
    if (!n) return;
    ctxUpdatingWindow = true;
    try {
      var scrollTop = contextScrollEl ? (contextScrollEl.scrollTop || 0) : 0;
      var viewportH = (contextScrollEl && contextScrollEl.clientHeight > 0) ? contextScrollEl.clientHeight : 640;
      var originY = ctxItemsOriginInScroll();
      var relViewTop = Math.max(0, scrollTop - originY);
      var relViewBottom = Math.max(relViewTop + 1, scrollTop + viewportH - originY);

      if (!force && ctxMountEnd > ctxMountStart) {
        var guardTop = Math.max(0, relViewTop - CTX_GUARD_PX);
        var guardBottom = relViewBottom + CTX_GUARD_PX;
        var curTop = ctxPrefixTops[ctxMountStart];
        var curBottom = ctxPrefixTops[ctxMountEnd - 1] + ctxItems[ctxMountEnd - 1].height;
        var coversTop = (ctxMountStart === 0) || (curTop <= guardTop);
        var coversBottom = (ctxMountEnd === n) || (curBottom >= guardBottom);
        if (coversTop && coversBottom) return;
      }

      var winTop = Math.max(0, relViewTop - CTX_OVERSCAN_PX);
      var winBottom = relViewBottom + CTX_OVERSCAN_PX;
      var newStart = findCtxSlotAtOffset(winTop);
      var endIdx = findCtxSlotAtOffset(winBottom);
      var newEnd = Math.min(n, Math.max(newStart + 1, endIdx + 1));

      var prevStart = ctxMountStart;
      var prevEnd = ctxMountEnd;
      if (force || newStart !== prevStart || newEnd !== prevEnd) {
        for (var rem = prevStart; rem < prevEnd; rem++) {
          if (rem < newStart || rem >= newEnd) {
            var oldEl = ctxMountedBySlot[rem];
            if (oldEl && oldEl.parentNode === contextListEl) {
              contextListEl.removeChild(oldEl);
            }
            delete ctxMountedBySlot[rem];
          }
        }
        var nextRef = ctxBottomSpacerEl;
        for (var s = newEnd - 1; s >= newStart; s--) {
          var existingEl = ctxMountedBySlot[s];
          if (existingEl && existingEl.parentNode === contextListEl) {
            syncCtxCardActiveDom(existingEl, ctxItems[s]);
            if (existingEl.nextSibling !== nextRef) {
              contextListEl.insertBefore(existingEl, nextRef);
            }
            nextRef = existingEl;
          } else {
            var cardEl = getOrBuildContextCard(s);
            ctxMountedBySlot[s] = cardEl;
            contextListEl.insertBefore(cardEl, nextRef);
            nextRef = cardEl;
          }
        }
        ctxMountStart = newStart;
        ctxMountEnd = newEnd;
        updateCtxVirtualSpacers();
        measureMountedContextCards(relViewTop, prevEnd > prevStart ? prevStart : -1);
      }
    } finally {
      ctxUpdatingWindow = false;
    }
  }

  function refreshContextVirtualLayout() {
    if (!ctxVirtualActive || !contextListEl) return;
    if (!contextViewEl || contextViewEl.hidden || !contextScrollEl || !contextScrollEl.clientHeight) {
      ctxNeedsVisibleMeasure = true;
      return;
    }
    ctxNeedsVisibleMeasure = false;
    var anyChanged = false;
    for (var s = ctxMountStart; s < ctxMountEnd; s++) {
      var el = ctxMountedBySlot[s];
      if (!el) continue;
      var h = el.offsetHeight;
      if (h <= 0) continue;
      var item = ctxItems[s];
      item.measured = true;
      ctxHeightCache[ctxHeightCacheKey(item)] = h;
      if (Math.abs(h - item.height) >= 1) {
        item.height = h;
        anyChanged = true;
      }
    }
    for (var u = 0; u < ctxItems.length; u++) {
      if (u >= ctxMountStart && u < ctxMountEnd) continue;
      var uItem = ctxItems[u];
      var cachedH = ctxHeightCache[ctxHeightCacheKey(uItem)];
      var nextH = cachedH > 0 ? cachedH : estimateCtxItemHeight(uItem);
      if (Math.abs(nextH - uItem.height) >= 1) {
        uItem.height = nextH;
        anyChanged = true;
      }
    }
    if (anyChanged) {
      rebuildCtxPrefixTops();
      updateCtxVirtualSpacers();
    }
    updateContextVirtualWindow(false);
  }

  function restoreCtxScrollState(state) {
    if (!contextScrollEl || !state) return;
    if (!ctxVirtualActive) {
      restoreScrollState(contextScrollEl, ".ctx-card", state);
      return;
    }
    contextScrollEl.scrollLeft = state.left || 0;
    var anchorSlot = (state.top > 0 && state.anchorKey && ctxSlotByFrameKey[state.anchorKey] != null) ? ctxSlotByFrameKey[state.anchorKey] : -1;
    if (anchorSlot >= 0) {
      var estAnchorTop = ctxItemsOriginInScroll() + ctxPrefixTops[anchorSlot];
      contextScrollEl.scrollTop = Math.max(0, estAnchorTop - (state.anchorOffset || 0));
    } else {
      contextScrollEl.scrollTop = state.top || 0;
    }
    updateContextVirtualWindow(true);
    if (anchorSlot >= 0 && state.anchorKey) {
      var sRect = contextScrollEl.getBoundingClientRect();
      var anchorEl = ctxMountedBySlot[anchorSlot];
      if (sRect.height > 0 && anchorEl && anchorEl.parentNode === contextListEl) {
        var r = anchorEl.getBoundingClientRect();
        var delta = (r.top - sRect.top) - state.anchorOffset;
        if (Math.abs(delta) >= 1) {
          contextScrollEl.scrollTop = Math.max(0, contextScrollEl.scrollTop + delta);
          updateContextVirtualWindow(false);
        }
      }
    }
  }

  if (contextScrollEl) {
    contextScrollEl.addEventListener("scroll", function () {
      if (viewMode === "context" && ctxVirtualActive) {
        updateContextVirtualWindow(false);
      }
      scheduleSyncGoLiveButton();
    }, {passive: true});
    if (typeof ResizeObserver === "function") {
      var ctxResizeObs = trackObserver(new ResizeObserver(function () {
        if (viewMode === "context" && ctxVirtualActive) {
          refreshContextVirtualLayout();
        }
      }));
      ctxResizeObs.observe(contextScrollEl);
    }
  }
  if (contextListEl) {
    contextListEl.addEventListener("load", function (ev) {
      if (viewMode === "context" && ctxVirtualActive && ev.target && ev.target.tagName === "IMG") {
        refreshContextVirtualLayout();
      }
    }, true);
  }

  function syncCtxCollapseAllBtn() {
    if (!ctxCollapseAllBtn || !contextListEl) return;
    var collapsibleCount = 0;
    var allCollapsed = true;
    for (var k = 0; k < ctxItems.length; k++) {
      var it = ctxItems[k];
      if (!it.collapsible) continue;
      collapsibleCount++;
      if (!collapsedCtxEvents[it.fKey]) {
        allCollapsed = false;
      }
    }
    if (!collapsibleCount) {
      ctxCollapseAllBtn.hidden = true;
      return;
    }
    ctxCollapseAllBtn.hidden = false;
    ctxCollapseAllBtn.textContent = allCollapsed ? "Expand all" : "Collapse all";
    ctxCollapseAllBtn.setAttribute("aria-pressed", allCollapsed ? "true" : "false");
  }

  if (ctxCollapseAllBtn) {
    ctxCollapseAllBtn.addEventListener("click", function () {
      if (!contextListEl || !ctxItems.length) return;
      var collapsibleCount = 0;
      var allCollapsed = true;
      for (var k = 0; k < ctxItems.length; k++) {
        if (!ctxItems[k].collapsible) continue;
        collapsibleCount++;
        if (!collapsedCtxEvents[ctxItems[k].fKey]) allCollapsed = false;
      }
      if (!collapsibleCount) return;
      var targetCollapse = !allCollapsed;
      var snap = captureScrollState(contextScrollEl, ".ctx-card");
      for (var m = 0; m < ctxItems.length; m++) {
        var fk = ctxItems[m].fKey;
        if (!ctxItems[m].collapsible || !fk) continue;
        if (targetCollapse) collapsedCtxEvents[fk] = true;
        else delete collapsedCtxEvents[fk];
      }
      renderContextView({skipScrollRestore: true});
      restoreCtxScrollState(snap);
    });
  }

  function renderContextView(opts) {
    if (!contextListEl) return;
    renderEventFilters();
    var ctxScrollSnap = (opts && opts.skipScrollRestore) ? null : ((opts && opts.scrollSnap) || captureScrollState(contextScrollEl, ".ctx-card"));
    ctxReusedImgs = harvestAllContextImages();
    clearCtxCardCache();
    ctxMountedBySlot = Object.create(null);
    ctxMountStart = 0;
    ctxMountEnd = 0;
    ctxBannerEl = null;
    ctxTopSpacerEl = null;
    ctxBottomSpacerEl = null;

    var ctxFrag = document.createDocumentFragment();
    var visibleCount = 0;
    var shotCount = 0;

    var promptClean = trimStr(doc.prompt || "");
    var promptInEvents = false;
    if (promptClean) {
      for (var pi = 0; pi < frames.length; pi++) {
        if (frames[pi].kind === "telemetry" && frames[pi].event_kind === "user_prompt" && trimStr(frames[pi].text) === promptClean) {
          promptInEvents = true;
          break;
        }
      }
    }
    var runTitle = trimStr(doc.run_name || "");
    var pHasInt = promptHasInteraction();
    var allowBannerForEvent = eventFilterAllowsUserPrompt();
    var showBanner = !screenshotsOnly && !errorsOnly && allowBannerForEvent && (interactionOnly ? pHasInt : (runTitle || (promptClean && !promptInEvents) || pHasInt));
    if (showBanner) {
      var banner = document.createElement("div");
      var hasBannerPrompt = !!(promptClean && (!promptInEvents || (interactionOnly && pHasInt)));
      var bannerCollapsed = hasBannerPrompt && !!collapsedCtxSections["__banner__"];
      banner.className = "ctx-banner" + (bannerCollapsed ? " is-collapsed" : "");
      var bHead = document.createElement("div");
      bHead.className = "ctx-banner-head";
      var bTitle = document.createElement("div");
      bTitle.className = "ctx-banner-title";
      bTitle.textContent = (interactionOnly ? "PROMPT INTERACTION" : "STEP CONTEXT") + (runTitle ? (" · " + runTitle) : "");
      if (hasBannerPrompt) {
        var bBtn = document.createElement("button");
        bBtn.type = "button";
        bBtn.className = "ctx-collapse-btn";
        bBtn.setAttribute("data-ctx-sec-toggle", "__banner__");
        bBtn.setAttribute("data-ui-chrome", "1");
        bBtn.setAttribute("aria-expanded", bannerCollapsed ? "false" : "true");
        var bAria = (bannerCollapsed ? "Expand" : "Collapse") + " step prompt";
        bBtn.setAttribute("aria-label", bAria);
        bBtn.appendChild(createChevronSVG());
        bHead.appendChild(bBtn);
        bHead.appendChild(bTitle);
        var bPreviewTxt = summarizeCollapsePreview(stripMarkdownSyntax(promptClean), 84);
        var bPrevEl = document.createElement("span");
        bPrevEl.className = "ctx-collapsed-preview";
        bPrevEl.setAttribute("data-ui-chrome", "1");
        bPrevEl.textContent = (bannerCollapsed && bPreviewTxt) ? bPreviewTxt : "";
        bPrevEl.hidden = !(bannerCollapsed && bPreviewTxt);
        bHead.appendChild(bPrevEl);
        banner.appendChild(bHead);

        var bPrompt = document.createElement("div");
        bPrompt.className = "ctx-banner-prompt ctx-md md-body";
        bPrompt.setAttribute("data-trace-field", "prompt");
        renderMarkdownInto(bPrompt, promptClean, activeTerms, (promptAnn && promptAnn.notes) || [], -1, "prompt");
        enhanceContextMarkdownSections(bPrompt, "__banner__::prompt");
        bPrompt.hidden = bannerCollapsed;
        banner.appendChild(bPrompt);
        bBtn.addEventListener("click", function (ev) {
          ev.stopPropagation();
          var nextCol = !collapsedCtxSections["__banner__"];
          if (nextCol) collapsedCtxSections["__banner__"] = true;
          else delete collapsedCtxSections["__banner__"];
          banner.classList.toggle("is-collapsed", nextCol);
          bPrompt.hidden = nextCol;
          bBtn.setAttribute("aria-expanded", nextCol ? "false" : "true");
          var nextBAria = (nextCol ? "Expand" : "Collapse") + " step prompt";
          bBtn.setAttribute("aria-label", nextBAria);
          bPrevEl.textContent = (nextCol && bPreviewTxt) ? bPreviewTxt : "";
          bPrevEl.hidden = !(nextCol && bPreviewTxt);
          refreshContextVirtualLayout();
        });
      } else {
        bHead.appendChild(bTitle);
        banner.appendChild(bHead);
      }
      if (pHasInt) {
        var pNoteLines = formatUserInteractionLines(-1, promptAnn, "lower");
        if (pNoteLines.length) {
          var pNotesWrap = document.createElement("div");
          pNotesWrap.className = "ctx-notes-list";
          pNoteLines.forEach(function (pl) {
            var pRow = document.createElement("div");
            pRow.className = "ctx-ln ctx-ln-note";
            setHighlightedText(pRow, pl, activeTerms);
            pNotesWrap.appendChild(pRow);
          });
          banner.appendChild(pNotesWrap);
        }
        if (interactionOnly) visibleCount++;
      }
      ctxBannerEl = banner;
      ctxFrag.appendChild(banner);
    }

    ctxItems = [];
    ctxSlotByFrameIndex = Object.create(null);
    ctxSlotByFrameKey = Object.create(null);
    var totalPayloadChars = 0;

    frames.forEach(function (f, i) {
      if (screenshotsOnly && f.kind !== "frame") return;
      if (interactionOnly && !momentHasInteraction(i)) return;
      if (errorsOnly && !momentHasError(i)) return;
      if (!frameMatchesActiveEventFilter(f)) return;
      visibleCount++;
      if (f.kind === "frame" && f.image_url) shotCount++;

      var fKey = frameIdentity(f);
      var noteStrings = momentCtxNoteStrings(f, i);
      var collapsible = momentHasCtxBody(f, noteStrings);
      var charWeight = momentCtxPayloadChars(f);
      totalPayloadChars += charWeight;
      var slot = ctxItems.length;
      var item = {
        kind: "moment",
        slot: slot,
        frameIndex: i,
        frame: f,
        fKey: fKey,
        cacheId: fKey,
        noteStrings: noteStrings,
        collapsible: collapsible,
        charWeight: charWeight,
        estHeight: 34,
        height: 34,
        measured: false
      };
      item.estHeight = estimateCtxItemHeight(item);
      var cachedH = ctxHeightCache[ctxHeightCacheKey(item)];
      if (cachedH > 0) {
        item.height = cachedH;
        item.measured = true;
      } else {
        item.height = item.estHeight;
      }
      ctxItems.push(item);
      ctxSlotByFrameIndex[i] = slot;
      if (ctxSlotByFrameKey[fKey] == null) ctxSlotByFrameKey[fKey] = slot;
    });

    if (interactionOnly && !screenshotsOnly && !errorsOnly && eventFilterAllowsStepComments()) {
      var ctxStepCmts = stepCommentsList();
      if (ctxStepCmts.length) {
        visibleCount++;
        var cSlot = ctxItems.length;
        var cItem = {
          kind: "step_comments",
          slot: cSlot,
          frameIndex: -1,
          frame: null,
          fKey: "",
          cacheId: "__step_comments__:" + ctxStepCmts.length,
          comments: ctxStepCmts,
          collapsible: false,
          charWeight: 0,
          estHeight: 38 + ctxStepCmts.length * 20,
          height: 38 + ctxStepCmts.length * 20,
          measured: false
        };
        var cachedCmtH = ctxHeightCache[ctxHeightCacheKey(cItem)];
        if (cachedCmtH > 0) {
          cItem.height = cachedCmtH;
          cItem.measured = true;
        }
        ctxItems.push(cItem);
      }
    }

    if (errorsOnly && !screenshotsOnly && !interactionOnly && eventFilterMode !== "include" && hasStepOutcomeOnlyError()) {
      visibleCount++;
      var eSlot = ctxItems.length;
      var eDetail = stepOutcomeErrorDetail();
      var eItem = {
        kind: "step_error",
        slot: eSlot,
        frameIndex: -1,
        frame: null,
        fKey: "",
        cacheId: "__step_error__:" + eDetail,
        label: trimStr(doc.step_status_label) || "Failed",
        detail: eDetail,
        collapsible: false,
        charWeight: eDetail.length,
        estHeight: 58,
        height: 58,
        measured: false
      };
      var cachedErrH = ctxHeightCache[ctxHeightCacheKey(eItem)];
      if (cachedErrH > 0) {
        eItem.height = cachedErrH;
        eItem.measured = true;
      }
      ctxItems.push(eItem);
    }

    ctxVirtualActive = ctxItems.length > CTX_VIRTUAL_MIN_ITEMS || totalPayloadChars > CTX_VIRTUAL_MIN_CHARS;
    contextListEl.setAttribute("data-total-items", String(ctxItems.length));

    if (!visibleCount) {
      ctxVirtualActive = false;
      contextListEl.removeAttribute("data-virtualized");
      var emptyCtx = document.createElement("div");
      emptyCtx.className = "text-empty muted";
      if (errorsOnly && interactionOnly) emptyCtx.textContent = "No errors with user interactions in this step.";
      else if (errorsOnly) emptyCtx.textContent = (hasActiveEventFilter() && !bypassDefaultEventExclusions()) ? "No errors match the current event filter." : "No errors in this step.";
      else if (screenshotsOnly && interactionOnly) emptyCtx.textContent = "No screenshots with user interactions in this step.";
      else if (screenshotsOnly) emptyCtx.textContent = "No screenshots in this step.";
      else if (interactionOnly) emptyCtx.textContent = "No user comments or drawings match the current filter.";
      else if (hasActiveEventFilter()) emptyCtx.textContent = "No entries match the current event filter.";
      else emptyCtx.textContent = "No recorded steps in this run.";
      ctxFrag.appendChild(emptyCtx);
      replaceContainerChildren(contextListEl, ctxFrag);
      syncCtxCollapseAllBtn();
    } else if (!ctxVirtualActive) {
      contextListEl.removeAttribute("data-virtualized");
      for (var d = 0; d < ctxItems.length; d++) {
        ctxFrag.appendChild(buildContextItemCard(ctxItems[d]));
      }
      replaceContainerChildren(contextListEl, ctxFrag);
      syncCtxCollapseAllBtn();
      if (ctxScrollSnap) restoreScrollState(contextScrollEl, ".ctx-card", ctxScrollSnap);
    } else {
      contextListEl.setAttribute("data-virtualized", "true");
      rebuildCtxPrefixTops();
      ctxTopSpacerEl = document.createElement("div");
      ctxTopSpacerEl.className = "ctx-virtual-spacer";
      ctxTopSpacerEl.setAttribute("data-ctx-spacer", "top");
      ctxTopSpacerEl.hidden = true;
      ctxBottomSpacerEl = document.createElement("div");
      ctxBottomSpacerEl.className = "ctx-virtual-spacer";
      ctxBottomSpacerEl.setAttribute("data-ctx-spacer", "bottom");
      var initTotalH = ctxPrefixTops[ctxItems.length] || 0;
      ctxBottomSpacerEl.hidden = initTotalH <= 0;
      ctxBottomSpacerEl.style.height = initTotalH + "px";
      ctxFrag.appendChild(ctxTopSpacerEl);
      ctxFrag.appendChild(ctxBottomSpacerEl);
      replaceContainerChildren(contextListEl, ctxFrag);
      syncCtxCollapseAllBtn();
      if (ctxScrollSnap && (ctxScrollSnap.top > 0 || ctxScrollSnap.anchorKey)) {
        restoreCtxScrollState(ctxScrollSnap);
      } else {
        updateContextVirtualWindow(true);
      }
    }

    if (contextMetaEl) {
      var bits = [];
      if (errorsOnly && interactionOnly) {
        bits.push(visibleCount === 1 ? "1 error with interaction" : (visibleCount + " errors with interactions"));
      } else if (errorsOnly) {
        bits.push(visibleCount === 1 ? "1 error" : (visibleCount + " errors"));
      } else if (interactionOnly && !screenshotsOnly) {
        bits.push(visibleCount === 1 ? "1 interaction" : (visibleCount + " interactions"));
      } else {
        bits.push(visibleCount === 1 ? "1 step" : (visibleCount + " steps"));
      }
      if (shotCount > 0) bits.push(shotCount === 1 ? "1 screenshot" : (shotCount + " screenshots"));
      contextMetaEl.textContent = bits.join(" · ");
    }
    ctxRendered = true;
    ctxDirty = false;
  }

  function syncContextView(opts) {
    if (!frames.length) return;
    if (viewMode === "context" && (!ctxRendered || ctxDirty)) {
      renderContextView();
    } else if (viewMode === "context" && ctxVirtualActive && ctxNeedsVisibleMeasure) {
      refreshContextVirtualLayout();
    }
    if (!contextListEl) return;

    var shouldScroll = viewMode === "context" && !(opts && opts.keepContextScroll);
    var targetSlot = ctxSlotByFrameIndex[index];
    if (shouldScroll && ctxVirtualActive && typeof targetSlot === "number" && contextScrollEl) {
      if (targetSlot < ctxMountStart || targetSlot >= ctxMountEnd) {
        var estTop = ctxItemsOriginInScroll() + ctxPrefixTops[targetSlot];
        var vH = contextScrollEl.clientHeight || 640;
        var itemH = ctxItems[targetSlot] ? ctxItems[targetSlot].height : 48;
        var roughTarget = itemH >= vH * 0.85 ? Math.max(0, estTop - 12) : Math.max(0, estTop - Math.max(12, (vH - itemH) * 0.35));
        contextScrollEl.scrollTop = roughTarget;
        updateContextVirtualWindow(true);
      }
    }

    var activeCardEl = null;
    Array.prototype.forEach.call(contextListEl.querySelectorAll(".ctx-card"), function (el) {
      var match = el.hasAttribute("data-index") && Number(el.getAttribute("data-index")) === index;
      el.classList.toggle("is-active", match);
      var tag = el.querySelector(".ctx-active-tag");
      if (tag) tag.hidden = !match;
      if (match) activeCardEl = el;
    });
    if (shouldScroll && activeCardEl) {
      scrollContainerToChild(contextScrollEl, activeCardEl);
      if (ctxVirtualActive) updateContextVirtualWindow(false);
    }
  }

  function setContextZoom(zoom1x) {
    ctxZoom1x = !!zoom1x;
    if (contextCanvasEl) contextCanvasEl.classList.toggle("is-1x", ctxZoom1x);
    if (ctxZoomFitBtn) {
      ctxZoomFitBtn.classList.toggle("is-on", !ctxZoom1x);
      ctxZoomFitBtn.setAttribute("aria-pressed", ctxZoom1x ? "false" : "true");
    }
    if (ctxZoom1xBtn) {
      ctxZoom1xBtn.classList.toggle("is-on", ctxZoom1x);
      ctxZoom1xBtn.setAttribute("aria-pressed", ctxZoom1x ? "true" : "false");
    }
    if (viewMode === "context") {
      if (ctxVirtualActive) refreshContextVirtualLayout();
      syncContextView({instant: true});
    }
  }
  if (ctxZoomFitBtn) ctxZoomFitBtn.addEventListener("click", function () { setContextZoom(false); });
  if (ctxZoom1xBtn) ctxZoom1xBtn.addEventListener("click", function () { setContextZoom(true); });

  function sampleLines(raw, maxLines, maxChars) {
    var s = trimStr(String(raw == null ? "" : raw).replace(/\r\n?/g, "\n"));
    if (!s) return "";
    var rawLines = s.split("\n");
    var kept = [];
    var cut = false;
    for (var i = 0; i < rawLines.length; i++) {
      var ln = rawLines[i].replace(/\s+$/, "");
      if (!ln && !kept.length) continue;
      if (kept.length >= maxLines) { cut = true; break; }
      kept.push(ln);
    }
    var out = kept.join("\n");
    if (out.length > maxChars) {
      out = out.slice(0, maxChars).replace(/\s+$/, "") + "…";
    } else if (cut && out) {
      out += "…";
    }
    return out;
  }

  function renderPreviewView() {
    if (!previewListEl) return;
    var reusedPvImgs = harvestImagesBySrc(previewListEl, "img.text-shot");
    var pvFrag = document.createDocumentFragment();

    var promptItem = null;
    var thoughtItem = null;
    var shotItem = null;
    var fallbackShotItem = null;
    var toolResultItem = null;

    frames.forEach(function (f, i) {
      if (f.kind === "telemetry") {
        if (!promptItem && f.event_kind === "user_prompt" && trimStr(f.text)) {
          promptItem = {index: i, frame: f, text: f.text};
        } else if (!thoughtItem && f.event_kind === "thought" && trimStr(f.text)) {
          thoughtItem = {index: i, frame: f, text: f.text};
        } else if (!toolResultItem && f.event_kind === "tool_result" && (trimStr(f.result) || trimStr(f.text) || trimStr(f.tool_name))) {
          var tName = trimStr(f.tool_name);
          var resBody = trimStr(f.result);
          if (!resBody && trimStr(f.text) !== tName) resBody = trimStr(f.text);
          toolResultItem = {index: i, frame: f, toolName: tName, text: resBody};
        }
      } else if (f.kind === "frame" && f.image_url) {
        if (!fallbackShotItem) fallbackShotItem = {index: i, frame: f};
        if (!shotItem && (f.trigger === "click" || trimStr(f.url))) {
          shotItem = {index: i, frame: f};
        }
      }
    });
    if (!shotItem) shotItem = fallbackShotItem;
    if (!promptItem && trimStr(doc.prompt)) {
      promptItem = {index: -1, frame: null, text: doc.prompt};
    }

    var count = 0;
    function appendPreviewCard(kindKey, badgeText, pillText, bodySample, shotFrame, tIdx, isErr, extraNoteLines) {
      count++;
      var card = document.createElement("div");
      card.className = "pv-mode-card" + (tIdx >= 0 && tIdx === index ? " is-active" : "");
      card.setAttribute("data-entry-kind", isErr ? "error" : kindKey);
      if (tIdx >= 0) {
        card.setAttribute("data-index", String(tIdx));
        card.addEventListener("click", function (ev) {
          if (ev.target && ev.target.closest && ev.target.closest("button, a, .inline-pin-pop")) return;
          var sel = window.getSelection && window.getSelection();
          if (sel && !sel.isCollapsed && trimStr(sel.toString())) return;
          pause();
          show(tIdx);
        });
      }
      var head = document.createElement("div");
      head.className = "text-entry-head";
      var left = document.createElement("div");
      left.className = "text-entry-title";
      if (tIdx >= 0) {
        var ord = document.createElement("span");
        ord.className = "text-ord";
        ord.textContent = String(tIdx + 1).padStart(2, "0");
        left.appendChild(ord);
      }
      var bEl = document.createElement("span");
      bEl.className = "trace-badge" + (isErr ? " is-err" : "");
      setHighlightedText(bEl, badgeText, activeTerms);
      left.appendChild(bEl);
      if (pillText) {
        var pl = document.createElement("code");
        pl.className = "trace-pill";
        setHighlightedText(pl, pillText, activeTerms);
        left.appendChild(pl);
      }
      head.appendChild(left);
      var pvActs = document.createElement("div");
      pvActs.className = "text-entry-actions";
      pvActs.setAttribute("data-ui-chrome", "1");
      var pvScope = tIdx >= 0 ? "step" : "run";
      var pvCopyBtn = document.createElement("button");
      pvCopyBtn.type = "button";
      pvCopyBtn.className = "ghost btn-xs copy-url-btn";
      pvCopyBtn.setAttribute("data-ui-chrome", "1");
      pvCopyBtn.title = tIdx >= 0 ? ("Copy URL to step #" + (tIdx + 1)) : "Copy run URL";
      pvCopyBtn.textContent = "Copy URL";
      pvCopyBtn.addEventListener("click", function (ev) {
        ev.stopPropagation();
        copyViewerTarget(pvCopyBtn, {scope: pvScope, stepIndex: tIdx >= 0 ? tIdx : null, preserveQuery: tIdx >= 0}, "Copy URL");
      });
      var pvShareBtn = document.createElement("button");
      pvShareBtn.type = "button";
      pvShareBtn.className = "ghost btn-xs share-url-btn";
      pvShareBtn.setAttribute("data-ui-chrome", "1");
      pvShareBtn.setAttribute("aria-haspopup", "dialog");
      pvShareBtn.title = tIdx >= 0 ? ("Share step #" + (tIdx + 1)) : "Share run";
      pvShareBtn.textContent = "Share";
      pvShareBtn.addEventListener("click", function (ev) {
        ev.stopPropagation();
        if (tIdx >= 0) {
          pause();
          if (index !== tIdx) show(tIdx);
          else syncSelectedStepInURL(true);
        }
        if (typeof openViewerSharePopover === "function") {
          openViewerSharePopover(pvShareBtn, {scope: pvScope, stepIndex: tIdx >= 0 ? tIdx : null});
        }
      });
      pvActs.appendChild(pvCopyBtn);
      pvActs.appendChild(pvShareBtn);
      if (canFlagWatchtower && tIdx >= 0) {
        var pvFlagBtn = document.createElement("button");
        pvFlagBtn.type = "button";
        pvFlagBtn.className = "ghost btn-xs flag-step-btn" + (isStepIndexFlagged(tIdx) ? " is-flagged" : "");
        pvFlagBtn.setAttribute("data-ui-chrome", "1");
        pvFlagBtn.setAttribute("data-flag-step-idx", String(tIdx));
        pvFlagBtn.setAttribute("aria-haspopup", "dialog");
        pvFlagBtn.title = "Flag step #" + (tIdx + 1) + " for Watchtower review";
        pvFlagBtn.textContent = isStepIndexFlagged(tIdx) ? "Flagged" : "Flag";
        pvFlagBtn.addEventListener("click", function (ev) {
          ev.stopPropagation();
          pause();
          if (index !== tIdx) show(tIdx);
          openWatchtowerFlagPopover(pvFlagBtn, tIdx);
        });
        pvActs.appendChild(pvFlagBtn);
      }
      head.appendChild(pvActs);
      card.appendChild(head);

      if (shotFrame && shotFrame.image_url) {
        var shotWrap = document.createElement("div");
        shotWrap.className = "entry-shot-wrap";
        var im = takeHarvestedImage(reusedPvImgs, shotFrame.image_url, "text-shot", "frame " + (shotFrame.seq || ""), framePreviewURL(shotFrame), frameIntrinsicDims(shotFrame));
        shotWrap.appendChild(im);
        if (tIdx >= 0) attachEntryAnnotationSurface(shotWrap, tIdx);
        card.appendChild(shotWrap);
      }
      if (bodySample) {
        var pvField = kindKey === "tool_result" ? "result" : (kindKey === "command" ? "command" : (tIdx < 0 ? "prompt" : "text"));
        var pvPins = tIdx >= -1 ? (momentPinsRef(tIdx) || []) : [];
        var pvCodeInfo = detectStructuredBlock(bodySample, false);
        if (pvCodeInfo.isCode) {
          card.appendChild(createCodePanelNode(pvCodeInfo, "trace-code-panel", "trace-code", activeTerms, pvPins, tIdx, pvField, ""));
        } else {
          var pvMd = document.createElement("div");
          pvMd.className = "pv-body md-body";
          pvMd.setAttribute("data-trace-field", pvField);
          renderMarkdownInto(pvMd, bodySample, activeTerms, pvPins, tIdx, pvField);
          card.appendChild(pvMd);
        }
      }
      if (extraNoteLines && extraNoteLines.length) {
        var pvNotes = document.createElement("div");
        pvNotes.className = "text-notes";
        setHighlightedText(pvNotes, extraNoteLines.join("\n"), activeTerms);
        card.appendChild(pvNotes);
      }
      pvFrag.appendChild(card);
    }

    if (promptItem) {
      appendPreviewCard("user_prompt", "INITIAL PROMPT", "", sampleLines(promptItem.text, 4, 280), null, promptItem.index, false);
    }
    if (thoughtItem) {
      appendPreviewCard("thought", "THOUGHT SAMPLE", thoughtItem.frame.model || "", sampleLines(thoughtItem.text, 4, 280), null, thoughtItem.index, false);
    }
    if (shotItem) {
      var sf = shotItem.frame;
      var sBadge = sf.artifact ? ("ARTIFACT #" + sf.seq) : ("SCREENSHOT #" + sf.seq);
      var sMeta = [sf.trigger, sf.app, sf.window_title].filter(Boolean).join(" · ");
      appendPreviewCard("frame", sBadge, sMeta, "", sf, shotItem.index, false);
    }
    if (toolResultItem) {
      var tf = toolResultItem.frame;
      var tb = telemetryBadge("tool_result", tf.status);
      var pvToolParsed = parseJSONPayload(toolResultItem.text);
      var pvToolSample = pvToolParsed.isJSON ? sampleLines(pvToolParsed.formatted, 5, 300) : sampleLines(toolResultItem.text, 4, 280);
      appendPreviewCard("tool_result", tb.label, toolResultItem.toolName, pvToolSample, null, toolResultItem.index, tb.err);
    }

    if (!count) {
      var emptyPv = document.createElement("div");
      emptyPv.className = "text-empty muted";
      emptyPv.textContent = "No preview items recorded yet.";
      pvFrag.appendChild(emptyPv);
    }
    replaceContainerChildren(previewListEl, pvFrag);
    if (previewMetaEl) {
      previewMetaEl.textContent = count === 1 ? "1 highlight" : (count + " highlights");
    }
    previewRendered = true;
    previewDirty = false;
  }

  function syncPreviewView() {
    if (viewMode === "preview" && (!previewRendered || previewDirty)) {
      renderPreviewView();
    }
    if (!previewListEl) return;
    Array.prototype.forEach.call(previewListEl.querySelectorAll(".pv-mode-card[data-index]"), function (el) {
      el.classList.toggle("is-active", Number(el.getAttribute("data-index")) === index);
    });
  }

  function relativeOffset(ts) {
    if (!ts || !frames.length) return "";
    var d = new Date(ts);
    var start = new Date(frames[0].ts);
    if (isNaN(d.getTime()) || isNaN(start.getTime())) return "";
    var off = (d.getTime() - start.getTime()) / 1000;
    return (off >= 0 ? "+" : "") + off.toFixed(1) + "s";
  }
  function promptHasInteraction() {
    var pNotes = momentPinsRef(-1) || [];
    var pStrokes = momentStrokesRef(-1) || [];
    var pCmt = trimStr((promptAnn && promptAnn.comment) || "");
    return pNotes.length > 0 || pStrokes.length > 0 || pCmt.length > 0;
  }
  function momentHasInteraction(mIdx) {
    if (mIdx < 0 || mIdx >= frames.length) return false;
    var f = frames[mIdx];
    var pArr = momentPinsRef(mIdx) || [];
    var sArr = momentStrokesRef(mIdx) || [];
    var cmt = trimStr((f && f.annotations && f.annotations.comment) || "");
    return pArr.length > 0 || sArr.length > 0 || cmt.length > 0;
  }
  function momentHasError(mIdx) {
    if (mIdx < 0 || mIdx >= frames.length) return false;
    return frameIsError(frames[mIdx]);
  }
  function countMomentErrors() {
    var count = 0;
    for (var i = 0; i < frames.length; i++) {
      if (momentHasError(i)) count++;
    }
    return count;
  }
  function hasStepOutcomeOnlyError() {
    if (doc.finalized === false) return false;
    if (trimStr(doc.step_status) !== "error") return false;
    return countMomentErrors() === 0;
  }
  function stepOutcomeErrorDetail() {
    return trimStr(doc.step_status_detail) || trimStr(doc.step_status_label) || "Step ended with an error";
  }
  function countStepErrors() {
    var count = countMomentErrors();
    if (count === 0 && doc.finalized !== false && trimStr(doc.step_status) === "error") count = 1;
    return count;
  }
  function stepCommentsList() {
    return (doc.comments || []).filter(function (c) { return c && trimStr(c.text); });
  }
  function formatUserInteractionLines(mIdx, annObj, casing) {
    var lower = casing === "lower";
    var out = [];
    var cmt = trimStr((annObj && annObj.comment) || "");
    if (cmt) out.push((lower ? "note: " : "Note: ") + cmt);
    var pArr = mIdx >= -1 ? (momentPinsRef(mIdx) || []) : ((annObj && annObj.notes) || []);
    pArr.forEach(function (pn, pi) {
      if (pn && trimStr(pn.text)) {
        var qLabel = pn.selected_text ? (" (\"" + trimStr(pn.selected_text).slice(0, 60) + "\")") : "";
        out.push((lower ? "pin " : "Pin ") + (pi + 1) + qLabel + ": " + trimStr(pn.text));
      }
    });
    var sArr = mIdx >= -1 ? (momentStrokesRef(mIdx) || []) : ((annObj && annObj.strokes) || []);
    sArr.forEach(function (st, si) {
      if (st) out.push((lower ? "drawing: " : "Drawing: ") + shapeLabel(st, si));
    });
    return out;
  }
  function isStepFilterScopeView() {
    return viewMode === "context" || viewMode === "raw";
  }
  function isScreenshotsFilterActive() {
    return isStepFilterScopeView() && screenshotsOnly;
  }
  function isInteractionFilterActive() {
    return isStepFilterScopeView() && interactionOnly;
  }
  function isErrorsFilterActive() {
    return isStepFilterScopeView() && errorsOnly;
  }
  function isEventFilterActiveOnStage() {
    return isStepFilterScopeView() && hasActiveEventFilter() && !bypassDefaultEventExclusions();
  }
  function isSearchFilterActive() {
    return !!(activeTerms && activeTerms.length > 0);
  }
  function hasActiveStageScopeFilter() {
    return isScreenshotsFilterActive() || isInteractionFilterActive() || isErrorsFilterActive() || isEventFilterActiveOnStage();
  }
  function hasActiveStageFilter() {
    return hasActiveStageScopeFilter() || isSearchFilterActive();
  }
  function momentMatchesTopFilter(mIdx) {
    var f = frames[mIdx];
    if (!f) return false;
    if (isScreenshotsFilterActive() && f.kind !== "frame") return false;
    if (isInteractionFilterActive() && !momentHasInteraction(mIdx)) return false;
    if (isErrorsFilterActive() && !momentHasError(mIdx)) return false;
    return true;
  }
  function momentMatchesStageFilter(mIdx) {
    if (!momentMatchesTopFilter(mIdx)) return false;
    if (isEventFilterActiveOnStage() && !frameMatchesActiveEventFilter(frames[mIdx])) return false;
    return true;
  }
  function momentMatchesPlayerFilter(mIdx) {
    if (!momentMatchesStageFilter(mIdx)) return false;
    if (isSearchFilterActive() && !matchedFrames[mIdx]) return false;
    return true;
  }
  function frameEventFilterKey(f) {
    if (!f) return "";
    if (f.kind === "telemetry") return f.event_kind || "session";
    if (f.kind === "command") return "command";
    if (f.kind === "frame" && f.artifact) return "artifact";
    return "";
  }
  function eventFilterLabel(key) {
    if (key === "all") return "All";
    if (eventFilterLabels[key]) return eventFilterLabels[key];
    var clean = String(key || "event").replace(/_/g, " ");
    return clean.charAt(0).toUpperCase() + clean.slice(1);
  }
  function updateModeSummary() {
    if (!modeSummaryEl) return;
    if (!frames.length && !promptHasInteraction() && !stepCommentsList().length && !hasStepOutcomeOnlyError()) {
      modeSummaryEl.textContent = "";
      return;
    }
    var parts = [];
    if (isErrorsFilterActive() && isInteractionFilterActive()) {
      var eiCount = 0;
      frames.forEach(function (_f, i) { if (momentMatchesStageFilter(i)) eiCount++; });
      parts.push(eiCount === 1 ? "1 error with interaction" : (eiCount + " errors with interactions"));
    } else if (isErrorsFilterActive()) {
      var errSumCount = (!isScreenshotsFilterActive() && eventFilterMode !== "include" && hasStepOutcomeOnlyError()) ? 1 : 0;
      frames.forEach(function (_f, i) { if (momentMatchesStageFilter(i)) errSumCount++; });
      parts.push(errSumCount === 1 ? "1 error" : (errSumCount + " errors"));
    } else if (isScreenshotsFilterActive() && isInteractionFilterActive()) {
      var siCount = 0;
      frames.forEach(function (f, i) { if (f.kind === "frame" && momentHasInteraction(i)) siCount++; });
      parts.push(siCount === 1 ? "1 screenshot with interaction" : (siCount + " screenshots with interactions"));
    } else if (isScreenshotsFilterActive()) {
      parts.push(imageCount === 1 ? "1 screenshot" : (imageCount + " screenshots"));
    } else if (isInteractionFilterActive()) {
      var intCount = ((!isEventFilterActiveOnStage() || eventFilterAllowsUserPrompt()) && promptHasInteraction() ? 1 : 0) + ((!isEventFilterActiveOnStage() || eventFilterAllowsStepComments()) ? stepCommentsList().length : 0);
      frames.forEach(function (_f, i) { if (momentMatchesStageFilter(i)) intCount++; });
      parts.push(intCount === 1 ? "1 interaction" : (intCount + " interactions"));
    } else if (isEventFilterActiveOnStage()) {
      var efCount = 0;
      frames.forEach(function (_f, i) { if (momentMatchesStageFilter(i)) efCount++; });
      parts.push(efCount === 1 ? "1 step" : (efCount + " steps"));
      var efTokLabel = tokenPillLabel(stepTokens.total_tokens);
      if (efTokLabel) parts.push(efTokLabel);
    } else {
      var count = frames.length;
      parts.push(count === 1 ? "1 step" : (count + " steps"));
      var stepTokLabel = tokenPillLabel(stepTokens.total_tokens);
      if (stepTokLabel) parts.push(stepTokLabel);
    }
    modeSummaryEl.textContent = parts.join(" · ");
  }
  function countStepScreenshots() {
    var count = 0;
    for (var i = 0; i < frames.length; i++) {
      if (frames[i] && frames[i].kind === "frame") count++;
    }
    return count;
  }
  function countStepInteractions() {
    var count = 0;
    if (promptHasInteraction()) count++;
    for (var i = 0; i < frames.length; i++) {
      if (momentHasInteraction(i)) count++;
    }
    if (stepCommentsList().length > 0) count++;
    return count;
  }
  function syncFilterBarLayout() {
    var hasEntries = frames.length > 0;
    var hasPrompt = !!(doc.prompt && doc.prompt.length);
    var hasComments = !!(doc.comments && doc.comments.length);
    var hasOutcomeErr = hasStepOutcomeOnlyError();
    var hasSearchable = hasEntries || hasPrompt || hasComments || hasOutcomeErr;
    var showShotsBtn = hasEntries || hasPrompt;
    var showIntBtn = hasSearchable;
    var showErrBtn = hasEntries || hasPrompt || hasOutcomeErr;
    var hasScopeBtns = showShotsBtn || showIntBtn || showErrBtn;
    var hasEventPills = !!((contextKindsEl && contextKindsEl.childNodes.length > 0) || (textKindsEl && textKindsEl.childNodes.length > 0));
    var errCount = countStepErrors();
    var shotsLabel = "Screenshots (" + countStepScreenshots() + ")";
    var intLabel = "Interaction (" + countStepInteractions() + ")";
    var errLabel = "Errors (" + errCount + ")";
    screenshotsToggleBtns.forEach(function (btn) {
      btn.hidden = !showShotsBtn;
      btn.classList.toggle("is-on", screenshotsOnly);
      btn.setAttribute("aria-pressed", screenshotsOnly ? "true" : "false");
      var sp = btn.querySelector("span");
      if (sp && sp.textContent !== shotsLabel) sp.textContent = shotsLabel;
    });
    interactionToggleBtns.forEach(function (btn) {
      btn.hidden = !showIntBtn;
      btn.classList.toggle("is-on", interactionOnly);
      btn.setAttribute("aria-pressed", interactionOnly ? "true" : "false");
      var sp = btn.querySelector("span");
      if (sp && sp.textContent !== intLabel) sp.textContent = intLabel;
    });
    errorsToggleBtns.forEach(function (btn) {
      btn.hidden = !showErrBtn;
      btn.classList.toggle("is-on", errorsOnly);
      btn.classList.toggle("has-errors", errCount > 0);
      btn.setAttribute("aria-pressed", errorsOnly ? "true" : "false");
      var sp = btn.querySelector("span");
      if (sp && sp.textContent !== errLabel) sp.textContent = errLabel;
    });
    viewFilterSeps.forEach(function (sep) {
      sep.hidden = !(hasScopeBtns && hasEventPills);
    });
    viewFilterBars.forEach(function (bar) {
      bar.hidden = !(hasScopeBtns || hasEventPills);
    });
  }
  function syncTopFiltersUI() {
    syncFilterBarLayout();
    if (pinnedTipIndex >= 0 && !momentMatchesStageFilter(pinnedTipIndex)) {
      hideMarkerTip(true);
    }
    markerBars.forEach(function (bar, i) {
      bar.classList.toggle("is-filtered-out", !momentMatchesStageFilter(i));
    });
    if (scrub) {
      scrub.disabled = !frames.length || (hasActiveStageFilter() && nearestAllowedMomentIndex(0) < 0);
    }
  }
  function syncScreenshotsOnlyUI() {
    syncTopFiltersUI();
  }
  function nearestStageAllowedMomentIndex(from) {
    for (var i = from; i < frames.length; i++) {
      if (momentMatchesStageFilter(i)) return i;
    }
    for (var j = from - 1; j >= 0; j--) {
      if (momentMatchesStageFilter(j)) return j;
    }
    return -1;
  }
  function nearestAllowedMomentIndex(from) {
    for (var i = from; i < frames.length; i++) {
      if (momentMatchesPlayerFilter(i)) return i;
    }
    for (var j = from - 1; j >= 0; j--) {
      if (momentMatchesPlayerFilter(j)) return j;
    }
    return -1;
  }
  function reconcileActiveIndexAfterFilterChange() {
    if (activeTerms && activeTerms.length) {
      computeSearchMatches();
    }
    syncTopFiltersUI();
    updateModeSummary();
    if (!frames.length) return;
    if (!momentMatchesPlayerFilter(index)) {
      var nearPlay = nearestAllowedMomentIndex(index);
      if (nearPlay >= 0) {
        show(nearPlay, {instant: true, preserveStepPin: true});
      } else {
        if (playing) pause();
        var nearStage = isSearchFilterActive() ? nearestStageAllowedMomentIndex(index) : -1;
        if (nearStage >= 0) show(nearStage, {instant: true, preserveStepPin: true});
        else show(index, {instant: true, preserveStepPin: true});
      }
    } else {
      show(index, {instant: true, keepTextScroll: true, keepContextScroll: true, preserveStepPin: true});
    }
  }
  function nearestScreenshotIndex(from) {
    for (var i = from; i < frames.length; i++) {
      if (frames[i] && frames[i].kind === "frame") return i;
    }
    for (var j = from - 1; j >= 0; j--) {
      if (frames[j] && frames[j].kind === "frame") return j;
    }
    return -1;
  }
  function setScreenshotsOnly(on) {
    screenshotsOnly = !!on;
    api.screenshotsOnly = screenshotsOnly;
    var clearedErrors = false;
    if (screenshotsOnly && errorsOnly) {
      errorsOnly = false;
      api.errorsOnly = false;
      clearedErrors = true;
    }
    if (screenshotsOnly && eventFilterMode === "include" && !(eventFilters.length === 1 && eventFilters[0] === "artifact")) {
      setEventFilterState("all", []);
    }
    try {
      var sp = new URLSearchParams(location.search);
      if (screenshotsOnly) sp.set("screenshots", "1");
      else sp.delete("screenshots");
      if (clearedErrors) {
        sp.delete("errors");
        sp.delete("has_errors");
        sp.delete("with_errors");
      }
      syncEventFilterParam(sp);
      var qs = sp.toString();
      history.replaceState(null, "", location.pathname + (qs ? ("?" + qs) : ""));
    } catch (e) {}
    reconcileActiveIndexAfterFilterChange();
    renderEventFilters();
    refreshActiveModeViews();
    rebuildSearch({jump: false, syncURL: false});
  }
  function setInteractionOnly(on) {
    interactionOnly = !!on;
    api.interactionOnly = interactionOnly;
    try {
      var sp = new URLSearchParams(location.search);
      if (interactionOnly) sp.set("interaction", "1");
      else sp.delete("interaction");
      var qs = sp.toString();
      history.replaceState(null, "", location.pathname + (qs ? ("?" + qs) : ""));
    } catch (e) {}
    syncViewVisibility();
    reconcileActiveIndexAfterFilterChange();
    renderEventFilters();
    refreshActiveModeViews();
    rebuildSearch({jump: false, syncURL: false});
  }
  function setErrorsOnly(on) {
    errorsOnly = !!on;
    api.errorsOnly = errorsOnly;
    var clearedShots = false;
    if (errorsOnly && screenshotsOnly) {
      screenshotsOnly = false;
      api.screenshotsOnly = false;
      clearedShots = true;
    }
    if (errorsOnly && eventFilterMode === "include" && eventFilters.length === 1 && eventFilters[0] === "artifact") {
      setEventFilterState("all", []);
    }
    try {
      var sp = new URLSearchParams(location.search);
      if (errorsOnly) sp.set("errors", "1");
      else {
        sp.delete("errors");
        sp.delete("has_errors");
        sp.delete("with_errors");
      }
      if (clearedShots) sp.delete("screenshots");
      syncEventFilterParam(sp);
      var qs = sp.toString();
      history.replaceState(null, "", location.pathname + (qs ? ("?" + qs) : ""));
    } catch (e) {}
    syncViewVisibility();
    reconcileActiveIndexAfterFilterChange();
    renderEventFilters();
    refreshActiveModeViews();
    rebuildSearch({jump: false, syncURL: false});
  }
  screenshotsToggleBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      setScreenshotsOnly(!screenshotsOnly);
    });
  });
  interactionToggleBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      setInteractionOnly(!interactionOnly);
    });
  });
  errorsToggleBtns.forEach(function (btn) {
    btn.addEventListener("click", function () {
      setErrorsOnly(!errorsOnly);
    });
  });
  function syncViewVisibility() {
    var hasEntries = frames.length > 0;
    var hasPrompt = !!(doc.prompt && doc.prompt.length);
    var hasComments = !!(doc.comments && doc.comments.length);
    var hasOutcomeErr = hasStepOutcomeOnlyError();
    var hasSearchable = hasEntries || hasPrompt || hasComments || hasOutcomeErr;
    var isText = viewMode === "raw";
    var isContext = viewMode === "context";
    var isPreview = viewMode === "preview";
    var empty = document.getElementById("empty");
    var stage = document.getElementById("stage");
    if (viewBarEl) viewBarEl.hidden = !hasSearchable;
    if (modeSegEl) modeSegEl.hidden = !hasSearchable;
    if (empty) empty.hidden = hasEntries || ((isPreview || (isStepFilterScopeView() && interactionOnly)) && (hasPrompt || hasComments)) || (isStepFilterScopeView() && errorsOnly && hasOutcomeErr);
    if (stage) stage.hidden = !hasEntries;
    if (transportEl) transportEl.hidden = !hasEntries;
    if (toolsEl) toolsEl.hidden = !doc.can_write || !hasEntries;
    if (textViewEl) textViewEl.hidden = !(hasEntries || (interactionOnly && hasSearchable) || (errorsOnly && hasOutcomeErr)) || !isText;
    if (contextViewEl) contextViewEl.hidden = !(hasEntries || (interactionOnly && hasSearchable) || (errorsOnly && hasOutcomeErr)) || !isContext;
    if (previewViewEl) previewViewEl.hidden = !hasSearchable || !isPreview;
    if (modeTextBtn) {
      modeTextBtn.classList.toggle("is-on", isText);
      modeTextBtn.setAttribute("aria-pressed", isText ? "true" : "false");
    }
    if (modeContextBtn) {
      modeContextBtn.classList.toggle("is-on", isContext);
      modeContextBtn.setAttribute("aria-pressed", isContext ? "true" : "false");
    }
    if (modePreviewBtn) {
      modePreviewBtn.classList.toggle("is-on", isPreview);
      modePreviewBtn.setAttribute("aria-pressed", isPreview ? "true" : "false");
    }
    if (copyTranscriptBtn) copyTranscriptBtn.hidden = !hasEntries;
    if (rawMdLink) rawMdLink.hidden = !hasEntries;
    syncTopFiltersUI();
    syncGoLiveButton();
  }
  function entrySearchBlob(f) {
    if (!f) return "";
    var badgeLabel = f.kind === "telemetry" ? telemetryBadge(f.event_kind, f.status).label : "";
    var hay = [
      f.kind, f.event_kind, badgeLabel, f.trigger, f.tool_name, f.harness, f.model, f.hostname, doc.hostname, f.status,
      f.text, f.args, f.result, f.command, f.cwd, f.shell,
      f.window_title, f.app, f.url, f.description, f.key_category, f.source,
      (f.annotations && f.annotations.comment) || "",
      f.element ? ((f.element.role || "") + " " + (f.element.tag || "") + " " + (f.element.type || "") + " " + (f.element.name || "")) : "",
      f.artifact ? ("artifact " + artifactKindLabel(f.artifact) + " " + (f.artifact.name || "") + " " + (f.artifact.text || "")) : ""
    ];
    if (f.annotations && f.annotations.notes) {
      f.annotations.notes.forEach(function (p) {
        hay.push(p.text || "");
        if (p.selected_text) hay.push(p.selected_text);
      });
    }
    if (f.annotations && f.annotations.strokes) {
      f.annotations.strokes.forEach(function (s) { if (s && s.text) hay.push(s.text); });
    }
    return hay.join("\n");
  }
  function entryMatchesTermSpec(f, tm, defaultScope) {
    var fld = tm.field || "";
    var ek = f.event_kind || "";
    if (fld === "has") {
      if (tm.value === "error" || tm.value === "errors") {
        if (f.kind === "command" && f.exit_code != null && f.exit_code !== 0) return true;
        if (f.kind === "telemetry" && f.status && /err|fail|deny|denied/i.test(f.status)) return true;
        return false;
      }
      if (tm.value === "screenshot" || tm.value === "screenshots" || tm.value === "frame" || tm.value === "frames") {
        return f.kind === "frame";
      }
      if (tm.value === "command" || tm.value === "commands" || tm.value === "cmd" || tm.value === "cmds") {
        return f.kind === "command";
      }
      return true;
    }
    if (fld === "is") {
      if (tm.value === "error" || tm.value === "failed" || tm.value === "err") {
        if (f.kind === "command" && f.exit_code != null && f.exit_code !== 0) return true;
        if (f.kind === "telemetry" && f.status && /err|fail|deny|denied/i.test(f.status)) return true;
        return false;
      }
      return true;
    }
    if (fld === "in") {
      if (tm.value === "prompts") return f.kind === "telemetry" && ek === "user_prompt";
      if (tm.value === "responses") return f.kind === "telemetry" && ek === "assistant_response";
      if (tm.value === "thoughts") return f.kind === "telemetry" && ek === "thought";
      if (tm.value === "tools") return f.kind === "telemetry" && (ek === "tool_call" || ek === "tool_result");
      if (tm.value === "commands") return f.kind === "command";
      if (tm.value === "frames") return f.kind === "frame";
      return true;
    }
    if (!fld && defaultScope) {
      if (defaultScope === "prompts") return f.kind === "telemetry" && ek === "user_prompt" && textMatchesTermSpecJS(f.text || "", tm);
      if (defaultScope === "responses") return f.kind === "telemetry" && ek === "assistant_response" && textMatchesTermSpecJS(f.text || "", tm);
      if (defaultScope === "thoughts") return f.kind === "telemetry" && ek === "thought" && textMatchesTermSpecJS(f.text || "", tm);
      if (defaultScope === "tools") return f.kind === "telemetry" && textMatchesTermSpecJS([f.tool_name || "", f.args || "", f.result || ""].join("\n"), tm);
      if (defaultScope === "commands") return f.kind === "command" && textMatchesTermSpecJS([f.command || "", f.cwd || "", f.shell || "", f.description || ""].join("\n"), tm);
      if (defaultScope === "frames") return f.kind === "frame" && textMatchesTermSpecJS([f.window_title || "", f.app || "", f.url || "", f.description || ""].join("\n"), tm);
    }
    switch (fld) {
      case "prompt": return f.kind === "telemetry" && ek === "user_prompt" && textMatchesTermSpecJS(f.text || "", tm);
      case "response": return f.kind === "telemetry" && ek === "assistant_response" && textMatchesTermSpecJS(f.text || "", tm);
      case "thought": return f.kind === "telemetry" && ek === "thought" && textMatchesTermSpecJS(f.text || "", tm);
      case "tool": return textMatchesTermSpecJS(f.tool_name || "", tm);
      case "args": return textMatchesTermSpecJS(f.args || "", tm);
      case "result": return textMatchesTermSpecJS(f.result || "", tm);
      case "cmd": return f.kind === "command" && textMatchesTermSpecJS([f.command || "", f.cwd || "", f.shell || "", f.description || ""].join("\n"), tm);
      case "cwd": return textMatchesTermSpecJS([f.cwd || "", doc.workspace || ""].join("\n"), tm);
      case "url": return textMatchesTermSpecJS(f.url || "", tm);
      case "window": return textMatchesTermSpecJS(f.window_title || "", tm);
      case "app": return textMatchesTermSpecJS([f.app || "", f.source || ""].join("\n"), tm);
      case "note": return textMatchesTermSpecJS([f.description || "", (f.annotations && f.annotations.comment) || ""].join("\n"), tm);
      case "title": return textMatchesTermSpecJS([doc.name || "", doc.session_title || "", f.window_title || ""].join("\n"), tm);
      case "session": return textMatchesTermSpecJS([doc.session_id || "", doc.conversation_id || "", doc.session_title || ""].join("\n"), tm);
      case "conv": return textMatchesTermSpecJS([doc.conversation_id || "", doc.session_id || ""].join("\n"), tm);
      case "repo": return textMatchesTermSpecJS(doc.git_repo || "", tm);
      case "branch": return textMatchesTermSpecJS(doc.git_branch || "", tm);
      case "host": return textMatchesTermSpecJS([f.hostname || "", doc.hostname || ""].join("\n"), tm);
      case "author": return textMatchesTermSpecJS(doc.owner_email || "", tm);
      case "harness": return textMatchesTermSpecJS([f.harness || "", doc.harness || ""].join("\n"), tm);
      case "model": return textMatchesTermSpecJS([f.model || "", doc.model || ""].join("\n"), tm);
      case "agent": return textMatchesTermSpecJS([doc.agent_name || "", doc.agent_role || ""].join("\n"), tm);
      default: return textMatchesTermSpecJS(entrySearchBlob(f), tm);
    }
  }
  function evalSearchExprEntryJS(node, f, defaultScope) {
    if (!node) return true;
    if (node.kind === "and") return evalSearchExprEntryJS(node.left, f, defaultScope) && evalSearchExprEntryJS(node.right, f, defaultScope);
    if (node.kind === "or") return evalSearchExprEntryJS(node.left, f, defaultScope) || evalSearchExprEntryJS(node.right, f, defaultScope);
    if (node.kind === "not") return !evalSearchExprEntryJS(node.left, f, defaultScope);
    if (node.kind === "term") return entryMatchesTermSpec(f, node.term, defaultScope);
    return true;
  }
  function entryMatchesQuery(f, terms) {
    if (!terms || !terms.length) return true;
    if (terms._ast) return evalSearchExprEntryJS(terms._ast, f, terms._scope || "");
    return textMatchesTerms(entrySearchBlob(f), terms);
  }
  function entryMatchesText(f, i) {
    if (screenshotsOnly && f.kind !== "frame") return false;
    if (interactionOnly && !momentHasInteraction(i)) return false;
    if (errorsOnly && !momentHasError(i)) return false;
    if (!frameMatchesActiveEventFilter(f)) return false;
    return entryMatchesQuery(f, activeTerms);
  }
  function buildContainedEventFilterDefs() {
    var stepCounts = Object.create(null);
    var activeCounts = Object.create(null);
    var dynamicOrder = [];
    var seenKeys = Object.create(null);
    var totalStepEvents = 0;
    var matchingAll = 0;
    var narrowCounts = interactionOnly || errorsOnly;
    frames.forEach(function (f, i) {
      if ((!screenshotsOnly || f.kind === "frame") && (!interactionOnly || momentHasInteraction(i)) && (!errorsOnly || momentHasError(i))) matchingAll++;
      var ek = frameEventFilterKey(f);
      if (!ek) return;
      totalStepEvents++;
      stepCounts[ek] = (stepCounts[ek] || 0) + 1;
      if ((!interactionOnly || momentHasInteraction(i)) && (!errorsOnly || momentHasError(i))) {
        activeCounts[ek] = (activeCounts[ek] || 0) + 1;
      }
      if (!seenKeys[ek]) {
        seenKeys[ek] = true;
        if (canonicalEventFilterOrder.indexOf(ek) < 0) dynamicOrder.push(ek);
      }
    });
    if (interactionOnly && !screenshotsOnly && !errorsOnly) {
      if (promptHasInteraction()) matchingAll++;
      if (stepCommentsList().length > 0) matchingAll++;
    } else if (errorsOnly && !screenshotsOnly && !interactionOnly && hasStepOutcomeOnlyError()) {
      matchingAll++;
    }
    if (eventFilterMode === "include") {
      eventFilters.forEach(function (ek) {
        if (!seenKeys[ek]) {
          seenKeys[ek] = true;
          if (canonicalEventFilterOrder.indexOf(ek) < 0) dynamicOrder.push(ek);
        }
      });
    }
    if (totalStepEvents === 0 && eventFilterMode !== "include") return [];
    var defs = [["all", "All", screenshotsOnly ? frames.length : matchingAll]];
    var orderedKeys = canonicalEventFilterOrder.concat(dynamicOrder);
    orderedKeys.forEach(function (k) {
      var forceShow = eventFilterMode === "include" && isEventFilterSelected(k);
      if (!stepCounts[k] && !forceShow) return;
      var c = narrowCounts ? (activeCounts[k] || 0) : (stepCounts[k] || 0);
      if (c > 0 || forceShow) {
        defs.push([k, eventFilterLabel(k), c]);
      }
    });
    if (defs.length <= 1) return [];
    return defs;
  }
  function applyEventFilterState(mode, nextKeys, forceAll) {
    setEventFilterState(mode, nextKeys);
    var onlyArtifactIncluded = eventFilterMode === "include" && eventFilters.length === 1 && eventFilters[0] === "artifact";
    var clearedShots = false;
    if (screenshotsOnly && (forceAll || !onlyArtifactIncluded)) {
      screenshotsOnly = false;
      if (typeof api === "object" && api) api.screenshotsOnly = false;
      clearedShots = true;
    }
    try {
      var sp = new URLSearchParams(location.search);
      if (clearedShots) sp.delete("screenshots");
      syncEventFilterParam(sp);
      var qs = sp.toString();
      history.replaceState(null, "", location.pathname + (qs ? ("?" + qs) : ""));
    } catch (e) {}
    reconcileActiveIndexAfterFilterChange();
    renderEventFilters();
    refreshActiveModeViews();
    rebuildSearch({jump: false, syncURL: false});
  }
  function currentEventFilterSignature() {
    if (eventFilterMode === "all") return "all";
    if (eventFilterMode === "exclude") return "exclude:" + excludedEventFilters.join(",");
    return "include:" + eventFilters.join(",");
  }
  function toggleEventFilter(nextKey) {
    var resolved = trimStr(nextKey || "all");
    if (!resolved || resolved === "all" || resolved === "frame") {
      if (bypassDefaultEventExclusions()) return;
      applyEventFilterState("all", [], true);
      return;
    }
    if (eventFilterMode === "all" || bypassDefaultEventExclusions()) {
      applyEventFilterState("include", [resolved], false);
      return;
    }
    if (eventFilterMode === "exclude") {
      var nextEx = excludedEventFilters.slice();
      var exIdx = nextEx.indexOf(resolved);
      if (exIdx >= 0) {
        nextEx.splice(exIdx, 1);
        if (!nextEx.length) {
          applyEventFilterState("all", [], true);
        } else {
          applyEventFilterState("exclude", nextEx, false);
        }
        return;
      }
      nextEx.push(resolved);
      var defs = buildContainedEventFilterDefs();
      var anyRemainingOn = false;
      for (var di = 0; di < defs.length; di++) {
        var dk = defs[di][0];
        if (dk !== "all" && nextEx.indexOf(dk) < 0) {
          anyRemainingOn = true;
          break;
        }
      }
      if (!anyRemainingOn && defs.length > 1) {
        applyEventFilterState("all", [], true);
      } else {
        applyEventFilterState("exclude", nextEx, false);
      }
      return;
    }
    var next = eventFilters.slice();
    var idx = next.indexOf(resolved);
    if (idx >= 0) next.splice(idx, 1);
    else next.push(resolved);
    if (!next.length) {
      applyEventFilterState("all", [], true);
    } else {
      applyEventFilterState("include", next, false);
    }
  }
  function setEventFilter(nextKey) {
    if (Array.isArray(nextKey)) {
      var parsedArr = parseEventFilterSpec(nextKey);
      applyEventFilterState(parsedArr.mode, parsedArr.keys, parsedArr.mode === "all");
      return;
    }
    var raw = trimStr(nextKey || "all");
    if (!raw || raw === "all" || raw === "frame") {
      applyEventFilterState("all", [], true);
      return;
    }
    if (raw === "default") {
      applyEventFilterState("all", [], true);
      return;
    }
    if (raw.indexOf(",") >= 0 || raw.charAt(0) === "-" || raw.charAt(0) === "!") {
      var parsedSpec = parseEventFilterSpec(raw);
      applyEventFilterState(parsedSpec.mode, parsedSpec.keys, parsedSpec.mode === "all");
      return;
    }
    toggleEventFilter(raw);
  }
  function populateEventFilterHost(host, defs) {
    if (!host) return;
    function pillOn(d) {
      if (screenshotsOnly) return eventFilterMode === "include" && d[0] === "artifact" && isEventFilterSelected("artifact");
      if (bypassDefaultEventExclusions()) return d[0] === "all";
      return isEventFilterSelected(d[0]);
    }
    var sig = defs.map(function (d) { return [d[0], d[1], d[2], pillOn(d) ? 1 : 0].join("\u0001"); }).join("\u0002");
    if (host._pillSig === sig) return;
    host._pillSig = sig;
    host.textContent = "";
    defs.forEach(function (d) {
      var isOn = pillOn(d);
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "kind-pill" + (isOn ? " is-on" : "");
      btn.setAttribute("data-kind-filter", d[0]);
      btn.setAttribute("aria-pressed", isOn ? "true" : "false");
      btn.textContent = d[1] + " (" + d[2] + ")";
      btn.addEventListener("click", function () {
        toggleEventFilter(d[0]);
      });
      host.appendChild(btn);
    });
  }
  function renderEventFilters() {
    var defs = buildContainedEventFilterDefs();
    populateEventFilterHost(textKindsEl || document.getElementById("textkinds"), defs);
    populateEventFilterHost(contextKindsEl || document.getElementById("contextkinds"), defs);
    syncFilterBarLayout();
  }
  function renderTextKinds() {
    renderEventFilters();
  }
  function syncTextCollapseAllBtn() {
    var list = document.getElementById("textlist");
    if (!textCollapseAllBtn || !list) return;
    var entries = list.querySelectorAll(".text-entry[data-collapsible='true']");
    if (!entries.length) {
      textCollapseAllBtn.hidden = true;
      return;
    }
    textCollapseAllBtn.hidden = false;
    var allCollapsed = true;
    for (var k = 0; k < entries.length; k++) {
      if (entries[k].getAttribute("data-collapsed") !== "true") {
        allCollapsed = false;
        break;
      }
    }
    textCollapseAllBtn.textContent = allCollapsed ? "Expand all" : "Collapse all";
    textCollapseAllBtn.setAttribute("aria-pressed", allCollapsed ? "true" : "false");
  }

  if (textCollapseAllBtn) {
    textCollapseAllBtn.addEventListener("click", function () {
      var list = document.getElementById("textlist");
      if (!list) return;
      var entries = list.querySelectorAll(".text-entry[data-collapsible='true']");
      if (!entries.length) return;
      var allCollapsed = true;
      for (var k = 0; k < entries.length; k++) {
        if (entries[k].getAttribute("data-collapsed") !== "true") {
          allCollapsed = false;
          break;
        }
      }
      var targetCollapse = !allCollapsed;
      var snap = captureScrollState(list, ".text-entry");
      Array.prototype.forEach.call(entries, function (el) {
        var fk = el.getAttribute("data-frame-key");
        if (!fk) return;
        if (targetCollapse) collapsedTextEvents[fk] = true;
        else delete collapsedTextEvents[fk];
      });
      renderTextList();
      restoreScrollState(list, ".text-entry", snap);
    });
  }

  function sameFrameContent(a, b) {
    if (a === b) return true;
    if (!a || !b) return false;
    var k;
    for (k in b) {
      if (k === "_order" || k === "_stamp" || a[k] === b[k]) continue;
      if (typeof a[k] !== "object" || typeof b[k] !== "object" || JSON.stringify(a[k]) !== JSON.stringify(b[k])) return false;
    }
    for (k in a) if (!(k in b)) return false;
    return true;
  }
  // textEntryContext is everything outside the frame that a text entry's markup
  // and handlers depend on.
  function textEntryContext() {
    return [frames.length ? frames[0].ts : "", activeTerms.join("\u0001"), interactionOnly, screenshotsOnly, errorsOnly, tool, !!doc.can_write, askUpsellStateSig()].join("\u0002");
  }
  // reusableTextEntries maps moment index to the entry already on the page for
  // it. An entry with pins, drawings or a note is always rebuilt, because local
  // edits to those can be ahead of the frame it was built from.
  function reusableTextEntries(list, ctx) {
    var out = Object.create(null);
    var kids = list.children;
    for (var k = 0; k < kids.length; k++) {
      var li = kids[k];
      var i = li._momentIdx;
      if (i == null || !li._plain || li._ctx !== ctx || !frames[i] || momentHasInteraction(i)) continue;
      if (sameFrameContent(li._frame, frames[i])) out[i] = li;
    }
    return out;
  }
  // renderTextList rebuilds the list. A live update passes reuse, which keeps
  // the entries whose moment did not change, so one new event does not lay out
  // the whole run again. That caller also owns the scroll position.
  function renderTextList(opts) {
    var list = document.getElementById("textlist");
    if (!list) return;
    var reuse = !!(opts && opts.reuse);
    var txtScrollSnap = reuse ? null : captureScrollState(list, ".text-entry");
    var entryCtx = textEntryContext();
    var kept = reuse ? reusableTextEntries(list, entryCtx) : Object.create(null);
    var keptEls = [];
    for (var keptIdx in kept) keptEls.push(kept[keptIdx]);
    var reusedTxtImgs = harvestImagesBySrc(list, "img.text-shot", keptEls);
    Array.prototype.forEach.call(list.querySelectorAll(".text-entry[data-frame-key]"), function (oldLi) {
      var dEl = oldLi.querySelector("details.artifact-src");
      if (dEl) {
        var oldFk = oldLi.getAttribute("data-frame-key");
        if (!dEl.open) closedArtifactKeys[oldFk] = true;
        else delete closedArtifactKeys[oldFk];
      }
    });
    var txtNodes = [];
    var txtFrag = {appendChild: function (el) { txtNodes.push(el); }};
    var shown = 0;
    var txtShotCount = 0;
    if (interactionOnly && !screenshotsOnly && !errorsOnly && eventFilterAllowsUserPrompt() && promptHasInteraction()) {
      var pTxtBlob = [doc.prompt || "", promptAnn.comment || ""];
      (momentPinsRef(-1) || []).forEach(function (pn) { if (pn) { pTxtBlob.push(pn.text || ""); pTxtBlob.push(pn.selected_text || ""); } });
      if (!activeTerms.length || textMatchesTerms(pTxtBlob.join("\n"), activeTerms)) {
        shown++;
        var pLi = document.createElement("li");
        pLi.className = "text-entry";
        pLi.setAttribute("data-entry-kind", "user_prompt");
        pLi.setAttribute("data-collapsible", "false");
        pLi.addEventListener("click", function (ev) {
          if (ev.target && ev.target.closest && ev.target.closest("button, a, summary")) return;
          var pCard = document.getElementById("promptcard");
          if (pCard && pCard.scrollIntoView) pCard.scrollIntoView({block: "nearest"});
        });
        var pHead = document.createElement("div");
        pHead.className = "text-entry-head";
        var pLeft = document.createElement("div");
        pLeft.className = "text-entry-title";
        var pBadge = document.createElement("span");
        pBadge.className = "trace-badge";
        pBadge.textContent = "PROMPT INTERACTION";
        pLeft.appendChild(pBadge);
        pHead.appendChild(pLeft);
        pLi.appendChild(pHead);
        var pBody = document.createElement("div");
        pBody.className = "text-entry-body";
        if (doc.prompt) {
          var pPre = document.createElement("pre");
          pPre.className = "text-pre";
          pPre.setAttribute("data-trace-field", "prompt");
          pPre.innerHTML = highlightWithPinQuotes(doc.prompt, activeTerms, momentPinsRef(-1) || [], -1, "prompt");
          pBody.appendChild(pPre);
        }
        var pLines = formatUserInteractionLines(-1, promptAnn, "title");
        if (pLines.length) {
          var pNotesBox = document.createElement("div");
          pNotesBox.className = "text-notes";
          setHighlightedText(pNotesBox, pLines.join("\n"), activeTerms);
          pBody.appendChild(pNotesBox);
        }
        pLi.appendChild(pBody);
        txtFrag.appendChild(pLi);
      }
    }
    frames.forEach(function (f, i) {
      if (!entryMatchesText(f, i)) return;
      shown++;
      if (f.kind === "frame" && !f.artifact && f.image_url) txtShotCount++;
      if (kept[i]) {
        kept[i].classList.toggle("is-active", i === index);
        txtFrag.appendChild(kept[i]);
        return;
      }
      var li = document.createElement("li");
      li._momentIdx = i;
      li._frame = f;
      li._ctx = entryCtx;
      li._plain = !momentHasInteraction(i);
      var fKey = frameIdentity(f);
      var accentKind = frameIsError(f) ? "error" : (f.kind === "telemetry" ? (f.event_kind || "session") : (f.kind === "command" ? "command" : (f.artifact ? "artifact" : (f.trigger === "click" ? "click" : "frame"))));
      li.className = "text-entry" + (i === index ? " is-active" : "");
      li.setAttribute("data-index", String(i));
      li.setAttribute("data-frame-key", fKey);
      li.setAttribute("data-entry-kind", accentKind);
      li.addEventListener("click", function (ev) {
        if (ev.target && ev.target.closest && ev.target.closest("button, a, summary, .inline-pin-pop")) return;
        var sel = window.getSelection && window.getSelection();
        if (sel && !sel.isCollapsed && trimStr(sel.toString())) return;
        pause();
        show(i, {keepTextScroll: true});
      });

      var entryBody = document.createElement("div");
      entryBody.className = "text-entry-body";

      var entryPinList = momentPinsRef(i) || [];
      if (f.kind === "telemetry") {
        var tName = f.tool_name || ((f.event_kind === "tool_call" || f.event_kind === "tool_result") ? f.text : "");
        var bodyTxt = f.text || "";
        if ((f.event_kind === "tool_call" || f.event_kind === "tool_result") && bodyTxt === tName) bodyTxt = "";
        if (bodyTxt) {
          var pre = document.createElement("pre");
          pre.className = "text-pre";
          pre.setAttribute("data-trace-field", "text");
          pre.innerHTML = highlightWithPinQuotes(bodyTxt, activeTerms, entryPinList, i, "text");
          entryBody.appendChild(pre);
        }
        if (f.args) {
          var argSec = document.createElement("div");
          argSec.className = "trace-sec";
          var argLbl = document.createElement("span");
          argLbl.className = "trace-sec-label";
          argLbl.textContent = "Arguments";
          var argPre = document.createElement("pre");
          argPre.className = "trace-code";
          argPre.setAttribute("data-trace-field", "args");
          argPre.innerHTML = highlightWithPinQuotes(f.args, activeTerms, entryPinList, i, "args");
          argSec.appendChild(argLbl);
          argSec.appendChild(argPre);
          if (f.args_deferred) argSec.appendChild(createDeferredBarNode(f.id, "args", f.args_bytes));
          entryBody.appendChild(argSec);
        }
        if (f.result) {
          var resSec = document.createElement("div");
          resSec.className = "trace-sec";
          var resLbl = document.createElement("span");
          resLbl.className = "trace-sec-label";
          resLbl.textContent = "Result";
          var resPre = document.createElement("pre");
          resPre.className = "trace-code";
          resPre.setAttribute("data-trace-field", "result");
          resPre.innerHTML = highlightWithPinQuotes(f.result, activeTerms, entryPinList, i, "result");
          resSec.appendChild(resLbl);
          resSec.appendChild(resPre);
          if (f.result_deferred) resSec.appendChild(createDeferredBarNode(f.id, "output", f.result_bytes));
          entryBody.appendChild(resSec);
        }
        if (shouldShowAskUpsellForFrame(f, i)) {
          var txtUpsellWrap = document.createElement("div");
          txtUpsellWrap.className = "ask-upsell-wrap";
          txtUpsellWrap.innerHTML = renderAskUpsellHTML(true);
          txtUpsellWrap.addEventListener("click", function (ev) {
            if (ev.target && ev.target.closest && ev.target.closest("a, button")) {
              ev.stopPropagation();
            }
          });
          entryBody.appendChild(txtUpsellWrap);
        }
      } else if (f.kind === "command") {
        var cmdPre = document.createElement("pre");
        cmdPre.className = "trace-code";
        cmdPre.setAttribute("data-trace-field", "command");
        cmdPre.innerHTML = "<span class=\"term-prompt\">$ </span>" + highlightWithPinQuotes(f.command || "", activeTerms, entryPinList, i, "command");
        entryBody.appendChild(cmdPre);
        var cMeta = [f.cwd, f.shell, f.redacted ? "redacted" : "", f.truncated ? "truncated" : ""].filter(Boolean).join(" · ");
        if (cMeta) {
          var cm = document.createElement("div");
          cm.className = "text-subline muted";
          setHighlightedText(cm, cMeta, activeTerms);
          entryBody.appendChild(cm);
        }
      } else if (f.artifact) {
        if (f.image_url) {
          var aMedia = document.createElement("div");
          aMedia.className = "text-media";
          var aShotWrap = document.createElement("div");
          aShotWrap.className = "entry-shot-wrap";
          var aImg = takeHarvestedImage(reusedTxtImgs, f.image_url, "text-shot", (f.artifact.name || "artifact") + " #" + f.seq, framePreviewURL(f), frameIntrinsicDims(f));
          aShotWrap.appendChild(aImg);
          attachEntryAnnotationSurface(aShotWrap, i);
          aMedia.appendChild(aShotWrap);
          entryBody.appendChild(aMedia);
        }
        if (f.artifact.text) {
          var srcBox = document.createElement("details");
          srcBox.className = "artifact-src";
          srcBox.open = !closedArtifactKeys[fKey];
          var srcSum = document.createElement("summary");
          srcSum.textContent = "Markdown source";
          var srcPre = document.createElement("pre");
          srcPre.className = "trace-code";
          setHighlightedText(srcPre, f.artifact.text, activeTerms);
          srcBox.appendChild(srcSum);
          srcBox.appendChild(srcPre);
          srcBox.addEventListener("toggle", function () {
            if (!srcBox.open) closedArtifactKeys[fKey] = true;
            else delete closedArtifactKeys[fKey];
          });
          entryBody.appendChild(srcBox);
        }
      } else {
        if (f.image_url) {
          var fMedia = document.createElement("div");
          fMedia.className = "text-media";
          var fShotWrap = document.createElement("div");
          fShotWrap.className = "entry-shot-wrap";
          var fImg = takeHarvestedImage(reusedTxtImgs, f.image_url, "text-shot", "frame " + f.seq, framePreviewURL(f), frameIntrinsicDims(f));
          fShotWrap.appendChild(fImg);
          attachEntryAnnotationSurface(fShotWrap, i);
          fMedia.appendChild(fShotWrap);
          entryBody.appendChild(fMedia);
        }
        var fBits = [];
        if (f.trigger === "click" && (f.x || f.y)) fBits.push("click at (" + f.x + ", " + f.y + ")");
        if (f.key_category) fBits.push("key: " + f.key_category);
        if (f.element) {
          var elRole = f.element.role || (f.element.tag ? String(f.element.tag).toLowerCase() : "");
          var elDesc = [elRole, f.element.name ? ("\"" + f.element.name + "\"") : ""].filter(Boolean).join(" ");
          if (elDesc) fBits.push("target: " + elDesc);
        }
        if (fBits.length || f.url) {
          var ctxRow = document.createElement("div");
          ctxRow.className = "text-subline";
          if (fBits.length) {
            var act = document.createElement("span");
            setHighlightedText(act, fBits.join(" · "), activeTerms);
            ctxRow.appendChild(act);
          }
          if (f.url) {
            if (fBits.length) {
              var sep = document.createElement("span");
              sep.className = "muted";
              sep.textContent = " · ";
              ctxRow.appendChild(sep);
            }
            var uBtn = document.createElement("button");
            uBtn.type = "button";
            uBtn.className = "link text-url";
            setHighlightedText(uBtn, f.url, activeTerms);
            uBtn.addEventListener("click", function () {
              window.open(f.url, "_blank", "noopener,noreferrer");
            });
            ctxRow.appendChild(uBtn);
          }
          entryBody.appendChild(ctxRow);
        }
      }

      var curEntryAnn = (i === index) ? {comment: (f.annotations && f.annotations.comment) || "", notes: pins, strokes: strokes} : (f.annotations || {});
      var noteLines = [];
      if (!interactionOnly && f.description) noteLines.push("Agent note: " + f.description);
      formatUserInteractionLines(i, curEntryAnn, "title").forEach(function (uln) {
        noteLines.push(uln);
      });
      if (noteLines.length) {
        var notesBox = document.createElement("div");
        notesBox.className = "text-notes";
        setHighlightedText(notesBox, noteLines.join("\n"), activeTerms);
        entryBody.appendChild(notesBox);
      }

      var hasEntryBody = entryBody.childNodes.length > 0;
      var isEntryCollapsed = hasEntryBody && !!collapsedTextEvents[fKey];
      var previewText = frameCollapsedPreview(f);
      li.setAttribute("data-collapsible", hasEntryBody ? "true" : "false");
      li.setAttribute("data-collapsed", isEntryCollapsed ? "true" : "false");
      if (isEntryCollapsed) li.classList.add("is-collapsed");

      var head = document.createElement("div");
      head.className = "text-entry-head";
      var left = document.createElement("div");
      left.className = "text-entry-title";

      var collapseBtn = null;
      if (hasEntryBody) {
        collapseBtn = document.createElement("button");
        collapseBtn.type = "button";
        collapseBtn.className = "text-collapse-btn";
        collapseBtn.setAttribute("data-text-event-toggle", "1");
        collapseBtn.setAttribute("data-ui-chrome", "1");
        collapseBtn.setAttribute("aria-expanded", isEntryCollapsed ? "false" : "true");
        var txtAria = (isEntryCollapsed ? "Expand" : "Collapse") + " event";
        collapseBtn.setAttribute("aria-label", txtAria);
        collapseBtn.appendChild(createChevronSVG());
        left.appendChild(collapseBtn);
      }

      var ord = document.createElement("span");
      ord.className = "text-ord";
      ord.textContent = String(i + 1).padStart(2, "0");
      left.appendChild(ord);

      var badge = document.createElement("span");
      badge.className = "trace-badge";
      if (f.kind === "telemetry") {
        var tb = telemetryBadge(f.event_kind, f.status);
        if (tb.err) badge.classList.add("is-err");
        setHighlightedText(badge, tb.label, activeTerms);
        left.appendChild(badge);
        var toolName = f.tool_name || ((f.event_kind === "tool_call" || f.event_kind === "tool_result") ? f.text : "");
        if (toolName) {
          var tp = document.createElement("code");
          tp.className = "trace-pill";
          setHighlightedText(tp, toolName, activeTerms);
          left.appendChild(tp);
        }
        if (f.harness) {
          var hs = document.createElement("a");
          hs.className = "trace-sub trace-tag-link";
          hs.href = buildFilterNavURL("runs", {harness: f.harness});
          hs.title = "Filter runs by harness: " + f.harness;
          setHighlightedText(hs, f.harness, activeTerms);
          hs.addEventListener("click", function (ev) { ev.stopPropagation(); });
          left.appendChild(hs);
        }
        if (f.model) {
          var ms = document.createElement("a");
          ms.className = "trace-sub trace-tag-link";
          ms.href = buildFilterNavURL("runs", {model: f.model});
          ms.title = "Filter runs by model: " + f.model;
          setHighlightedText(ms, f.model, activeTerms);
          ms.addEventListener("click", function (ev) { ev.stopPropagation(); });
          left.appendChild(ms);
        }
        var tTok = tokenPillLabel(eventTotalTokens(f));
        if (tTok) {
          var tkEl = document.createElement("span");
          tkEl.className = "trace-tokens";
          tkEl.textContent = tTok;
          left.appendChild(tkEl);
        }
        if (f.status && String(f.status).toUpperCase() !== "STATUS_CODE_UNSET") {
          var stEl = document.createElement("span");
          stEl.className = tb.err ? "bad" : "trace-sub";
          setHighlightedText(stEl, f.status, activeTerms);
          left.appendChild(stEl);
        }
        var tdur = durationText(f.duration_ms);
        if (tdur) {
          var ds = document.createElement("span");
          ds.className = "trace-sub";
          ds.textContent = tdur;
          left.appendChild(ds);
        }
      } else if (f.kind === "command") {
        var failed = f.exit_code != null && f.exit_code !== 0;
        if (failed) badge.classList.add("is-err");
        badge.textContent = (failed ? "COMMAND FAILED #" : "SHELL COMMAND #") + f.seq;
        left.appendChild(badge);
        var ex = document.createElement("span");
        ex.className = f.exit_code == null ? "trace-sub" : (f.exit_code === 0 ? "ok-pill" : "bad-pill");
        ex.textContent = f.exit_code == null ? "exit —" : ("exit " + f.exit_code);
        left.appendChild(ex);
        var cdur = durationText(f.duration_ms);
        if (cdur) {
          var cds = document.createElement("span");
          cds.className = "trace-sub";
          cds.textContent = cdur;
          left.appendChild(cds);
        }
      } else if (f.artifact) {
        badge.textContent = "ARTIFACT #" + f.seq;
        badge.classList.add("is-artifact");
        left.appendChild(badge);
        var akind = document.createElement("span");
        akind.className = "trace-sub";
        setHighlightedText(akind, artifactKindLabel(f.artifact), activeTerms);
        left.appendChild(akind);
        var aname = document.createElement("code");
        aname.className = "trace-pill";
        setHighlightedText(aname, f.artifact.name || f.window_title || "artifact", activeTerms);
        left.appendChild(aname);
        if (f.artifact.pages > 1) {
          var apg = document.createElement("span");
          apg.className = "trace-sub";
          apg.textContent = "page " + f.artifact.page + " / " + f.artifact.pages;
          left.appendChild(apg);
        }
      } else {
        badge.textContent = "SCREENSHOT #" + f.seq;
        left.appendChild(badge);
        var trig = document.createElement("span");
        trig.className = "trace-sub";
        setHighlightedText(trig, f.trigger || "frame", activeTerms);
        left.appendChild(trig);
        if (f.app || f.window_title) {
          var win = document.createElement("span");
          win.className = "text-win";
          setHighlightedText(win, [f.app, f.window_title].filter(Boolean).join(" · "), activeTerms);
          left.appendChild(win);
        }
      }

      var txtPreviewEl = document.createElement("span");
      txtPreviewEl.className = "text-collapsed-preview";
      txtPreviewEl.setAttribute("data-ui-chrome", "1");
      txtPreviewEl.textContent = (isEntryCollapsed && previewText) ? previewText : "";
      txtPreviewEl.hidden = !(isEntryCollapsed && previewText);
      left.appendChild(txtPreviewEl);

      head.appendChild(left);

      var right = document.createElement("div");
      right.className = "text-entry-actions";
      right.setAttribute("data-ui-chrome", "1");
      var clk = shortClock(f.ts);
      var rel = relativeOffset(f.ts);
      if (clk || rel) {
        var when = document.createElement("span");
        when.className = "text-when";
        when.textContent = [clk, rel ? ("(" + rel + ")") : ""].filter(Boolean).join(" ");
        right.appendChild(when);
      }
      var txtCopyBtn = document.createElement("button");
      txtCopyBtn.type = "button";
      txtCopyBtn.className = "ghost btn-xs copy-url-btn";
      txtCopyBtn.setAttribute("data-ui-chrome", "1");
      txtCopyBtn.setAttribute("data-copy-step-idx", String(i));
      txtCopyBtn.title = "Copy URL to step #" + (i + 1) + " (?step=" + (i + 1) + ")";
      txtCopyBtn.textContent = "Copy URL";
      txtCopyBtn.addEventListener("click", function (ev) {
        ev.stopPropagation();
        copyViewerTarget(txtCopyBtn, {scope: "step", stepIndex: i, preserveQuery: true}, "Copy URL");
      });
      right.appendChild(txtCopyBtn);
      var txtShareBtn = document.createElement("button");
      txtShareBtn.type = "button";
      txtShareBtn.className = "ghost btn-xs share-url-btn";
      txtShareBtn.setAttribute("data-ui-chrome", "1");
      txtShareBtn.setAttribute("data-share-step-idx", String(i));
      txtShareBtn.setAttribute("aria-haspopup", "dialog");
      txtShareBtn.title = "Share step #" + (i + 1);
      txtShareBtn.textContent = "Share";
      txtShareBtn.addEventListener("click", function (ev) {
        ev.stopPropagation();
        pause();
        if (index !== i) show(i, {keepTextScroll: true});
        else syncSelectedStepInURL(true);
        if (typeof openViewerSharePopover === "function") {
          openViewerSharePopover(txtShareBtn, {scope: "step", stepIndex: i});
        }
      });
      right.appendChild(txtShareBtn);
      if (canFlagWatchtower && f.kind === "telemetry" && f.event_kind === "security_gate") {
        var txtSg = parseSecurityGateMeta(f);
        if (txtSg && txtSg.alertId && txtSg.action === "deny") {
          var txtUpBtn = document.createElement("button");
          txtUpBtn.type = "button";
          txtUpBtn.className = "ghost btn-xs wt-upvote-step-btn" + (isSecurityGateUpvoted(txtSg) ? " is-upvoted" : "");
          txtUpBtn.setAttribute("data-ui-chrome", "1");
          txtUpBtn.setAttribute("data-wt-sg-decision", "upvote");
          txtUpBtn.setAttribute("data-wt-sg-alert", txtSg.alertId);
          txtUpBtn.setAttribute("data-wt-sg-step-idx", String(i));
          txtUpBtn.disabled = !!wtGateVoteInFlight[txtSg.alertId];
          txtUpBtn.title = "Upvote blocked step for admin approval in Watchtower (relax DENY → ASK)";
          txtUpBtn.textContent = securityGateUpvoteBtnText(txtSg, true);
          txtUpBtn.addEventListener("click", function (ev) {
            ev.stopPropagation();
            submitSecurityGateDecision(i, txtSg.alertId, "upvote");
          });
          right.appendChild(txtUpBtn);
        }
      }
      if (canFlagWatchtower) {
        var txtFlagBtn = document.createElement("button");
        txtFlagBtn.type = "button";
        txtFlagBtn.className = "ghost btn-xs flag-step-btn" + (isStepIndexFlagged(i) ? " is-flagged" : "");
        txtFlagBtn.setAttribute("data-ui-chrome", "1");
        txtFlagBtn.setAttribute("data-flag-step-idx", String(i));
        txtFlagBtn.setAttribute("aria-haspopup", "dialog");
        txtFlagBtn.title = "Flag step #" + (i + 1) + " for Watchtower review";
        txtFlagBtn.textContent = isStepIndexFlagged(i) ? "Flagged" : "Flag";
        txtFlagBtn.addEventListener("click", function (ev) {
          ev.stopPropagation();
          pause();
          if (index !== i) show(i, {keepTextScroll: true});
          openWatchtowerFlagPopover(txtFlagBtn, i);
        });
        right.appendChild(txtFlagBtn);
      }
      var jump = document.createElement("button");
      jump.type = "button";
      jump.className = "ghost btn-xs text-jump";
      jump.textContent = "Show in context";
      jump.addEventListener("click", function () {
        pause();
        if (collapsedCtxEvents[fKey]) {
          delete collapsedCtxEvents[fKey];
          ctxDirty = true;
        }
        setView("context");
        show(i);
      });
      right.appendChild(jump);
      head.appendChild(right);
      li.appendChild(head);

      if (hasEntryBody) {
        entryBody.hidden = isEntryCollapsed;
        li.appendChild(entryBody);
        collapseBtn.addEventListener("click", function (ev) {
          ev.stopPropagation();
          var nextCol = !collapsedTextEvents[fKey];
          if (nextCol) collapsedTextEvents[fKey] = true;
          else delete collapsedTextEvents[fKey];
          li.classList.toggle("is-collapsed", nextCol);
          li.setAttribute("data-collapsed", nextCol ? "true" : "false");
          entryBody.hidden = nextCol;
          collapseBtn.setAttribute("aria-expanded", nextCol ? "false" : "true");
          var nextTxtAria = (nextCol ? "Expand" : "Collapse") + " event";
          collapseBtn.setAttribute("aria-label", nextTxtAria);
          txtPreviewEl.textContent = (nextCol && previewText) ? previewText : "";
          txtPreviewEl.hidden = !(nextCol && previewText);
          syncTextCollapseAllBtn();
        });
      }

      txtFrag.appendChild(li);
    });
    if (interactionOnly && !screenshotsOnly && !errorsOnly && eventFilterAllowsStepComments()) {
      var matchingStepCmts = stepCommentsList().filter(function (c) {
        return !activeTerms.length || textMatchesTerms((c.author || "") + "\n" + (c.text || ""), activeTerms);
      });
      if (matchingStepCmts.length) {
        shown++;
        var scLi = document.createElement("li");
        scLi.className = "text-entry";
        scLi.setAttribute("data-entry-kind", "comment");
        scLi.setAttribute("data-collapsible", "false");
        scLi.addEventListener("click", function () {
          var th = document.getElementById("threadsec");
          if (th && th.scrollIntoView) th.scrollIntoView({block: "nearest"});
        });
        var scHead = document.createElement("div");
        scHead.className = "text-entry-head";
        var scLeft = document.createElement("div");
        scLeft.className = "text-entry-title";
        var scBadge = document.createElement("span");
        scBadge.className = "trace-badge";
        scBadge.textContent = "STEP COMMENTS";
        scLeft.appendChild(scBadge);
        var scSub = document.createElement("span");
        scSub.className = "trace-sub";
        scSub.textContent = matchingStepCmts.length === 1 ? "1 comment" : (matchingStepCmts.length + " comments");
        scLeft.appendChild(scSub);
        scHead.appendChild(scLeft);
        scLi.appendChild(scHead);
        var scBody = document.createElement("div");
        scBody.className = "text-entry-body";
        var scNotes = document.createElement("div");
        scNotes.className = "text-notes";
        var scLines = matchingStepCmts.map(function (c) {
          var when = shortDate(c.created_at);
          var prefix = [c.author || "user", when].filter(Boolean).join(" · ");
          return (prefix ? (prefix + ": ") : "") + trimStr(c.text);
        });
        setHighlightedText(scNotes, scLines.join("\n"), activeTerms);
        scBody.appendChild(scNotes);
        scLi.appendChild(scBody);
        txtFrag.appendChild(scLi);
      }
    }
    if (errorsOnly && !screenshotsOnly && !interactionOnly && eventFilterMode !== "include" && hasStepOutcomeOnlyError()) {
      var errTxtDetail = stepOutcomeErrorDetail();
      var errTxtLabel = trimStr(doc.step_status_label) || "Failed";
      if (!activeTerms.length || textMatchesTerms(errTxtLabel + "\n" + errTxtDetail, activeTerms)) {
        shown++;
        var seLi = document.createElement("li");
        seLi.className = "text-entry";
        seLi.setAttribute("data-entry-kind", "error");
        seLi.setAttribute("data-collapsible", "false");
        var seHead = document.createElement("div");
        seHead.className = "text-entry-head";
        var seLeft = document.createElement("div");
        seLeft.className = "text-entry-title";
        var seBadge = document.createElement("span");
        seBadge.className = "trace-badge is-err";
        seBadge.textContent = "STEP ERROR";
        seLeft.appendChild(seBadge);
        var seSub = document.createElement("span");
        seSub.className = "bad";
        setHighlightedText(seSub, errTxtLabel, activeTerms);
        seLeft.appendChild(seSub);
        seHead.appendChild(seLeft);
        seLi.appendChild(seHead);
        var seBody = document.createElement("div");
        seBody.className = "text-entry-body";
        var sePre = document.createElement("pre");
        sePre.className = "text-pre";
        setHighlightedText(sePre, errTxtDetail, activeTerms);
        seBody.appendChild(sePre);
        seLi.appendChild(seBody);
        txtFrag.appendChild(seLi);
      }
    }
    if (!shown) {
      var emptyLi = document.createElement("li");
      emptyLi.className = "text-empty muted";
      if (errorsOnly && interactionOnly) {
        emptyLi.textContent = "No errors with user interactions in this step.";
      } else if (errorsOnly) {
        emptyLi.textContent = (hasActiveEventFilter() && !bypassDefaultEventExclusions()) ? "No errors match the current event filter." : "No errors in this step.";
      } else if (screenshotsOnly && interactionOnly) {
        emptyLi.textContent = "No screenshots with user interactions in this step.";
      } else if (screenshotsOnly) {
        emptyLi.textContent = "No screenshots in this step.";
      } else if (interactionOnly) {
        emptyLi.textContent = "No user comments or drawings match the current filter.";
      } else {
        emptyLi.textContent = (activeTerms.length && searchHits.length > 0) ? "No timeline entries match (matched in prompt or step comments)." : "No entries match the current filter.";
      }
      txtFrag.appendChild(emptyLi);
    }
    if (reuse) {
      reconcileChildren(list, txtNodes);
    } else {
      var txtDocFrag = document.createDocumentFragment();
      txtNodes.forEach(function (el) { txtDocFrag.appendChild(el); });
      replaceContainerChildren(list, txtDocFrag);
    }
    if (textMetaEl) {
      var txtBits = [];
      if (errorsOnly && interactionOnly) {
        txtBits.push(shown === 1 ? "1 error with interaction" : (shown + " errors with interactions"));
      } else if (errorsOnly) {
        txtBits.push(shown === 1 ? "1 error" : (shown + " errors"));
      } else if (interactionOnly && !screenshotsOnly) {
        txtBits.push(shown === 1 ? "1 interaction" : (shown + " interactions"));
      } else {
        txtBits.push(shown === 1 ? "1 step" : (shown + " steps"));
      }
      if (txtShotCount > 0) txtBits.push(txtShotCount === 1 ? "1 screenshot" : (txtShotCount + " screenshots"));
      textMetaEl.textContent = txtBits.join(" · ");
    }
    syncTextCollapseAllBtn();
    if (txtScrollSnap) restoreScrollState(list, ".text-entry", txtScrollSnap);
    textRendered = true;
    textDirty = false;
  }
  function renderTextView(opts) {
    renderTextKinds();
    renderTextList(opts);
  }
  function markTextActive(opts) {
    var list = document.getElementById("textlist");
    if (!list) return;
    var activeEl = null;
    Array.prototype.forEach.call(list.querySelectorAll(".text-entry"), function (el) {
      var match = Number(el.getAttribute("data-index")) === index;
      el.classList.toggle("is-active", match);
      if (match) activeEl = el;
    });
    if (viewMode === "raw" && activeEl && !(opts && opts.keepTextScroll)) {
      scrollContainerToChild(list, activeEl);
    }
  }
  function buildTranscriptMarkdown() {
    var lines = [];
    var title = doc.run_name || (doc.prompt ? String(doc.prompt).split(/\r?\n/)[0] : "") || ("Step " + doc.share_id);
    lines.push("# " + title);
    lines.push("");
    lines.push("Link: " + location.origin + "/s/" + doc.share_id);
    if (stepTokens.total_tokens > 0) {
      lines.push("Tokens: " + tokenBreakdownText(stepTokens));
    }
    if (doc.prompt) {
      lines.push("");
      lines.push("## Prompt");
      lines.push(doc.prompt);
    }
    lines.push("");
    lines.push("## Timeline (" + frames.length + ")");
    frames.forEach(function (f, i) {
      var stamp = [shortClock(f.ts), relativeOffset(f.ts)].filter(Boolean).join(" ");
      var prefix = (i + 1) + ". " + (stamp ? ("[" + stamp + "] ") : "");
      if (f.kind === "telemetry") {
        var tb = telemetryBadge(f.event_kind, f.status);
        var headBits = [tb.label];
        if (f.tool_name) headBits.push(f.tool_name);
        if (f.harness) headBits.push(f.harness);
        if (f.model) headBits.push(f.model);
        var trTok = tokenPillLabel(eventTotalTokens(f));
        if (trTok) headBits.push(trTok);
        if (f.status && String(f.status).toUpperCase() !== "STATUS_CODE_UNSET") headBits.push(f.status);
        var dur = durationText(f.duration_ms);
        if (dur) headBits.push(dur);
        lines.push(prefix + headBits.join(" · "));
        if (f.text && f.text !== f.tool_name) lines.push("   " + String(f.text).replace(/\n/g, "\n   "));
        if (f.args) lines.push("   args: " + f.args);
        if (f.result) lines.push("   result: " + f.result);
      } else if (f.kind === "command") {
        var ex = f.exit_code == null ? "exit —" : ("exit " + f.exit_code);
        lines.push(prefix + "COMMAND #" + f.seq + " (" + ex + "): $ " + (f.command || ""));
        if (f.cwd) lines.push("   cwd: " + f.cwd);
      } else if (f.artifact) {
        var aBits = [artifactKindLabel(f.artifact), f.artifact.pages > 1 ? ("page " + f.artifact.page + "/" + f.artifact.pages) : ""].filter(Boolean).join(" · ");
        lines.push(prefix + "ARTIFACT #" + f.seq + " — " + (f.artifact.name || f.window_title || "") + (aBits ? (" (" + aBits + ")") : ""));
        if (f.artifact.text) lines.push("   " + String(f.artifact.text).replace(/\n/g, "\n   "));
        if (f.annotations && f.annotations.notes) {
          f.annotations.notes.forEach(function (p, pi) { if (p.text) lines.push("   pin " + (pi + 1) + ": " + p.text); });
        }
      } else {
        var metaBits = [f.trigger || "frame", f.app, f.window_title, f.url].filter(Boolean).join(" · ");
        lines.push(prefix + "FRAME #" + f.seq + (metaBits ? (" — " + metaBits) : ""));
      }
      if (f.description) lines.push("   agent note: " + f.description);
      if (f.annotations && f.annotations.comment) lines.push("   note: " + f.annotations.comment);
    });
    return lines.join("\n");
  }
  function setView(next) {
    var prevStageFilter = hasActiveStageScopeFilter();
    viewMode = normalizeViewMode(next) || "context";
    api.view = viewMode;
    syncViewVisibility();
    updateModeSummary();
    if (prevStageFilter !== hasActiveStageScopeFilter() && frames.length) {
      reconcileActiveIndexAfterFilterChange();
    }
    rebuildSearch({jump: false, syncURL: false});
    try {
      var params = new URLSearchParams(location.search);
      if (viewMode !== defaultViewMode) params.set("view", viewMode);
      else params.delete("view");
      var q = params.toString();
      history.replaceState(null, "", location.pathname + (q ? ("?" + q) : ""));
    } catch (e) {}
    if (viewMode === "context") {
      if (!ctxRendered || ctxDirty) renderContextView();
      syncContextView({instant: true});
    } else if (viewMode === "preview") {
      if (!previewRendered || previewDirty) renderPreviewView();
      syncPreviewView();
    } else {
      if (!textRendered || textDirty) renderTextView();
      markTextActive({instant: true});
      if (doc.events_deferred) ensureAllEventsHydrated();
    }
    syncGoLiveButton();
    fit();
  }
  if (modeTextBtn) modeTextBtn.addEventListener("click", function () { setView("raw"); });
  if (modeContextBtn) modeContextBtn.addEventListener("click", function () { setView("context"); });
  if (modePreviewBtn) modePreviewBtn.addEventListener("click", function () { setView("preview"); });
  listenGlobal(document, "click", function (ev) {
    var askEnableBtn = ev.target && ev.target.closest ? ev.target.closest("[data-ask-upsell-enable]") : null;
    if (askEnableBtn) {
      ev.stopPropagation();
      enableAskIn23stepFromUpsell();
      return;
    }
    var askCopyBtn = ev.target && ev.target.closest ? ev.target.closest("[data-ask-upsell-copy]") : null;
    if (askCopyBtn) {
      ev.stopPropagation();
      copyAskUpsellCommand();
      return;
    }
    var sgBtn = ev.target && ev.target.closest ? ev.target.closest("[data-wt-sg-decision]") : null;
    if (sgBtn) {
      ev.stopPropagation();
      var sgDec = sgBtn.getAttribute("data-wt-sg-decision") || "";
      var sgAlert = sgBtn.getAttribute("data-wt-sg-alert") || "";
      var sgIdx = parseInt(sgBtn.getAttribute("data-wt-sg-step-idx") || "", 10);
      if (isNaN(sgIdx) || sgIdx < 0) sgIdx = index;
      submitSecurityGateDecision(sgIdx, sgAlert, sgDec);
      return;
    }
    var hydrateBtn = ev.target && ev.target.closest ? ev.target.closest("[data-hydrate-event]") : null;
    if (hydrateBtn) {
      ev.stopPropagation();
      var evId = hydrateBtn.getAttribute("data-hydrate-event");
      if (evId) {
        hydrateBtn.disabled = true;
        hydrateBtn.textContent = "Loading…";
        hydrateEventByID(evId);
      }
      return;
    }
    var btn = ev.target && ev.target.closest ? ev.target.closest("[data-copy-code]") : null;
    if (!btn) return;
    ev.stopPropagation();
    var host = btn.closest(".code-panel, .md-codeblock");
    var preEl = host ? host.querySelector("pre") : null;
    if (!preEl) return;
    var rawTxt = preEl.textContent || "";
    function markCopied() {
      btn.textContent = "Copied";
      btn.classList.add("is-copied");
      clearTimeout(btn.__copyTimer);
      btn.__copyTimer = setTimeout(function () {
        btn.textContent = "Copy";
        btn.classList.remove("is-copied");
      }, 1400);
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(rawTxt).then(markCopied, markCopied);
    } else {
      markCopied();
    }
  });
  var textFilterInput = document.getElementById("textfilter");
  function syncPromptHighlight() {
    var card = document.getElementById("promptcard");
    var pt = document.getElementById("prompttext");
    if (!card || !pt) return;
    var text = doc.prompt || "";
    var pNotes = (promptAnn && promptAnn.notes) || [];
    pt.setAttribute("data-trace-field", "prompt");
    if (text) renderMarkdownInto(pt, text, activeTerms, pNotes, -1, "prompt");
    else pt.textContent = "";
    syncPromptClamp();
    card.classList.toggle("is-search-focus", !!(searchFocusTarget && searchFocusTarget.type === "prompt"));
  }
  var isSearchPinned = false;
  var stepSearchSlotEl = document.getElementById("stepsearchslot");
  var stepSearchBoxEl = document.getElementById("stepsearchbox");
  function syncPinnedSearchOffset() {
    if (!stepSearchBoxEl || !isSearchPinned) return;
    var tb = document.querySelector(".topbar");
    var topPx = 64;
    if (tb) {
      var tbRect = tb.getBoundingClientRect();
      topPx = Math.max(10, Math.round(tbRect.bottom + 8));
    }
    stepSearchBoxEl.style.setProperty("--pinned-search-top", topPx + "px");
  }
  function pinStepSearch() {
    if (!stepSearchBoxEl) return;
    if (!isSearchPinned) {
      if (stepSearchSlotEl) {
        var slotRect = stepSearchSlotEl.getBoundingClientRect();
        if (slotRect.height > 0) stepSearchSlotEl.style.minHeight = Math.round(slotRect.height) + "px";
        stepSearchSlotEl.classList.add("is-holding");
      }
      isSearchPinned = true;
      stepSearchBoxEl.classList.add("is-pinned");
      stepSearchBoxEl.setAttribute("data-pinned", "true");
    }
    syncPinnedSearchOffset();
    updateSearchControls();
  }
  function unpinStepSearch() {
    if (!isSearchPinned) return;
    isSearchPinned = false;
    if (stepSearchBoxEl) {
      stepSearchBoxEl.classList.remove("is-pinned");
      stepSearchBoxEl.removeAttribute("data-pinned");
      stepSearchBoxEl.style.removeProperty("--pinned-search-top");
    }
    if (stepSearchSlotEl) {
      stepSearchSlotEl.style.minHeight = "";
      stepSearchSlotEl.classList.remove("is-holding");
    }
    updateSearchControls();
  }
  listenGlobal(window, "resize", syncPinnedSearchOffset);
  listenGlobal(window, "scroll", syncPinnedSearchOffset, {passive: true});
  function updateSearchControls() {
    var hasQ = activeTerms.length > 0;
    var showNav = hasQ || isSearchPinned;
    if (searchCountEl) {
      searchCountEl.hidden = !hasQ;
      searchCountEl.classList.toggle("is-zero", hasQ && searchHits.length === 0);
      searchCountEl.textContent = !hasQ ? "" : (searchHits.length ? ((searchPos + 1) + " / " + searchHits.length) : "0 matches");
    }
    if (searchPrevBtn) {
      searchPrevBtn.hidden = !showNav;
      searchPrevBtn.disabled = searchHits.length === 0;
    }
    if (searchNextBtn) {
      searchNextBtn.hidden = !showNav;
      searchNextBtn.disabled = searchHits.length === 0;
    }
    if (searchClearBtn) {
      searchClearBtn.hidden = !showNav;
      searchClearBtn.setAttribute("aria-label", isSearchPinned ? (hasQ ? "Clear and close search" : "Close search") : "Clear search");
    }
  }
  function syncSearchPosToMoment(i) {
    if (!searchHits.length) return;
    if (searchFocusTarget && searchFocusTarget.type !== "moment") return;
    for (var h = 0; h < searchHits.length; h++) {
      if (searchHits[h].type === "moment" && searchHits[h].index === i) {
        searchPos = h;
        updateSearchControls();
        return;
      }
    }
  }
  function syncActiveSearchMarks() {
    Array.prototype.forEach.call(document.querySelectorAll("mark.is-search-active"), function (el) {
      el.classList.remove("is-search-active");
    });
    if (!activeTerms.length || !searchFocusTarget) return null;
    var host = null;
    if (searchFocusTarget.type === "prompt") {
      host = document.getElementById("prompttext");
    } else if (searchFocusTarget.type === "comment") {
      var ul = document.getElementById("thread");
      host = ul ? ul.querySelectorAll("li")[searchFocusTarget.commentIndex] : null;
    } else if (searchFocusTarget.type === "moment") {
      if (viewMode === "context" && contextListEl) {
        host = contextListEl.querySelector('.ctx-card[data-index="' + searchFocusTarget.index + '"]');
      } else if (viewMode === "raw") {
        var list = document.getElementById("textlist");
        host = list ? list.querySelector('.text-entry[data-index="' + searchFocusTarget.index + '"]') : null;
      } else {
        host = document.getElementById("stage");
      }
    }
    if (!host) return null;
    var marks = host.querySelectorAll("mark:not(.pin-quote-mark)");
    var first = null;
    for (var mi = 0; mi < marks.length; mi++) {
      marks[mi].classList.add("is-search-active");
      if (!first) first = marks[mi];
    }
    return first;
  }
  function scrollFocusedSearchHitIntoList(hit, scrollOuter) {
    if (!hit || hit.type !== "moment") return;
    if (viewMode === "context") {
      syncContextView({instant: true});
      var firstCtxMark = syncActiveSearchMarks();
      if (firstCtxMark && contextScrollEl) {
        scrollContainerToChild(contextScrollEl, firstCtxMark);
        if (ctxVirtualActive) updateContextVirtualWindow(false);
      }
      if (scrollOuter && firstCtxMark && firstCtxMark.scrollIntoView) {
        var r = firstCtxMark.getBoundingClientRect();
        if (r.top < 0 || r.bottom > window.innerHeight) {
          firstCtxMark.scrollIntoView({block: "nearest"});
        }
      }
    } else if (viewMode === "raw") {
      markTextActive({instant: true});
      var firstRawMark = syncActiveSearchMarks();
      var list = document.getElementById("textlist");
      if (firstRawMark && list) {
        scrollContainerToChild(list, firstRawMark);
      } else if (scrollOuter && list) {
        var el = list.querySelector('.text-entry[data-index="' + hit.index + '"]');
        if (el && el.scrollIntoView) el.scrollIntoView({block: "nearest"});
      }
    } else {
      var firstStageMark = syncActiveSearchMarks();
      if (firstStageMark && traceBox && traceBox.contains(firstStageMark)) {
        scrollContainerToChild(traceBox, firstStageMark);
      }
    }
  }
  function refreshSearchHighlights() {
    syncPromptHighlight();
    markerBars.forEach(function (bar, i) {
      var m = activeTerms.length > 0 && !!matchedFrames[i];
      bar.classList.toggle("is-match", m);
      bar.classList.toggle("is-dim", activeTerms.length > 0 && !m);
    });
    if (frames.length && shownOnce) {
      var cur = frames[index];
      if (cur) {
        if (cur.kind === "command") term.innerHTML = renderCommand(cur);
        else if (cur.kind === "telemetry" && traceBox) traceBox.innerHTML = renderTelemetry(cur);
        meta(cur);
        renderAgentNote(cur, {preserveOpen: true});
      }
    }
    renderThread();
    if (typeof syncToolGraphCurrent === "function") syncToolGraphCurrent();
    ctxDirty = true;
    previewDirty = true;
    textDirty = true;
    if (typeof syncEventFilterButtons === "function") syncEventFilterButtons();
    if (viewMode === "raw") renderTextList();
    else if (viewMode === "context") { renderContextView(); syncContextView({keepContextScroll: true}); }
    else if (viewMode === "preview") { renderPreviewView(); syncPreviewView(); }
    syncActiveSearchMarks();
  }
  function focusSearchHit(pos, scrollTarget) {
    if (!searchHits.length) return;
    searchPos = ((pos % searchHits.length) + searchHits.length) % searchHits.length;
    var hit = searchHits[searchPos];
    searchFocusTarget = hit;
    updateSearchControls();
    if (hit.type === "moment") {
      if (playing) pause();
      var hitFrame = frames[hit.index];
      var hitKey = hitFrame ? frameIdentity(hitFrame) : "";
      if (hitKey) {
        if (viewMode === "raw" && collapsedTextEvents[hitKey]) {
          delete collapsedTextEvents[hitKey];
          textDirty = true;
        } else if (viewMode === "context") {
          if (collapsedCtxEvents[hitKey]) {
            delete collapsedCtxEvents[hitKey];
            ctxDirty = true;
          }
          var secPrefix = hitKey + "::";
          Object.keys(collapsedCtxSections).forEach(function (sk) {
            if (sk.indexOf(secPrefix) === 0) {
              delete collapsedCtxSections[sk];
              ctxDirty = true;
            }
          });
        }
      }
      ctxDirty = true;
      textDirty = true;
      show(hit.index, {keepContextScroll: true, keepTextScroll: true});
      refreshSearchHighlights();
      scrollFocusedSearchHitIntoList(hit, !!scrollTarget);
    } else if (hit.type === "prompt") {
      if (viewMode === "context") {
        delete collapsedCtxSections["__banner__"];
        Object.keys(collapsedCtxSections).forEach(function (sk) {
          if (sk.indexOf("__banner__::") === 0) delete collapsedCtxSections[sk];
        });
        ctxDirty = true;
      }
      refreshSearchHighlights();
      var firstPromptMark = syncActiveSearchMarks();
      var card = document.getElementById("promptcard");
      if (scrollTarget && (firstPromptMark || card) && (firstPromptMark || card).scrollIntoView) {
        (firstPromptMark || card).scrollIntoView({block: "nearest"});
      }
    } else if (hit.type === "comment") {
      refreshSearchHighlights();
      var firstCmtMark = syncActiveSearchMarks();
      var ul = document.getElementById("thread");
      var li = ul && ul.querySelectorAll("li")[hit.commentIndex];
      if (scrollTarget && (firstCmtMark || li) && (firstCmtMark || li).scrollIntoView) {
        (firstCmtMark || li).scrollIntoView({block: "nearest"});
      }
    }
  }
  function stepSearchHit(delta) {
    if (!searchHits.length) return;
    var next = searchPos < 0 ? (delta >= 0 ? 0 : searchHits.length - 1) : (searchPos + delta);
    focusSearchHit(next, true);
  }
  function computeSearchMatches() {
    matchedFrames = {};
    searchHits = [];
    if (!activeTerms.length) return;
    var promptSearchHay = [doc.prompt || ""];
    (promptAnn.notes || []).forEach(function (n) { if (n && n.text) promptSearchHay.push(n.text); });
    (promptAnn.strokes || []).forEach(function (s) { if (s && s.text) promptSearchHay.push(s.text); });
    var promptCanShow = !isScreenshotsFilterActive() && !isErrorsFilterActive() && (!isInteractionFilterActive() || promptHasInteraction()) && (!isEventFilterActiveOnStage() || eventFilterAllowsUserPrompt());
    var commentsCanShow = !isScreenshotsFilterActive() && !isErrorsFilterActive() && (!isEventFilterActiveOnStage() || eventFilterAllowsStepComments());
    if (promptCanShow && textMatchesTerms(promptSearchHay.join("\n"), activeTerms, "prompt")) {
      searchHits.push({type: "prompt"});
    }
    frames.forEach(function (f, i) {
      if (!momentMatchesTopFilter(i)) return;
      if (isEventFilterActiveOnStage() && !frameMatchesActiveEventFilter(f)) return;
      if (entryMatchesQuery(f, activeTerms)) {
        matchedFrames[i] = true;
        searchHits.push({type: "moment", index: i});
      }
    });
    if (commentsCanShow) {
      (doc.comments || []).forEach(function (c, ci) {
        if (textMatchesTerms((c.author || "") + "\n" + (c.text || ""), activeTerms, "comment")) {
          searchHits.push({type: "comment", commentIndex: ci});
        }
      });
    }
    // Cross-field run query fallback (e.g. "prompt:checkout tool:read_file" carried over from /app/runs):
    // when a query combines distinct field qualifiers that live on different steps, highlight each matching step.
    if (!searchHits.length && activeTerms._ast) {
      var distinctFlds = {};
      var fldCount = 0;
      activeTerms.forEach(function (tm) {
        if (tm && tm.field && !distinctFlds[tm.field]) { distinctFlds[tm.field] = true; fldCount++; }
      });
      if (fldCount >= 2) {
        if (promptCanShow && activeTerms.some(function (tm) { return tm && !tm.noHighlight && (tm.field === "prompt" || !tm.field) && textMatchesTermSpecJS(promptSearchHay.join("\n"), tm); })) {
          searchHits.push({type: "prompt"});
        }
        frames.forEach(function (f, i) {
          if (!momentMatchesTopFilter(i)) return;
          if (isEventFilterActiveOnStage() && !frameMatchesActiveEventFilter(f)) return;
          if (activeTerms.some(function (tm) { return tm && !tm.noHighlight && entryMatchesTermSpec(f, tm, activeTerms._scope || ""); })) {
            matchedFrames[i] = true;
            searchHits.push({type: "moment", index: i});
          }
        });
      }
    }
  }
  function rebuildSearch(opts) {
    opts = opts || {};
    var prevBypassDefault = bypassDefaultEventExclusions();
    activeTerms = queryTerms(textQuery);
    if (stepSearchInput && opts.fromInput !== stepSearchInput && stepSearchInput.value !== textQuery) {
      stepSearchInput.value = textQuery;
    }
    if (textFilterInput && opts.fromInput !== textFilterInput && textFilterInput.value !== textQuery) {
      textFilterInput.value = textQuery;
    }
    if (opts.syncURL !== false) {
      try {
        var params = new URLSearchParams(location.search);
        var trimmed = trimStr(textQuery);
        if (trimmed) params.set("q", trimmed);
        else params.delete("q");
        var qs = params.toString();
        history.replaceState(null, "", location.pathname + (qs ? ("?" + qs) : ""));
      } catch (e) {}
    }
    searchFocusTarget = null;
    computeSearchMatches();
    var stageFilterChanged = prevBypassDefault !== bypassDefaultEventExclusions();
    if (frames.length) {
      syncTopFiltersUI();
    }
    if (!searchHits.length) {
      searchPos = -1;
      if (shownOnce && frames.length && !opts.liveSync) {
        if (!isSearchFilterActive() && stageFilterChanged && !momentMatchesStageFilter(index)) {
          var nearAfterClear = nearestStageAllowedMomentIndex(index);
          if (nearAfterClear >= 0) show(nearAfterClear, {instant: true, preserveStepPin: true});
          else { if (playing) pause(); show(index, {instant: true, preserveStepPin: true}); }
        } else {
          if (playing && !momentMatchesPlayerFilter(index)) {
            var nearPlayEmpty = nearestAllowedMomentIndex(index);
            if (nearPlayEmpty >= 0) show(nearPlayEmpty, {instant: true, preserveStepPin: true});
            else pause();
          }
          syncScrubReadout();
          syncMarkerCurrent();
          kickPreload(index);
        }
      }
      updateSearchControls();
      refreshSearchHighlights();
      return;
    }
    var keepPos = -1;
    var firstMomentPos = -1;
    for (var h = 0; h < searchHits.length; h++) {
      if (searchHits[h].type === "moment") {
        if (firstMomentPos < 0) firstMomentPos = h;
        if (searchHits[h].index === index) { keepPos = h; break; }
      }
    }
    var targetPos = keepPos >= 0 ? keepPos : (firstMomentPos >= 0 ? firstMomentPos : 0);
    if (opts.jump && shownOnce) {
      focusSearchHit(targetPos, false);
      if (frames.length && !opts.liveSync && (!searchFocusTarget || searchFocusTarget.type !== "moment")) {
        if (playing && !momentMatchesPlayerFilter(index)) {
          var nearPlayNonMoment = nearestAllowedMomentIndex(index);
          if (nearPlayNonMoment >= 0) show(nearPlayNonMoment, {instant: true, preserveStepPin: true});
          else pause();
        }
        syncScrubReadout();
        syncMarkerCurrent();
        kickPreload(index);
      }
    } else {
      searchPos = targetPos;
      searchFocusTarget = searchHits[searchPos];
      if (shownOnce && frames.length && !opts.liveSync) {
        if (playing && !momentMatchesPlayerFilter(index)) {
          var nearPlayNoJump = nearestAllowedMomentIndex(index);
          if (nearPlayNoJump >= 0) show(nearPlayNoJump, {instant: true, preserveStepPin: true});
          else pause();
        }
        syncScrubReadout();
        syncMarkerCurrent();
        kickPreload(index);
      }
      updateSearchControls();
      refreshSearchHighlights();
      if (shownOnce && searchFocusTarget && searchFocusTarget.type === "moment" && searchFocusTarget.index === index) {
        scrollFocusedSearchHitIntoList(searchFocusTarget, false);
      }
    }
  }
  function setSearchQuery(q, opts) {
    textQuery = String(q == null ? "" : q);
    var merged = {jump: true, syncURL: true};
    if (opts) {
      if (opts.jump != null) merged.jump = opts.jump;
      if (opts.syncURL != null) merged.syncURL = opts.syncURL;
      if (opts.fromInput) merged.fromInput = opts.fromInput;
    }
    rebuildSearch(merged);
    if (trimStr(textQuery) && doc.events_deferred) {
      ensureAllEventsHydrated();
    }
  }
  if (stepSearchInput) {
    stepSearchInput.addEventListener("focus", function () { if (stepSearchBoxEl) stepSearchBoxEl.classList.add("is-focused"); });
    stepSearchInput.addEventListener("blur", function () { if (stepSearchBoxEl) stepSearchBoxEl.classList.remove("is-focused"); });
    stepSearchInput.addEventListener("input", function () {
      setSearchQuery(stepSearchInput.value || "", {jump: true, syncURL: true, fromInput: stepSearchInput});
    });
    stepSearchInput.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter") {
        ev.preventDefault();
        stepSearchHit(ev.shiftKey ? -1 : 1);
      } else if (ev.key === "Escape") {
        ev.preventDefault();
        if (isSearchPinned) {
          if (textQuery) setSearchQuery("", {jump: false, syncURL: true});
          unpinStepSearch();
          stepSearchInput.blur();
        } else if (textQuery) {
          setSearchQuery("", {jump: false, syncURL: true});
        } else {
          stepSearchInput.blur();
        }
      }
    });
  }
  if (searchPrevBtn) searchPrevBtn.addEventListener("click", function () { stepSearchHit(-1); });
  if (searchNextBtn) searchNextBtn.addEventListener("click", function () { stepSearchHit(1); });
  if (searchClearBtn) searchClearBtn.addEventListener("click", function () {
    var wasPinned = isSearchPinned;
    if (textQuery) setSearchQuery("", {jump: false, syncURL: true});
    if (wasPinned) {
      unpinStepSearch();
      if (stepSearchInput) stepSearchInput.blur();
    } else if (stepSearchInput) {
      stepSearchInput.focus();
    }
  });
  if (textFilterInput) {
    textFilterInput.addEventListener("input", function () {
      setSearchQuery(textFilterInput.value || "", {jump: false, syncURL: true, fromInput: textFilterInput});
    });
    textFilterInput.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter") {
        ev.preventDefault();
        stepSearchHit(ev.shiftKey ? -1 : 1);
      } else if (ev.key === "Escape" && textQuery) {
        ev.preventDefault();
        setSearchQuery("", {jump: false, syncURL: true});
      }
    });
  }
  var copyTranscriptTimer = null;
  if (copyTranscriptBtn) {
    copyTranscriptBtn.addEventListener("click", function () {
      function doCopy() {
        var md = buildTranscriptMarkdown();
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(md);
        } else {
          var ta = document.createElement("textarea");
          ta.value = md;
          document.body.appendChild(ta);
          ta.select();
          try { document.execCommand("copy"); } catch (e) {}
          ta.remove();
        }
        copyTranscriptBtn.textContent = "Copied!";
        clearTimeout(copyTranscriptTimer);
        copyTranscriptTimer = setTimeout(function () { copyTranscriptBtn.textContent = "Copy transcript"; }, 1400);
      }
      if (doc.events_deferred) {
        copyTranscriptBtn.textContent = "Loading…";
        ensureAllEventsHydrated().then(doCopy, doCopy);
      } else {
        doCopy();
      }
    });
  }
  function closeComposer() {
    var box = document.getElementById("composer");
    var text = document.getElementById("composer-text");
    if (box) box.hidden = true;
    if (text) text.value = "";
    var draft = document.getElementById("draft-pin");
    if (draft) draft.remove();
    pinAt = null;
  }
  function openComposer(p) {
    if (!doc.can_write) return;
    var box = document.getElementById("composer");
    var text = document.getElementById("composer-text");
    var layer = document.getElementById("pinlayer");
    if (!box || !text || !p) return;
    var existingDraft = document.getElementById("draft-pin");
    if (existingDraft) existingDraft.remove();
    pinAt = p;
    var m = stageContentMetrics();
    var pxPct = clamp01(p[0]) * 100;
    var pyPct = m.isText ? (((clamp01(p[1]) * m.contentH - m.scrollTop) / m.viewH) * 100) : (clamp01(p[1]) * 100);
    if (layer) {
      var mark = document.createElement("div");
      mark.id = "draft-pin";
      mark.className = "pin";
      mark.style.left = pxPct + "%";
      mark.style.top = pyPct + "%";
      var dot = document.createElement("span");
      dot.className = "dot";
      dot.textContent = String(pins.length + 1);
      mark.appendChild(dot);
      layer.appendChild(mark);
    }
    syncLiveCommentUI();
    box.hidden = false;
    var stageW = (stage && stage.clientWidth) || 320;
    var stageH = (stage && stage.clientHeight) || 220;
    var boxW = box.offsetWidth || 240;
    var boxH = box.offsetHeight || 150;
    var maxBoxLeft = Math.max(6, stageW - boxW - 6);
    var maxBoxTop = Math.max(6, stageH - boxH - 6);
    box.style.left = Math.round(Math.max(6, Math.min(maxBoxLeft, (pxPct / 100) * stageW))) + "px";
    box.style.top = Math.round(Math.max(6, Math.min(maxBoxTop, ((pyPct + 6) / 100) * stageH))) + "px";
    text.value = "";
    text.focus();
  }
  function renderThread() {
    var ul = document.getElementById("thread");
    var items = doc.comments || [];
    var sec = document.getElementById("threadsec");
    if (sec) sec.hidden = !doc.can_write && items.length === 0;
    if (!ul) return;
    ul.textContent = "";
    if (!items.length) {
      var none = document.createElement("li");
      none.className = "empty-row";
      none.textContent = isLiveWritable()
        ? "No comments yet — comments here cause the running agent to react"
        : "No comments";
      ul.appendChild(none);
      return;
    }
    items.forEach(function (c, ci) {
      var li = document.createElement("li");
      if (searchFocusTarget && searchFocusTarget.type === "comment" && searchFocusTarget.commentIndex === ci) {
        li.className = "is-search-focus";
      }
      var row = document.createElement("div");
      row.className = "ann-row";
      var bodyCol = document.createElement("div");
      bodyCol.style.minWidth = "0";
      bodyCol.style.flex = "1 1 auto";
      var metaEl = document.createElement("div");
      metaEl.className = "cmt-meta";
      var when = shortDate(c.created_at);
      metaEl.innerHTML = "<strong>" + highlightHTML(c.author || "", activeTerms) + "</strong>" + (when ? " · " + escapeText(when) : "");
      var txtEl = document.createElement("div");
      txtEl.className = "cmt-body";
      txtEl.innerHTML = highlightHTML(c.text || "", activeTerms);
      bodyCol.appendChild(metaEl);
      bodyCol.appendChild(txtEl);
      row.appendChild(bodyCol);
      var canDel = doc.can_write && c.id && (doc.can_manage || !c.author || c.author === doc.viewer);
      if (canDel) {
        var delBtn = document.createElement("button");
        delBtn.type = "button";
        delBtn.className = "cmt-del write-control";
        delBtn.setAttribute("aria-label", "Delete step comment");
        delBtn.textContent = "Delete";
        delBtn.addEventListener("click", function () {
          fetch("/s/" + doc.share_id + "/comments/" + encodeURIComponent(c.id), {method: "DELETE"})
            .then(function (r) { return r.ok ? r.json() : null; })
            .then(function (res) {
              if (res && Array.isArray(res.comments)) {
                doc.comments = res.comments;
                syncViewVisibility();
                updateModeSummary();
                renderEventFilters();
                refreshActiveModeViews();
                if (activeTerms.length) rebuildSearch({jump: false, syncURL: false});
                else renderThread();
              }
            });
        });
        row.appendChild(delBtn);
      }
      li.appendChild(row);
      ul.appendChild(li);
    });
  }
  function draw() {
    ctx.clearRect(0, 0, ink.width, ink.height);
    var f = frames[index];
    if (f && f.kind === "frame" && !(img.complete && img.naturalWidth > 0) && !strokes.length && !drawing) return;
    var m = stageContentMetrics();
    var W = ink.width, H = m.contentH;
    ctx.save();
    if (m.isText && m.scrollTop) ctx.translate(0, -m.scrollTop);
    var isFullLoaded = !!(f && f.image_url && img.getAttribute("src") === f.image_url && img.complete && img.naturalWidth > 0);
    var spaceW = (isFullLoaded && img.naturalWidth) || (f && f.width) || (f && f.monitor && f.monitor.w) || doc.screen_w || img.naturalWidth;
    var spaceH = (isFullLoaded && img.naturalHeight) || (f && f.height) || (f && f.monitor && f.monitor.h) || doc.screen_h || img.naturalHeight;
    if (f && f.kind === "frame" && f.trigger === "click" && spaceW && spaceH) {
      var px = f.x, py = f.y;
      if (px < 0) px = 0;
      if (py < 0) py = 0;
      if (px >= spaceW) px = spaceW - 1;
      if (py >= spaceH) py = spaceH - 1;
      ctx.strokeStyle = "#ff2a2a";
      ctx.lineWidth = 2;
      ctx.beginPath();
      ctx.arc(px / spaceW * W, py / spaceH * H, 9, 0, Math.PI * 2);
      ctx.stroke();
    }
    strokes.forEach(drawStroke);
    if (drawing) drawStroke(drawing);
    if (selected && isSelectedAnn(index, "stroke", selected.i) && strokes[selected.i]) {
      var s = strokes[selected.i];
      var sb = strokeBox(s);
      ctx.save();
      ctx.strokeStyle = "#f0c14a";
      ctx.lineWidth = 1.5;
      ctx.setLineDash([5, 4]);
      ctx.strokeRect(sb.x * W - 3, sb.y * H - 3, sb.w * W + 6, sb.h * H + 6);
      ctx.restore();
      var hs = s.tool === "arrow" ? [{x: s.x, y: s.y}, {x: s.x2, y: s.y2}] : [
        {x: sb.x, y: sb.y}, {x: sb.x + sb.w, y: sb.y},
        {x: sb.x, y: sb.y + sb.h}, {x: sb.x + sb.w, y: sb.y + sb.h}
      ];
      ctx.fillStyle = "#ffffff";
      ctx.strokeStyle = "#0f172a";
      ctx.lineWidth = 1.5;
      hs.forEach(function (h) {
        ctx.fillRect(h.x * W - 6, h.y * H - 6, 12, 12);
        ctx.strokeRect(h.x * W - 6, h.y * H - 6, 12, 12);
      });
    }
    ctx.restore();
  }
  var dirty = false;
  var saveQueue = [];
  var pumping = false;
  function snapshotMoment(mIdx) {
    if (mIdx === -1) {
      var pBody = JSON.parse(JSON.stringify({
        seq: 0,
        comment: promptAnn.comment || "",
        strokes: promptAnn.strokes || [],
        notes: promptAnn.notes || [],
        version: promptAnn.version || 0
      }));
      return {
        key: "prompt",
        url: "/s/" + doc.share_id + "/prompt/annotations",
        targetAnn: promptAnn,
        body: pBody
      };
    }
    var f = frames[mIdx];
    if (!f) return null;
    if (!f.annotations) f.annotations = cloneAnnotationObj(null, f.seq);
    if (mIdx === index) {
      f.annotations.seq = f.seq || 0;
      f.annotations.comment = f.annotations.comment || "";
      f.annotations.strokes = strokes.slice();
      f.annotations.notes = pins.slice();
      dirty = false;
    }
    textDirty = true;
    ctxDirty = true;
    previewDirty = true;
    refreshMarkerComments(mIdx);
    var url = "";
    var key = "";
    var sendSeq = f.seq || 0;
    if (f.kind === "command") {
      url = "/s/" + doc.share_id + "/commands/" + f.seq + "/annotations";
      key = "cmd:" + (f.branch || "") + ":" + f.seq;
    } else if (f.kind === "telemetry") {
      if (!f.id) return null;
      url = "/s/" + doc.share_id + "/events/" + encodeURIComponent(f.id) + "/annotations";
      key = "ev:" + f.id;
      sendSeq = 0;
    } else {
      url = "/s/" + doc.share_id + "/frames/" + f.seq + "/annotations";
      key = "frm:" + (f.branch || "") + ":" + f.seq;
    }
    var body = JSON.parse(JSON.stringify({
      seq: sendSeq,
      comment: f.annotations.comment || "",
      strokes: f.annotations.strokes || [],
      notes: f.annotations.notes || [],
      version: f.annotations.version || 0
    }));
    return {key: key, url: url, targetAnn: f.annotations, body: body};
  }
  function enqueueSave(mIdx) {
    if (!doc.can_write) return Promise.resolve();
    var snap = snapshotMoment(mIdx);
    if (!snap) return Promise.resolve();
    var replaced = false;
    for (var qi = 0; qi < saveQueue.length; qi++) {
      if (saveQueue[qi].key === snap.key) {
        saveQueue[qi] = snap;
        replaced = true;
        break;
      }
    }
    if (!replaced) saveQueue.push(snap);
    if (!pumping) {
      pumping = true;
      api.saved = drain(0);
    }
    return api.saved;
  }
  function save() {
    return enqueueSave(index);
  }
  function drain(tries) {
    if (!saveQueue.length) { pumping = false; return Promise.resolve(); }
    var snap = saveQueue.shift();
    var version = (snap.targetAnn && snap.targetAnn.version) || 0;
    snap.body.version = version;
    return fetch(snap.url, {
      method: "PUT",
      headers: {"Content-Type": "application/json", "If-Match": String(version)},
      body: JSON.stringify(snap.body)
    }).then(function (res) {
      if (res.status === 412 || res.status === 429) {
        if (tries > 3) { pumping = false; throw new Error("save " + res.status); }
        return res.json().catch(function () { return {}; }).then(function (cur) {
          if (res.status === 412 && cur && typeof cur.version === "number") {
            snap.targetAnn.version = cur.version;
          }
          var hasNewer = saveQueue.some(function (q) { return q.key === snap.key; });
          if (!hasNewer) saveQueue.unshift(snap);
          var delay = res.status === 429 ? 1000 : 0;
          return new Promise(function (resolve) { setTimeout(resolve, delay); }).then(function () { return drain(tries + 1); });
        });
      }
      if (!res.ok) { pumping = false; throw new Error("save " + res.status); }
      return res.json().then(function (saved) {
        notifyStepMutation();
        if (snap.targetAnn) snap.targetAnn.version = saved.version || 0;
        if (!saveQueue.length && !activeInlinePop) {
          refreshActiveModeViews();
        }
        return drain(0);
      });
    }).catch(function (err) { pumping = false; throw err; });
  }
  function pos(ev) {
    var r = ink.getBoundingClientRect();
    var m = stageContentMetrics();
    var x = (ev.clientX - r.left) / (r.width || 1);
    var viewY = (ev.clientY - r.top) * (m.viewH / (r.height || 1));
    var y = (viewY + m.scrollTop) / (m.contentH || 1);
    return [clamp01(x), clamp01(y)];
  }
  function commitPin() {
    if (frames[index] && frames[index].kind !== "frame") {
      closeComposer();
      return;
    }
    var input = document.getElementById("composer-text");
    if (!input || !pinAt) return;
    var text = input.value.replace(/^\s+|\s+$/g, "");
    if (!text) return;
    if (text.length > 2000) text = text.slice(0, 2000);
    var x = clamp01(pinAt[0]);
    var y = clamp01(pinAt[1]);
    pins.push({id: newID(), author: doc.viewer || "", text: text, created_at: new Date().toISOString(), x: x, y: y});
    closeComposer();
    selected = {kind: "pin", i: pins.length - 1, mIdx: index};
    api.pins = pins;
    api.selected = selected;
    dirty = true;
    draw();
    renderPins();
    syncDeleteBtn();
    refreshActiveModeViews();
    save();
  }
  var composerForm = document.getElementById("composer");
  if (composerForm) {
    composerForm.addEventListener("submit", function (ev) {
      ev.preventDefault();
      commitPin();
    });
  }
  var composerCancelBtn = document.getElementById("composer-cancel");
  if (composerCancelBtn) {
    composerCancelBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      closeComposer();
    });
  }
  var composerSaveBtn = document.getElementById("composer-save");
  if (composerSaveBtn) {
    composerSaveBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      commitPin();
    });
  }
  var composerText = document.getElementById("composer-text");
  if (composerText) {
    composerText.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape") { ev.preventDefault(); closeComposer(); return; }
      if (ev.key === "Enter" && !ev.shiftKey) { ev.preventDefault(); commitPin(); }
    });
  }
  function deleteSelected() {
    if (!doc.can_write || !selected) return;
    var mIdx = selected.mIdx == null ? index : selected.mIdx;
    if (selected.kind === "stroke") deleteMomentStroke(mIdx, selected.i);
    else deleteMomentPin(mIdx, selected.i);
  }
  document.getElementById("delete").addEventListener("click", deleteSelected);
  ink.addEventListener("pointerdown", function (ev) {
    if (!doc.can_write) return;
    var p = pos(ev);
    var isImgFrame = !frames[index] || frames[index].kind === "frame";
    if (tool === "pin") {
      if (!isImgFrame) {
        var curSel = resolveTextSelectionContext() || pendingTextSelection;
        if (curSel) openTextSelPop(curSel, true);
        else flashTextPinHint();
        return;
      }
      openComposer(p);
      return;
    }
    if (tool === "select") {
      try { ink.setPointerCapture(ev.pointerId); } catch (e) {}
      if (selected && isSelectedAnn(index, "stroke", selected.i) && strokes[selected.i]) {
        var handle = hitHandle(strokes[selected.i], p);
        if (handle) {
          drag = {mode: "resize", handle: handle, origin: JSON.parse(JSON.stringify(strokes[selected.i]))};
          return;
        }
      }
      var pinHit = hitPinAtEvent(ev, p);
      if (pinHit >= 0 && pins[pinHit]) {
        closeComposer();
        selected = {kind: "pin", i: pinHit, mIdx: index};
        drag = {mode: "move", origin: JSON.parse(JSON.stringify(pins[pinHit])), p: p};
        api.selected = selected;
        draw();
        renderPins();
        syncDeleteBtn();
        renderPromptSurface();
        refreshActiveModeViews();
        return;
      }
      for (var i = strokes.length - 1; i >= 0; i--) {
        if (hitStroke(strokes[i], p)) {
          closeComposer();
          selected = {kind: "stroke", i: i, mIdx: index};
          drag = {mode: "move", origin: JSON.parse(JSON.stringify(strokes[i])), p: p};
          api.selected = selected;
          draw();
          renderPins();
          syncDeleteBtn();
          renderPromptSurface();
          refreshActiveModeViews();
          return;
        }
      }
      selected = null;
      drag = null;
      api.selected = null;
      draw();
      renderPins();
      syncDeleteBtn();
      renderPromptSurface();
      refreshActiveModeViews();
      if (isImgFrame) openComposer(p);
      return;
    }
    closeComposer();
    try { ink.setPointerCapture(ev.pointerId); } catch (e) {}
    if (tool === "pen") drawing = {tool: "pen", color: color, points: [p, p]};
    else drawing = {tool: tool, color: color, x: p[0], y: p[1], x2: p[0], y2: p[1], w: 0, h: 0};
    draw();
  });
  ink.addEventListener("pointermove", function (ev) {
    if (drag && selected && (selected.mIdx == null || selected.mIdx === index)) {
      var p = pos(ev);
      if (drag.mode === "resize" && selected.kind === "stroke" && strokes[selected.i]) {
        strokes[selected.i] = applyResize(drag.origin, drag.handle, p);
      } else if (selected.kind === "stroke" && strokes[selected.i]) {
        var copy = JSON.parse(JSON.stringify(drag.origin));
        translateStroke(copy, p[0] - drag.p[0], p[1] - drag.p[1]);
        strokes[selected.i] = copy;
      } else if (selected.kind === "pin" && pins[selected.i]) {
        pins[selected.i].x = clamp01(drag.origin.x + (p[0] - drag.p[0]));
        pins[selected.i].y = clamp01(drag.origin.y + (p[1] - drag.p[1]));
        syncStagePinPositions();
      }
      api.strokes = strokes;
      api.pins = pins;
      draw();
      return;
    }
    if (!drawing) return;
    var q = pos(ev);
    if (drawing.tool === "pen") drawing.points.push(q);
    else if (drawing.tool === "rect") { drawing.w = q[0] - drawing.x; drawing.h = q[1] - drawing.y; }
    else { drawing.x2 = q[0]; drawing.y2 = q[1]; }
    draw();
  });
  ink.addEventListener("pointerup", function () {
    if (drag) {
      drag = null;
      dirty = true;
      draw();
      renderPins();
      syncDeleteBtn();
      refreshActiveModeViews();
      save();
      return;
    }
    if (!drawing) return;
    if (drawing.tool === "rect" && drawing.w < 0) { drawing.x += drawing.w; drawing.w = -drawing.w; }
    if (drawing.tool === "rect" && drawing.h < 0) { drawing.y += drawing.h; drawing.h = -drawing.h; }
    if (!drawing.id) drawing.id = newID();
    strokes.push(drawing);
    selected = {kind: "stroke", i: strokes.length - 1, mIdx: index};
    api.strokes = strokes;
    api.selected = selected;
    drawing = null;
    dirty = true;
    draw();
    renderPins();
    syncDeleteBtn();
    refreshActiveModeViews();
    save();
  });
  document.getElementById("undo").addEventListener("click", function () {
    if (!strokes.length) return;
    strokes.pop();
    if (selected && isSelectedAnn(index, "stroke", strokes.length)) {
      selected = null;
      api.selected = null;
    }
    api.strokes = strokes;
    dirty = true;
    draw();
    renderPins();
    syncDeleteBtn();
    refreshActiveModeViews();
    save();
  });
  var textSelPopEl = document.getElementById("text-sel-pop");
  var textSelTriggerBtn = document.getElementById("text-sel-trigger");
  var textSelFormEl = document.getElementById("text-sel-form");
  var textSelQuoteEl = document.getElementById("text-sel-quote");
  var textSelInputEl = document.getElementById("text-sel-input");
  var textSelCancelBtn = document.getElementById("text-sel-cancel");
  var textSelSaveBtn = document.getElementById("text-sel-save");
  var textPinHintEl = document.getElementById("text-pin-hint");
  var textPinHintTimer = null;
  var pendingTextSelection = null;

  function flashTextPinHint(msg) {
    if (!textPinHintEl) return;
    textPinHintEl.textContent = msg || defaultTextPinHint();
    textPinHintEl.hidden = false;
    clearTimeout(textPinHintTimer);
    textPinHintTimer = setTimeout(function () {
      textPinHintEl.hidden = true;
    }, 2200);
  }

  function closeTextSelPop() {
    if (textSelPopEl) textSelPopEl.hidden = true;
    if (textSelFormEl) textSelFormEl.hidden = true;
    if (textSelTriggerBtn) textSelTriggerBtn.hidden = false;
    if (textSelInputEl) textSelInputEl.value = "";
    pendingTextSelection = null;
  }

  function elementOfNode(node) {
    if (!node) return null;
    return node.nodeType === 1 ? node : node.parentElement;
  }

  function resolveTextSelectionContext() {
    if (!doc.can_write || !window.getSelection) return null;
    var sel = window.getSelection();
    if (!sel || sel.rangeCount === 0 || sel.isCollapsed) return null;
    var rawText = String(sel.toString() || "");
    var cleaned = rawText.replace(/^\s+|\s+$/g, "");
    if (!cleaned) return null;
    if (cleaned.length > 4000) cleaned = cleaned.slice(0, 4000);

    var range = sel.getRangeAt(0);
    var startEl = elementOfNode(range.startContainer);
    var endEl = elementOfNode(range.endContainer);
    var commonEl = elementOfNode(range.commonAncestorContainer);
    if (!startEl || !endEl || !commonEl) return null;

    var forbiddenSelector = "textarea, input, select, button, [data-ui-chrome], #pinlist, #thread, .text-notes, .ctx-ln-note, .prompt-pins, #text-sel-pop, #composer, .inline-pin-pop, #meta";
    if ((startEl.closest && startEl.closest(forbiddenSelector)) || (endEl.closest && endEl.closest(forbiddenSelector))) {
      return null;
    }

    var mIdx = null;
    var hostEl = null;
    var fieldName = "";

    if (term && !term.hidden && term.contains(startEl) && term.contains(endEl)) {
      var curCmd = frames[index];
      if (!curCmd || curCmd.kind !== "command") return null;
      mIdx = index;
      hostEl = term.querySelector("[data-trace-field]") || term;
      fieldName = "command";
    } else if (traceBox && !traceBox.hidden && traceBox.contains(startEl) && traceBox.contains(endEl)) {
      var curTr = frames[index];
      if (!curTr || curTr.kind !== "telemetry") return null;
      mIdx = index;
      var trFieldEl = startEl.closest && startEl.closest("[data-trace-field]");
      var trEndFieldEl = endEl.closest && endEl.closest("[data-trace-field]");
      if (trFieldEl && trFieldEl === trEndFieldEl) {
        hostEl = trFieldEl;
        fieldName = trFieldEl.getAttribute("data-trace-field") || "text";
      } else {
        hostEl = traceBox;
        fieldName = "text";
      }
    } else {
      var promptPre = document.getElementById("prompttext");
      if (promptPre && promptPre.contains(startEl) && promptPre.contains(endEl)) {
        mIdx = -1;
        hostEl = promptPre;
        fieldName = "prompt";
      } else {
        var textEntry = startEl.closest && startEl.closest(".text-entry[data-index]");
        var endTextEntry = endEl.closest && endEl.closest(".text-entry[data-index]");
        if (textEntry && textEntry === endTextEntry) {
          var teIdx = Number(textEntry.getAttribute("data-index"));
          var teFrame = frames[teIdx];
          if (!teFrame || teFrame.kind === "frame") return null;
          mIdx = teIdx;
          var teFieldEl = startEl.closest("[data-trace-field]");
          var teEndFieldEl = endEl.closest("[data-trace-field]");
          if (teFieldEl && teFieldEl === teEndFieldEl) {
            hostEl = teFieldEl;
            fieldName = teFieldEl.getAttribute("data-trace-field") || "";
          } else {
            hostEl = textEntry;
            fieldName = teFrame.kind === "command" ? "command" : "text";
          }
        } else {
          var ctxBannerPrompt = startEl.closest && startEl.closest(".ctx-banner-prompt");
          var endCtxBannerPrompt = endEl.closest && endEl.closest(".ctx-banner-prompt");
          if (ctxBannerPrompt && ctxBannerPrompt === endCtxBannerPrompt) {
            mIdx = -1;
            hostEl = ctxBannerPrompt;
            fieldName = "prompt";
          } else {
            var ctxCard = startEl.closest && startEl.closest(".ctx-card[data-index]");
            var endCtxCard = endEl.closest && endEl.closest(".ctx-card[data-index]");
            if (ctxCard && ctxCard === endCtxCard) {
              var ccIdx = Number(ctxCard.getAttribute("data-index"));
              var ccFrame = frames[ccIdx];
              if (!ccFrame || ccFrame.kind === "frame") return null;
              mIdx = ccIdx;
              var ccFieldEl = startEl.closest("[data-trace-field]");
              var ccEndFieldEl = endEl.closest("[data-trace-field]");
              if (ccFieldEl && ccFieldEl === ccEndFieldEl) {
                hostEl = ccFieldEl;
                fieldName = ccFieldEl.getAttribute("data-trace-field") || (ccFrame.kind === "command" ? "command" : "text");
              } else {
                hostEl = ctxCard.querySelector(".ctx-lines") || ctxCard;
                fieldName = ccFrame.kind === "command" ? "command" : "text";
              }
            } else {
              var pvCard = startEl.closest && startEl.closest(".pv-mode-card");
              var endPvCard = endEl.closest && endEl.closest(".pv-mode-card");
              if (pvCard && pvCard === endPvCard && !pvCard.querySelector(".entry-shot-wrap")) {
                var pvBodyHost = pvCard.querySelector("[data-trace-field], pre") || pvCard;
                if (pvCard.hasAttribute("data-index")) {
                  var pvIdx = Number(pvCard.getAttribute("data-index"));
                  var pvFrame = frames[pvIdx];
                  if (!pvFrame || pvFrame.kind === "frame") return null;
                  mIdx = pvIdx;
                  hostEl = pvBodyHost;
                  fieldName = pvBodyHost.getAttribute("data-trace-field") || (pvFrame.kind === "command" ? "command" : "text");
                } else if (pvCard.getAttribute("data-entry-kind") === "user_prompt") {
                  mIdx = -1;
                  hostEl = pvBodyHost;
                  fieldName = "prompt";
                }
              }
            }
          }
        }
      }
    }

    if (mIdx === null || !hostEl) return null;

    var selStart = 0;
    var selEnd = 0;
    try {
      if (hostEl.contains(range.startContainer) && hostEl.contains(range.endContainer)) {
        var preRange = document.createRange();
        preRange.selectNodeContents(hostEl);
        preRange.setEnd(range.startContainer, range.startOffset);
        selStart = preRange.toString().length;
        selEnd = selStart + range.toString().length;
      }
    } catch (e) {
      selStart = 0;
      selEnd = 0;
    }

    var rect = range.getBoundingClientRect();
    var hostRect = hostEl.getBoundingClientRect();
    if ((!rect || (!rect.width && !rect.height)) && range.getClientRects) {
      var rects = range.getClientRects();
      if (rects && rects.length) rect = rects[0];
    }
    if (!rect || (!rect.width && !rect.height)) {
      rect = hostRect;
    }
    var nx = hostRect.width > 0 ? clamp01((rect.left + rect.width / 2 - hostRect.left) / hostRect.width) : 0.5;
    var ny = hostRect.height > 0 ? clamp01((rect.top + rect.height / 2 - hostRect.top) / hostRect.height) : 0.5;

    return {
      mIdx: mIdx,
      selectedText: cleaned,
      selectionStart: selStart,
      selectionEnd: selEnd,
      field: fieldName || "",
      x: nx,
      y: ny,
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

  function positionTextSelPop(rect, expanded) {
    if (!textSelPopEl || !rect) return;
    var live = isLiveWritable();
    var estW = expanded ? 308 : (live ? 210 : 176);
    var estH = expanded ? (live ? 186 : 156) : 34;
    var vw = window.innerWidth || 1024;
    var vh = window.innerHeight || 768;
    var left = Math.round((rect.left + rect.right) / 2 - estW / 2);
    left = Math.max(10, Math.min(vw - estW - 10, left));
    var top = Math.round(rect.bottom + 8);
    if (top + estH > vh - 10) {
      top = Math.max(10, Math.round(rect.top - estH - 8));
    }
    textSelPopEl.style.left = left + "px";
    textSelPopEl.style.top = top + "px";
  }

  function openTextSelPop(selCtx, expandImmediately) {
    if (!textSelPopEl || !selCtx) return;
    pendingTextSelection = selCtx;
    syncLiveCommentUI();
    var snippet = selCtx.selectedText.length > 140 ? (selCtx.selectedText.slice(0, 137) + "…") : selCtx.selectedText;
    if (textSelQuoteEl) textSelQuoteEl.textContent = "“" + snippet + "”";
    textSelPopEl.hidden = false;
    if (expandImmediately) {
      if (textSelTriggerBtn) textSelTriggerBtn.hidden = true;
      if (textSelFormEl) textSelFormEl.hidden = false;
      positionTextSelPop(selCtx.rect, true);
      if (textSelInputEl) {
        textSelInputEl.value = "";
        textSelInputEl.focus();
      }
    } else {
      if (textSelFormEl) textSelFormEl.hidden = true;
      if (textSelTriggerBtn) textSelTriggerBtn.hidden = false;
      positionTextSelPop(selCtx.rect, false);
    }
  }

  function commitTextSelectionPin(rawComment, explicitSel) {
    var selCtx = explicitSel || pendingTextSelection || resolveTextSelectionContext();
    if (!doc.can_write || !selCtx || !trimStr(selCtx.selectedText)) return false;
    var commentVal = trimStr(rawComment != null ? rawComment : (textSelInputEl ? textSelInputEl.value : ""));
    if (!commentVal) return false;
    if (commentVal.length > 2000) commentVal = commentVal.slice(0, 2000);

    var targetIdx = selCtx.mIdx;
    if (targetIdx >= 0 && index !== targetIdx) {
      show(targetIdx, {keepTextScroll: true, keepContextScroll: true});
    }
    var destPins = momentPinsRef(targetIdx);
    var newPin = {
      id: newID(),
      author: doc.viewer || "",
      text: commentVal,
      selected_text: selCtx.selectedText,
      selection_start: selCtx.selectionStart || 0,
      selection_end: selCtx.selectionEnd || 0,
      field: selCtx.field || "",
      created_at: new Date().toISOString(),
      x: clamp01(selCtx.x),
      y: clamp01(selCtx.y)
    };
    destPins.push(newPin);
    selected = {kind: "pin", i: destPins.length - 1, mIdx: targetIdx};
    api.pins = pins;
    api.selected = selected;
    closeTextSelPop();
    try {
      if (window.getSelection) window.getSelection().removeAllRanges();
    } catch (e) {}
    if (targetIdx === index) dirty = true;
    draw();
    refreshStageTextQuotes();
    renderPins();
    syncDeleteBtn();
    renderPromptSurface();
    refreshActiveModeViews();
    enqueueSave(targetIdx);
    return true;
  }

  if (textSelTriggerBtn) {
    textSelTriggerBtn.addEventListener("pointerdown", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
    });
    textSelTriggerBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      if (!pendingTextSelection) {
        var curSel = resolveTextSelectionContext();
        if (!curSel) { closeTextSelPop(); return; }
        pendingTextSelection = curSel;
      }
      openTextSelPop(pendingTextSelection, true);
    });
  }
  if (textSelCancelBtn) {
    textSelCancelBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      closeTextSelPop();
    });
  }
  if (textSelSaveBtn) {
    textSelSaveBtn.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      commitTextSelectionPin();
    });
  }
  if (textSelInputEl) {
    textSelInputEl.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape") {
        ev.preventDefault();
        closeTextSelPop();
      } else if (ev.key === "Enter" && !ev.shiftKey) {
        ev.preventDefault();
        commitTextSelectionPin();
      }
    });
  }

  function handleSelectionGesture(ev) {
    if (!doc.can_write) return;
    if (ev && ev.target && textSelPopEl && textSelPopEl.contains(ev.target)) return;
    setTimeout(function () {
      if (textSelPopEl && !textSelPopEl.hidden && textSelFormEl && !textSelFormEl.hidden && document.activeElement === textSelInputEl) {
        return;
      }
      var selCtx = resolveTextSelectionContext();
      if (selCtx) {
        openTextSelPop(selCtx, tool === "pin");
      } else if (textSelPopEl && !textSelPopEl.hidden && (!textSelFormEl || textSelFormEl.hidden)) {
        closeTextSelPop();
      }
    }, 10);
  }
  listenGlobal(document, "mouseup", handleSelectionGesture);
  listenGlobal(document, "touchend", handleSelectionGesture, {passive: true});
  var selChangeTimer = null;
  listenGlobal(document, "selectionchange", function () {
    if (!doc.can_write || (window.innerWidth || 1024) > 960) return;
    if (selChangeTimer) clearTimeout(selChangeTimer);
    selChangeTimer = setTimeout(function () { handleSelectionGesture(null); }, 180);
  });
  listenGlobal(document, "keyup", function (ev) {
    if (ev.key === "Escape" && textSelPopEl && !textSelPopEl.hidden) {
      closeTextSelPop();
      return;
    }
    if (ev.shiftKey || ev.key === "ArrowLeft" || ev.key === "ArrowRight" || ev.key === "ArrowUp" || ev.key === "ArrowDown") {
      handleSelectionGesture(ev);
    }
  });
  listenGlobal(document, "pointerdown", function (ev) {
    if (!textSelPopEl || textSelPopEl.hidden) return;
    if (textSelPopEl.contains(ev.target)) return;
    if (ev.target && ev.target.closest && ev.target.closest("[data-tool='pin']")) return;
    if (textSelFormEl && !textSelFormEl.hidden) {
      closeTextSelPop();
    }
  });
  listenGlobal(document, "click", function (ev) {
    var mk = ev.target && ev.target.closest ? ev.target.closest("mark.pin-quote-mark") : null;
    if (!mk) return;
    ev.stopPropagation();
    var mIdx = Number(mk.getAttribute("data-pin-moment"));
    var pIdx = Number(mk.getAttribute("data-pin-idx"));
    if (isNaN(mIdx) || isNaN(pIdx)) return;
    pause();
    if (mIdx >= 0 && mIdx !== index) show(mIdx, {keepTextScroll: true, keepContextScroll: true});
    selected = {kind: "pin", i: pIdx, mIdx: mIdx};
    api.selected = selected;
    draw();
    refreshStageTextQuotes();
    renderPins();
    syncDeleteBtn();
    renderPromptSurface();
    refreshActiveModeViews();
  });

  document.querySelectorAll("[data-tool]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var nextTool = btn.getAttribute("data-tool");
      tool = nextTool;
      document.querySelectorAll("[data-tool]").forEach(function (b) { b.setAttribute("aria-pressed", b === btn ? "true" : "false"); });
      closeInlinePinPop();
      closeComposer();
      syncStageInkPointerEvents();
      refreshSurfaceCursors();
      if (nextTool === "pin" && doc.can_write) {
        var existingSel = resolveTextSelectionContext() || pendingTextSelection;
        if (existingSel) {
          openTextSelPop(existingSel, true);
        } else if (frames[index] && frames[index].kind !== "frame") {
          flashTextPinHint();
        }
      }
    });
  });
  document.querySelectorAll(".swatch").forEach(function (btn) {
    btn.addEventListener("click", function () {
      color = btn.getAttribute("data-color");
      document.querySelectorAll(".swatch").forEach(function (s) { s.setAttribute("aria-pressed", s === btn ? "true" : "false"); });
    });
  });
  function pause() {
    var wasPlaying = playing;
    playing = false;
    ++playTickToken;
    playBtn.setAttribute("aria-pressed", "false");
    if (timer) clearTimeout(timer);
    timer = null;
    api.playing = false;
    if (wasPlaying && frames.length) {
      syncSelectedStepInURL(true);
    }
    kickPreload(index);
    scheduleStageFullUpgrade(index, showToken);
  }
  function branchName(f) { return (f && f.branch) ? f.branch : "main"; }
  var multi = (doc.branches || []).length > 1;
  var path = ["main"];
  (function readPath() {
    var q = "";
    try { q = new URLSearchParams(location.search).get("path") || ""; } catch (e) { q = ""; }
    if (!q) return;
    path = q.split(",").filter(Boolean);
    if (path[0] !== "main") path.unshift("main");
  })();
  function forksAt(i) {
    var f = frames[i];
    if (!f) return [];
    var out = [];
    (doc.branches || []).forEach(function (b) {
      if (!b.fork) return;
      var from = b.fork.branch || "main";
      if (from === branchName(f) && b.fork.seq === f.seq && b.fork.kind === f.kind && path.indexOf(b.id) < 0) out.push(b);
    });
    return out;
  }
  function routeIndexes() {
    var route = [];
    var stop = -1;
    var choices = [];
    function walk(branch) {
      var nodes = [];
      frames.forEach(function (f, i) { if (f.kind !== "telemetry" && branchName(f) === branch) nodes.push({f: f, i: i}); });
      nodes.sort(function (a, b) { return (a.f.seq || 0) - (b.f.seq || 0); });
      for (var n = 0; n < nodes.length; n++) {
        route.push(nodes[n].i);
        var kids = [];
        (doc.branches || []).forEach(function (b) {
          if (!b.fork) return;
          var from = b.fork.branch || "main";
          if (from === branch && b.fork.seq === nodes[n].f.seq && b.fork.kind === nodes[n].f.kind) kids.push(b);
        });
        if (!kids.length) continue;
        var chosen = null;
        kids.forEach(function (b) { if (path.indexOf(b.id) >= 0) chosen = b; });
        if (!chosen) { stop = route.length - 1; choices = kids; return; }
        walk(chosen.id);
        if (chosen.join) continue;
        return;
      }
    }
    walk("main");
    return {route: route, stop: stop, choices: choices};
  }
  function hideForks() {
    var box = document.getElementById("forks");
    if (!box) return;
    box.hidden = true;
    box.innerHTML = "";
  }
  function laneOf(id) {
    var nodes = [];
    frames.forEach(function (f, i) { if (f.kind !== "telemetry" && branchName(f) === id) nodes.push({f: f, i: i}); });
    nodes.sort(function (a, b) { return (a.f.seq || 0) - (b.f.seq || 0) || a.i - b.i; });
    return nodes;
  }
  function showForks(i) {
    pause();
    var box = document.getElementById("forks");
    var kids = forksAt(i);
    if (!box || !kids.length) return;
    box.hidden = false;
    box.innerHTML = "";
    kids.forEach(function (b) {
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "lane-card";
      btn.setAttribute("data-branch", b.id);
      var nodes = laneOf(b.id);
      var first = null;
      var framesOnLane = 0;
      nodes.forEach(function (n) {
        if (n.f.kind === "frame") framesOnLane++;
        if (!first && n.f.kind === "frame" && n.f.image_url) first = n.f;
      });
      if (first) {
        var shot = takeHarvestedImage(null, first.image_url, "", "", framePreviewURL(first), null);
        btn.appendChild(shot);
      }
      var name = document.createElement("span");
      name.className = "name";
      name.textContent = b.id;
      btn.appendChild(name);
      var count = document.createElement("span");
      count.className = "count";
      count.textContent = framesOnLane === 1 ? "1 frame" : framesOnLane + " frames";
      btn.appendChild(count);
      btn.addEventListener("click", function () {
        path.push(b.id);
        var params = new URLSearchParams(location.search);
        params.set("path", path.join(","));
        history.replaceState(null, "", location.pathname + "?" + params.toString());
        hideForks();
        var plan = routeIndexes();
        var at = plan.route.indexOf(i);
        if (at < 0) at = plan.route.indexOf(index);
        if (at >= 0) {
          var nextOnRoute = -1;
          for (var r = at + 1; r < plan.route.length; r++) {
            if (momentMatchesPlayerFilter(plan.route[r])) {
              nextOnRoute = plan.route[r];
              break;
            }
            if (plan.stop === r) {
              showForks(plan.route[r]);
              return;
            }
          }
          if (nextOnRoute >= 0) {
            show(nextOnRoute);
            if (!stepAhead().end) play();
          }
        }
      });
      box.appendChild(btn);
    });
  }
  function drawJourney() {
    var host = document.getElementById("journey");
    if (!host || !multi) return;
    host.hidden = false;
    var order = [];
    (doc.branches || []).forEach(function (b) { if (b.id && order.indexOf(b.id) < 0) order.push(b.id); });
    frames.forEach(function (f) { var id = branchName(f); if (order.indexOf(id) < 0) order.push(id); });
    var mainAt = order.indexOf("main");
    if (mainAt > 0) { order.splice(mainAt, 1); order.unshift("main"); }
    var labelW = 96;
    var gapX = 44;
    var laneH = 48;
    var padY = 16;
    var longest = 1;
    var lanes = {};
    order.forEach(function (id) {
      lanes[id] = laneOf(id);
      if (lanes[id].length > longest) longest = lanes[id].length;
    });
    var width = labelW + 28 + longest * gapX;
    var height = padY * 2 + order.length * laneH;
    var ns = "http://www.w3.org/2000/svg";
    host.innerHTML = "";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("viewBox", "0 0 " + width + " " + height);
    svg.setAttribute("role", "img");
    svg.setAttribute("aria-label", "Journey");
    svg.style.minWidth = width + "px";
    function pointKey(branch, kind, seq) { return branch + ":" + kind + ":" + seq; }
    var pos = {};
    order.forEach(function (id, row) {
      var y = padY + row * laneH + laneH / 2;
      var rule = document.createElementNS(ns, "line");
      rule.setAttribute("class", "lane");
      rule.setAttribute("x1", labelW);
      rule.setAttribute("x2", width - 12);
      rule.setAttribute("y1", y);
      rule.setAttribute("y2", y);
      svg.appendChild(rule);
      var label = document.createElementNS(ns, "text");
      label.setAttribute("class", "lane-label");
      label.setAttribute("x", 8);
      label.setAttribute("y", y + 4);
      label.textContent = id;
      svg.appendChild(label);
      lanes[id].forEach(function (n, k) {
        pos[pointKey(id, n.f.kind, n.f.seq)] = {x: labelW + 18 + k * gapX, y: y, i: n.i, kind: n.f.kind};
      });
    });
    function addEdge(a, b) {
      if (!a || !b) return;
      var line = document.createElementNS(ns, "line");
      line.setAttribute("class", "edge");
      line.setAttribute("x1", a.x);
      line.setAttribute("y1", a.y);
      line.setAttribute("x2", b.x);
      line.setAttribute("y2", b.y);
      svg.appendChild(line);
    }
    order.forEach(function (id) {
      var nodes = lanes[id];
      for (var k = 1; k < nodes.length; k++) {
        addEdge(pos[pointKey(id, nodes[k - 1].f.kind, nodes[k - 1].f.seq)], pos[pointKey(id, nodes[k].f.kind, nodes[k].f.seq)]);
      }
    });
    (doc.branches || []).forEach(function (b) {
      if (!b.fork || !lanes[b.id] || !lanes[b.id].length) return;
      var fromId = b.fork.branch || "main";
      var from = pos[pointKey(fromId, b.fork.kind, b.fork.seq)];
      var first = lanes[b.id][0];
      addEdge(from, pos[pointKey(b.id, first.f.kind, first.f.seq)]);
      if (!b.join) return;
      var parent = lanes[fromId] || [];
      var next = null;
      parent.forEach(function (n) {
        if (next) return;
        if ((n.f.seq || 0) > b.fork.seq || ((n.f.seq || 0) === b.fork.seq && n.f.kind !== b.fork.kind)) next = n;
      });
      var last = lanes[b.id][lanes[b.id].length - 1];
      if (next) addEdge(pos[pointKey(b.id, last.f.kind, last.f.seq)], pos[pointKey(fromId, next.f.kind, next.f.seq)]);
    });
    order.forEach(function (id) {
      lanes[id].forEach(function (n) {
        var at = pos[pointKey(id, n.f.kind, n.f.seq)];
        var dot = document.createElementNS(ns, "circle");
        dot.setAttribute("class", n.i === index ? "node now" : "node");
        dot.setAttribute("data-i", String(n.i));
        dot.setAttribute("cx", at.x);
        dot.setAttribute("cy", at.y);
        dot.setAttribute("r", n.f.kind === "command" ? 6 : 8);
        var title = document.createElementNS(ns, "title");
        title.textContent = id + " · " + (n.f.kind === "command" ? "command " : "frame ") + n.f.seq;
        dot.appendChild(title);
        dot.addEventListener("click", function () { pause(); hideForks(); show(n.i); });
        svg.appendChild(dot);
      });
    });
    host.appendChild(svg);
  }

  // Network & Shell Tool Graph (bottom of Step sidebar, below Run comments)
  var toolGraphSecEl = document.getElementById("toolgraphsec");
  var toolGraphCountEl = document.getElementById("toolgraphcount");
  var toolGraphErrEl = document.getElementById("toolgrapherr");
  var toolGraphFiltersEl = document.getElementById("toolgraphfilters");
  var toolGraphHostEl = document.getElementById("toolgraph");
  var toolGraphDetailEl = document.getElementById("toolgraphdetail");
  var toolGraphListEl = document.getElementById("toolgraphlist");
  var asideCardEl = document.querySelector("aside.card");
  var stageWrapBoxEl = document.querySelector(".stage-wrap");

  var TG_SURFACE_ORDER = ["shell", "network", "agent", "file", "tool"];
  var TG_SURFACE_META = {
    shell: {key: "shell", label: "Shell", tag: "SH", glyph: "$_", color: "#34d399", rank: 0},
    network: {key: "network", label: "Net", tag: "NET", glyph: "◎", color: "#38bdf8", rank: 1},
    agent: {key: "agent", label: "Agents", tag: "AGT", glyph: "◈", color: "#a78bfa", rank: 2},
    file: {key: "file", label: "Files", tag: "FILE", glyph: "▤", color: "#fbbf24", rank: 3},
    tool: {key: "tool", label: "Tools", tag: "TOOL", glyph: "⚙", color: "#f472b6", rank: 4}
  };
  var TG_MULTI_SUBCMD = (function () {
    var m = Object.create(null);
    "git,go,npm,pnpm,yarn,bun,npx,cargo,docker,kubectl,gcloud,aws,gh,make,pytest,playwright,23step,stripe,uv,pip,pip3,brew,helm,terraform,wrangler,supabase,vercel,netlify".split(",").forEach(function (w) { m[w] = 1; });
    return m;
  })();
  var TG_INTERPRETERS = (function () {
    var m = Object.create(null);
    "python,python3,node,deno,ts-node,tsx,ruby,perl,php,Rscript".split(",").forEach(function (w) { m[w] = 1; });
    return m;
  })();
  var TG_SKIP_HOSTS = {
    "www.w3.org": 1,
    "w3.org": 1,
    "json-schema.org": 1,
    "schema.org": 1,
    "schemas.openxmlformats.org": 1,
    "purl.org": 1
  };

  var toolGraphFilter = "all";
  var toolGraphSelectedKey = "";
  var toolGraphHoverKey = "";
  var toolGraphStepCursor = Object.create(null);
  var toolGraphModel = null;
  var toolGraphRenderedSig = "";
  var toolGraphDom = {
    nodesByKey: Object.create(null),
    spokesByKey: Object.create(null),
    arcs: [],
    rowsByKey: Object.create(null)
  };

  function syncAsideStretch() {
    if (!asideCardEl) return;
    var hasGraph = !!(toolGraphSecEl && !toolGraphSecEl.hidden);
    if (!hasGraph || typeof window === "undefined" || window.innerWidth <= 960 || viewMode === "preview" || stageExpanded) {
      asideCardEl.classList.remove("is-fill-space");
      return;
    }
    var stageH = stageWrapBoxEl ? stageWrapBoxEl.offsetHeight : 0;
    asideCardEl.classList.toggle("is-fill-space", stageH > 480 && stageH < 2400);
  }

  function unescapeJSONFragment(s) {
    return String(s || "").replace(/\\(["\\/bfnrt]|u[0-9a-fA-F]{4})/g, function (_m, esc) {
      if (esc === "n") return "\n";
      if (esc === "r") return "\r";
      if (esc === "t") return "\t";
      if (esc.charAt(0) === "u") return String.fromCharCode(parseInt(esc.slice(1), 16));
      return esc;
    });
  }

  function parseToolArgsInfo(rawArgs) {
    var raw = String(rawArgs || "");
    var t = trimStr(raw);
    var obj = null;
    if (t.charAt(0) === "{" && t.length <= 65536) {
      try {
        var parsed = JSON.parse(t);
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) obj = parsed;
      } catch (e) {}
    }
    return {raw: raw, obj: obj};
  }

  function pickToolArg(info, keys) {
    if (!info) return "";
    var o = info.obj;
    if (o) {
      var containers = [o];
      if (o.input && typeof o.input === "object") containers.push(o.input);
      if (o.Arguments && typeof o.Arguments === "object") containers.push(o.Arguments);
      if (o.arguments && typeof o.arguments === "object") containers.push(o.arguments);
      if (o.args && typeof o.args === "object") containers.push(o.args);
      for (var ci = 0; ci < containers.length; ci++) {
        var c = containers[ci];
        for (var ki = 0; ki < keys.length; ki++) {
          var v = c[keys[ki]];
          if (typeof v === "string" && trimStr(v)) return trimStr(v);
          if (Array.isArray(v) && v.length && typeof v[0] === "string" && trimStr(v[0])) return trimStr(v[0]);
        }
      }
    }
    if (info.raw) {
      for (var ri = 0; ri < keys.length; ri++) {
        var kEsc = keys[ri].replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
        var re = new RegExp('"' + kEsc + '"\\s*:\\s*"((?:\\\\.|[^"\\\\])*)"?');
        var m = re.exec(info.raw);
        if (m && m[1]) {
          var v2 = trimStr(unescapeJSONFragment(m[1]));
          if (v2) return v2;
        }
      }
    }
    return "";
  }

  function truncateGraphLabel(s, maxLen) {
    var clean = trimStr(String(s || "").replace(/\s+/g, " "));
    if (!clean) return "";
    if (clean.length <= maxLen) return clean;
    return clean.slice(0, Math.max(4, maxLen - 1)) + "…";
  }

  function cleanHostDisplay(rawHost, port, scheme) {
    var h = String(rawHost || "").toLowerCase().replace(/^\[|\]$/g, "");
    if (!h) return "";
    if (h.indexOf("www.") === 0 && h.length > 4) h = h.slice(4);
    if (TG_SKIP_HOSTS[h]) return "";
    var p = String(port || "");
    var isLoop = (h === "localhost" || h === "127.0.0.1" || h === "0.0.0.0" || h === "::1");
    if (p && (isLoop || (p !== "80" && p !== "443"))) {
      return h + ":" + p;
    }
    if (!isLoop && h.indexOf(".") < 0 && scheme !== "http" && scheme !== "https" && scheme !== "ws" && scheme !== "wss") {
      return "";
    }
    return h;
  }

  function extractNetworkTargetsFromText(text) {
    var s = String(text || "");
    if (!s) return [];
    if (s.length > 16384) s = s.slice(0, 16384);
    var out = [];
    var seen = Object.create(null);
    function addHost(host, sample, tag) {
      if (!host || seen[host]) return;
      seen[host] = true;
      out.push({host: host, sample: sample || host, tag: tag || "NET"});
    }
    var urlRe = /\b(https?|wss?):\/\/([^\s"'`<>()[\]{},;]+)/gi;
    var um;
    while ((um = urlRe.exec(s)) !== null) {
      var scheme = um[1].toLowerCase();
      var rest = um[2].replace(/[.,;:!?)'"\]]+$/, "");
      var slash = rest.indexOf("/");
      var authority = slash >= 0 ? rest.slice(0, slash) : rest;
      var pathPart = slash >= 0 ? rest.slice(slash) : "";
      var atIdx = authority.lastIndexOf("@");
      if (atIdx >= 0) authority = authority.slice(atIdx + 1);
      var hostPart = authority;
      var portPart = "";
      var colonIdx = authority.lastIndexOf(":");
      if (colonIdx > 0 && authority.indexOf("]") < colonIdx) {
        var candPort = authority.slice(colonIdx + 1);
        if (/^\d{2,5}$/.test(candPort)) {
          hostPart = authority.slice(0, colonIdx);
          portPart = candPort;
        }
      }
      var disp = cleanHostDisplay(hostPart, portPart, scheme);
      if (disp) {
        var shortPath = pathPart.split("?")[0];
        if (shortPath.length > 34) shortPath = shortPath.slice(0, 33) + "…";
        addHost(disp, scheme + "://" + disp + (shortPath && shortPath !== "/" ? shortPath : ""), "NET");
      }
    }
    var loopRe = /\b(localhost|127\.0\.0\.1|0\.0\.0\.0):(\d{2,5})\b/g;
    var lm;
    while ((lm = loopRe.exec(s)) !== null) {
      var lHost = lm[1] + ":" + lm[2];
      addHost(lHost, lHost, "NET");
    }
    var cdpRe = /--remote-debugging-port(?:=|\s+)(\d{2,5})\b/;
    var cm = cdpRe.exec(s);
    if (cm) {
      addHost("127.0.0.1:" + cm[1], "CDP 127.0.0.1:" + cm[1], "CDP");
    }
    return out;
  }

  function splitShellSegmentsTop(cmdStr) {
    var s = String(cmdStr || "");
    var segs = [];
    var cur = "";
    var q = "";
    for (var i = 0; i < s.length; i++) {
      var ch = s.charAt(i);
      if (q) {
        cur += ch;
        if (ch === "\\" && q !== "'" && i + 1 < s.length) {
          cur += s.charAt(++i);
        } else if (ch === q) {
          q = "";
        }
        continue;
      }
      if (ch === "'" || ch === "\"" || ch === "`") {
        q = ch;
        cur += ch;
        continue;
      }
      if (ch === "\\" && i + 1 < s.length) {
        cur += ch + s.charAt(++i);
        continue;
      }
      if (ch === "\n" || ch === ";") {
        if (trimStr(cur)) segs.push(trimStr(cur));
        cur = "";
        continue;
      }
      if ((ch === "&" && s.charAt(i + 1) === "&") || (ch === "|" && s.charAt(i + 1) === "|")) {
        if (trimStr(cur)) segs.push(trimStr(cur));
        cur = "";
        i++;
        continue;
      }
      if (ch === "|" && s.charAt(i + 1) !== "|") {
        if (trimStr(cur)) segs.push(trimStr(cur));
        cur = "";
        continue;
      }
      cur += ch;
    }
    if (trimStr(cur)) segs.push(trimStr(cur));
    return segs;
  }

  function tokenizeShellWords(seg) {
    var words = [];
    var cur = "";
    var q = "";
    for (var i = 0; i < seg.length; i++) {
      var ch = seg.charAt(i);
      if (q) {
        if (ch === "\\" && q !== "'" && i + 1 < seg.length) {
          cur += seg.charAt(++i);
        } else if (ch === q) {
          q = "";
        } else {
          cur += ch;
        }
        continue;
      }
      if (/\s/.test(ch)) {
        if (cur) { words.push(cur); cur = ""; }
        continue;
      }
      if (ch === "'" || ch === "\"" || ch === "`") {
        q = ch;
        continue;
      }
      if (ch === "\\" && i + 1 < seg.length) {
        cur += seg.charAt(++i);
        continue;
      }
      if (ch === ">" || ch === "<") {
        if (cur && !/^\d+$/.test(cur)) words.push(cur);
        cur = "";
        if (seg.charAt(i + 1) === ">" || seg.charAt(i + 1) === "&") i++;
        while (i + 1 < seg.length && /\s/.test(seg.charAt(i + 1))) i++;
        while (i + 1 < seg.length && !/\s/.test(seg.charAt(i + 1))) i++;
        continue;
      }
      cur += ch;
    }
    if (cur) words.push(cur);
    return words;
  }

  function basePathToken(p) {
    var clean = String(p || "").replace(/\\/g, "/").replace(/\/+$/, "");
    var sl = clean.lastIndexOf("/");
    return sl >= 0 ? clean.slice(sl + 1) : clean;
  }

  function parseShellSegmentLabel(seg, depth) {
    var words = tokenizeShellWords(seg);
    var idx = 0;
    while (idx < words.length) {
      var w = words[idx];
      if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(w)) { idx++; continue; }
      var bw = basePathToken(w);
      if (bw === "sudo" || bw === "env" || bw === "nohup" || bw === "time" || bw === "nice" || bw === "command") {
        idx++;
        while (idx < words.length && words[idx].charAt(0) === "-") idx++;
        continue;
      }
      if (bw === "timeout" && idx + 2 < words.length) {
        idx += 2;
        continue;
      }
      if ((bw === "sh" || bw === "bash" || bw === "zsh") && (depth || 0) < 2) {
        for (var si = idx + 1; si < words.length; si++) {
          if (/^-[A-Za-z]*c$/.test(words[si]) && words[si + 1]) {
            var innerSegs = splitShellSegmentsTop(words[si + 1]);
            for (var ii = 0; ii < innerSegs.length; ii++) {
              var innerRes = parseShellSegmentLabel(innerSegs[ii], (depth || 0) + 1);
              if (innerRes && !innerRes.setupOnly) return innerRes;
            }
          }
        }
      }
      break;
    }
    if (idx >= words.length) return null;
    var rawBin = words[idx].replace(/^[({]+/, "");
    var bin = basePathToken(rawBin);
    if (!bin) return null;
    var lowerBin = bin.toLowerCase();
    if (lowerBin === "cd" || lowerBin === "export" || lowerBin === "true" || lowerBin === ":" || lowerBin === "set") {
      var arg1 = words[idx + 1] ? basePathToken(words[idx + 1]) : "";
      return {
        key: lowerBin + (arg1 ? (" " + arg1) : ""),
        label: lowerBin + (arg1 ? (" " + arg1) : ""),
        bin: lowerBin,
        setupOnly: true
      };
    }
    if (TG_MULTI_SUBCMD[lowerBin]) {
      var sub = "";
      var k = idx + 1;
      while (k < words.length) {
        var tok = words[k];
        if ((lowerBin === "git" && (tok === "-C" || tok === "-c")) || (lowerBin === "docker" && (tok === "-f" || tok === "-p"))) {
          k += 2;
          continue;
        }
        if (tok.charAt(0) === "-") { k++; continue; }
        if (/^[A-Za-z0-9][A-Za-z0-9_:-]{0,18}$/.test(tok)) {
          if ((lowerBin === "npm" || lowerBin === "pnpm" || lowerBin === "yarn" || lowerBin === "bun") && tok === "run" && words[k + 1] && words[k + 1].charAt(0) !== "-") {
            sub = words[k + 1];
          } else {
            sub = tok;
          }
        }
        break;
      }
      var multiLbl = sub ? (lowerBin + " " + sub) : lowerBin;
      return {key: multiLbl.toLowerCase(), label: multiLbl, bin: lowerBin, sub: sub, setupOnly: false};
    }
    if (TG_INTERPRETERS[bin] || TG_INTERPRETERS[lowerBin]) {
      var scriptName = "";
      for (var pi = idx + 1; pi < words.length; pi++) {
        var ptok = words[pi];
        if (ptok === "-c" || ptok === "-e") break;
        if (ptok === "-m" && words[pi + 1]) {
          scriptName = words[pi + 1];
          break;
        }
        if (ptok.charAt(0) === "-") continue;
        scriptName = basePathToken(ptok);
        break;
      }
      var pyLbl = scriptName ? (lowerBin + " " + scriptName) : lowerBin;
      return {key: pyLbl.toLowerCase(), label: pyLbl, bin: lowerBin, setupOnly: false};
    }
    return {key: lowerBin, label: bin, bin: lowerBin, setupOnly: false};
  }

  function analyzeShellCommand(cmdStr) {
    var clean = trimStr(cmdStr);
    if (!clean) {
      return {key: "shell", label: "shell", detail: "$ shell", netTargets: []};
    }
    var segs = splitShellSegmentsTop(clean);
    var chosen = null;
    var fallbackSetup = null;
    for (var i = 0; i < segs.length; i++) {
      var parsed = parseShellSegmentLabel(segs[i], 0);
      if (!parsed) continue;
      if (!parsed.setupOnly) { chosen = parsed; break; }
      if (!fallbackSetup) fallbackSetup = parsed;
    }
    var picked = chosen || fallbackSetup || {key: "shell", label: "shell", bin: "shell"};
    var netTargets = extractNetworkTargetsFromText(clean);
    if (!netTargets.length) {
      if (picked.bin === "gh" || (picked.bin === "git" && /^(push|pull|fetch|clone|ls-remote)$/.test(picked.sub || ""))) {
        netTargets.push({host: "github.com", sample: "$ " + truncateGraphLabel(clean, 56), tag: "NET"});
      } else if (picked.bin === "ssh" || picked.bin === "scp") {
        var sshM = /\b(?:ssh|scp)\b[^\n;]*?\b(?:[A-Za-z0-9._-]+@)?([A-Za-z0-9.-]+\.[A-Za-z]{2,})\b/.exec(clean);
        if (sshM && sshM[1]) {
          netTargets.push({host: sshM[1].toLowerCase(), sample: "$ " + truncateGraphLabel(clean, 56), tag: "SSH"});
        }
      }
    }
    var oneLine = clean.replace(/\s+/g, " ");
    return {
      key: picked.key,
      label: truncateGraphLabel(picked.label, 18),
      detail: "$ " + (oneLine.length > 92 ? (oneLine.slice(0, 91) + "…") : oneLine),
      netTargets: netTargets
    };
  }

  function normalizeWorkspaceRelPath(rawPath) {
    var p = trimStr(rawPath).replace(/^file:\/\//i, "").replace(/\\/g, "/");
    if (!p) return "";
    var ws = trimStr(doc.workspace || "").replace(/\\/g, "/").replace(/\/+$/, "");
    if (ws && p.indexOf(ws + "/") === 0) {
      p = p.slice(ws.length + 1);
    }
    p = p.replace(/^\.\//, "").replace(/\/+$/, "");
    return p;
  }

  function cleanMCPServerName(rawServer) {
    var s = trimStr(rawServer);
    if (!s) return "mcp";
    var parts = s.split("_");
    if (parts.length === 2 && (parts[0].toLowerCase().indexOf(parts[1].toLowerCase()) >= 0 || parts[0] === parts[1])) {
      return parts[1];
    }
    return s;
  }

  function isShellToolName(lower) {
    return lower === "bash" || lower === "run_command" || lower === "exec_command" || lower === "exec" ||
      lower === "run_terminal_cmd" || lower === "execute_command" || lower === "shell" ||
      lower === "terminal" || lower === "sh" || lower === "zsh" || lower === "cmd" ||
      lower === "write_stdin" || lower === "send_command_input" || lower === "command_status";
  }

  function classifyInvocationTargets(inv) {
    var tRaw = trimStr(inv.toolName || "");
    var tLower = tRaw.toLowerCase();
    var info = parseToolArgsInfo(inv.argsRaw);
    var coupled = [];

    // 1. Shell commands (daemon command entries + shell tool calls)
    if (inv.kind === "command" || isShellToolName(tLower)) {
      var cmdStr = inv.command || pickToolArg(info, ["command", "CommandLine", "cmd", "script", "input"]) || (inv.textRaw !== inv.toolName ? inv.textRaw : "");
      if (!cmdStr && (tLower === "command_status" || tLower === "write_stdin")) {
        cmdStr = "shell poll";
      }
      var sh = analyzeShellCommand(cmdStr);
      sh.netTargets.forEach(function (nt) {
        coupled.push({
          key: "net:" + nt.host,
          surface: "network",
          tag: nt.tag || "NET",
          glyph: "◎",
          label: truncateGraphLabel(nt.host, 18),
          fullName: nt.host,
          detail: nt.sample
        });
      });
      return {
        primary: {
          key: "shell:" + sh.key,
          surface: "shell",
          tag: "SH",
          glyph: "$_",
          label: sh.label,
          fullName: sh.label,
          detail: sh.detail
        },
        coupled: coupled
      };
    }

    // 2. MCP server/tool invocations
    var mcpMatch = /^mcp__?([A-Za-z0-9_-]+?)__([A-Za-z0-9_.-]+)$/.exec(tRaw);
    if (mcpMatch || tLower === "call_mcp_tool" || tLower === "list_resources" || tLower === "read_resource") {
      var srv = mcpMatch ? cleanMCPServerName(mcpMatch[1]) : cleanMCPServerName(pickToolArg(info, ["ServerName", "server_name", "server"]));
      var mTool = mcpMatch ? mcpMatch[2] : pickToolArg(info, ["ToolName", "tool_name", "tool", "Uri", "uri"]);
      var shortMcp = mTool ? (srv + ":" + mTool.replace(/^(get_|list_|search_|stripe_)/, "")) : ("mcp:" + srv);
      return {
        primary: {
          key: "net:mcp:" + srv.toLowerCase() + ":" + (mTool || "call").toLowerCase(),
          surface: "network",
          tag: "MCP",
          glyph: "◈",
          label: truncateGraphLabel(shortMcp, 18),
          fullName: mTool ? (srv + " · " + mTool) : srv,
          detail: "MCP " + srv + (mTool ? (" → " + mTool) : "")
        },
        coupled: coupled
      };
    }

    // 3. Web / HTTP / Browser / Marketplace network tools
    if (/^(web_?fetch|fetch|http_request|read_url_content|open_url|web_?search|search_web|google_search|brave_search|exa_search|search_marketplace|browser|browser_navigate|navigate)$/.test(tLower)) {
      var urlArg = pickToolArg(info, ["url", "Url", "URL", "uri", "endpoint", "target_url"]);
      var urlTargets = extractNetworkTargetsFromText(urlArg || inv.argsRaw);
      if (urlTargets.length) {
        var ut = urlTargets[0];
        return {
          primary: {
            key: "net:" + ut.host,
            surface: "network",
            tag: "NET",
            glyph: "◎",
            label: truncateGraphLabel(ut.host, 18),
            fullName: ut.host,
            detail: ut.sample
          },
          coupled: coupled
        };
      }
      var domArg = pickToolArg(info, ["domain"]);
      var qArg = pickToolArg(info, ["query", "q", "queries", "prompt"]);
      var netLbl = tLower === "search_marketplace" ? "marketplace" : (domArg || (tLower.indexOf("search") >= 0 ? "web search" : tLower.replace(/_/g, " ")));
      return {
        primary: {
          key: "net:" + netLbl.toLowerCase(),
          surface: "network",
          tag: "WEB",
          glyph: "◎",
          label: truncateGraphLabel(netLbl, 18),
          fullName: netLbl,
          detail: qArg ? (netLbl + ": " + truncateGraphLabel(qArg, 72)) : netLbl
        },
        coupled: coupled
      };
    }

    // 4. Subagents / Swarm / Workflows
    if (inv.kind === "subagent" || /^(task|agent|invoke_subagent|define_subagent|send_message|manage_subagents|swarm|run_workflow)$/.test(tLower)) {
      var role = pickToolArg(info, ["Role", "TypeName", "subagent_type", "name", "Name", "Recipient", "Description", "description", "action"]) || (inv.textRaw && inv.textRaw !== inv.toolName ? inv.textRaw : "") || tRaw || "subagent";
      var cleanRole = role.split(/\n/)[0];
      var subPrompt = pickToolArg(info, ["Prompt", "prompt", "brief", "Message"]);
      extractNetworkTargetsFromText(subPrompt).slice(0, 2).forEach(function (nt) {
        coupled.push({
          key: "net:" + nt.host,
          surface: "network",
          tag: nt.tag || "NET",
          glyph: "◎",
          label: truncateGraphLabel(nt.host, 18),
          fullName: nt.host,
          detail: nt.sample
        });
      });
      return {
        primary: {
          key: "agent:" + cleanRole.toLowerCase().slice(0, 32),
          surface: "agent",
          tag: "AGT",
          glyph: "◈",
          label: truncateGraphLabel(cleanRole, 18),
          fullName: cleanRole,
          detail: (tRaw ? (tRaw + " · ") : "") + truncateGraphLabel(subPrompt || cleanRole, 76)
        },
        coupled: coupled
      };
    }

    // 5. Files & Workspace Search
    var isRead = /^(read|read_file|view_file|view_file_outline|view_code_item|cat)$/.test(tLower);
    var isWrite = /^(edit|edit_file|multi_edit|multiedit|replace_file_content|multi_replace_file_content|write|write_file|create_file|apply_patch|str_replace_editor|notebookedit|notebook_edit)$/.test(tLower);
    var isSearch = /^(grep|grep_search|ripgrep|search_files|glob|find_by_name|ls|list_dir|directory_tree)$/.test(tLower);
    if (isRead || isWrite || isSearch) {
      var rawPath = pickToolArg(info, ["file_path", "Path", "TargetFile", "AbsolutePath", "path", "notebook_path", "DirectoryPath", "SearchPath", "SearchDirectory"]);
      if (!rawPath && tLower === "apply_patch" && inv.argsRaw) {
        var pm = /\*\*\*\s+(?:Update|Add|Delete)\s+File:\s*([^\r\n"\\]+)/.exec(inv.argsRaw);
        if (pm && pm[1]) rawPath = pm[1];
      }
      var relPath = normalizeWorkspaceRelPath(rawPath);
      if (relPath) {
        var opWord = isWrite ? "edit" : (isSearch ? "search" : "read");
        return {
          primary: {
            key: "file:" + relPath,
            surface: "file",
            tag: isWrite ? "EDIT" : "FILE",
            glyph: "▤",
            relPath: relPath,
            baseName: basePathToken(relPath) || relPath,
            label: truncateGraphLabel(basePathToken(relPath) || relPath, 18),
            fullName: relPath,
            fileOp: opWord,
            detail: opWord + " " + relPath
          },
          coupled: coupled
        };
      }
      var pat = pickToolArg(info, ["pattern", "Query", "Pattern", "glob"]);
      var searchLbl = tLower.indexOf("glob") >= 0 || tLower.indexOf("find") >= 0 ? "glob files" : (tLower.indexOf("ls") >= 0 || tLower.indexOf("list") >= 0 ? "list dir" : "grep search");
      return {
        primary: {
          key: "file:__" + searchLbl,
          surface: "file",
          tag: "FIND",
          glyph: "▤",
          label: searchLbl,
          fullName: searchLbl,
          detail: pat ? (searchLbl + ": " + truncateGraphLabel(pat, 72)) : searchLbl
        },
        coupled: coupled
      };
    }

    // 6. Check if an arbitrary tool call still contains an explicit external URL
    var extraUrls = extractNetworkTargetsFromText(inv.argsRaw);
    extraUrls.slice(0, 1).forEach(function (nt) {
      coupled.push({
        key: "net:" + nt.host,
        surface: "network",
        tag: nt.tag || "NET",
        glyph: "◎",
        label: truncateGraphLabel(nt.host, 18),
        fullName: nt.host,
        detail: nt.sample
      });
    });

    var fallbackName = tRaw || "tool";
    return {
      primary: {
        key: "tool:" + fallbackName.toLowerCase(),
        surface: "tool",
        tag: "TOOL",
        glyph: "⚙",
        label: truncateGraphLabel(fallbackName.replace(/_/g, " "), 18),
        fullName: fallbackName,
        detail: fallbackName + (inv.argsRaw ? (" · " + truncateGraphLabel(inv.argsRaw, 68)) : "")
      },
      coupled: coupled
    };
  }

  function buildToolGraphModel() {
    var invocations = [];
    var openByTool = Object.create(null);
    var recentCmdInv = [];

    for (var mIdx = 0; mIdx < frames.length; mIdx++) {
      var f = frames[mIdx];
      if (!f) continue;
      if (f.kind === "command") {
        var cNorm = trimStr(f.command || "").replace(/\s+/g, " ");
        var cStamp = (f._stamp && f._stamp.ok) ? f._stamp.sec : 0;
        var mergedCmd = null;
        for (var rci = recentCmdInv.length - 1; rci >= 0; rci--) {
          var cand = recentCmdInv[rci];
          if (cand.fromToolCall && cand.cmdNorm === cNorm && cNorm && Math.abs(cStamp - cand.sec) <= 8) {
            mergedCmd = cand.inv;
            break;
          }
        }
        if (mergedCmd) {
          mergedCmd.moments.push(mIdx);
          mergedCmd.primaryMoment = mIdx; // prefer visible command entry on stage jump
          if (!mergedCmd.command && f.command) mergedCmd.command = f.command;
          mergedCmd.durationMS = Math.max(mergedCmd.durationMS, Number(f.duration_ms) || 0);
          if (frameIsError(f)) mergedCmd.isError = true;
        } else {
          var cmdInv = {
            kind: "command",
            toolName: "shell",
            command: f.command || "",
            argsRaw: "",
            textRaw: "",
            resultRaw: "",
            durationMS: Number(f.duration_ms) || 0,
            isError: frameIsError(f),
            moments: [mIdx],
            primaryMoment: mIdx
          };
          invocations.push(cmdInv);
          recentCmdInv.push({inv: cmdInv, cmdNorm: cNorm, sec: cStamp, fromToolCall: false});
        }
        continue;
      }
      if (f.kind !== "telemetry") continue;
      var ek = f.event_kind || "";
      if (ek !== "tool_call" && ek !== "tool_result" && ek !== "subagent") continue;
      var tName = trimStr(f.tool_name || ((ek === "tool_call" || ek === "tool_result") ? f.text : "") || ek);
      var tKey = tName.toLowerCase();
      var stampSec = (f._stamp && f._stamp.ok) ? f._stamp.sec : 0;

      if (ek === "tool_call") {
        var matchedDaemonCmd = null;
        if (isShellToolName(tKey)) {
          var tcInfo = parseToolArgsInfo(f.args);
          var tcCmd = trimStr(pickToolArg(tcInfo, ["command", "CommandLine", "cmd", "script"])).replace(/\s+/g, " ");
          if (tcCmd) {
            for (var dci = recentCmdInv.length - 1; dci >= 0; dci--) {
              var dc = recentCmdInv[dci];
              if (!dc.fromToolCall && dc.cmdNorm === tcCmd && Math.abs(stampSec - dc.sec) <= 8) {
                matchedDaemonCmd = dc.inv;
                break;
              }
            }
          }
          if (matchedDaemonCmd) {
            matchedDaemonCmd.moments.push(mIdx);
            if (!matchedDaemonCmd.argsRaw && f.args) matchedDaemonCmd.argsRaw = f.args;
            if (frameIsError(f)) matchedDaemonCmd.isError = true;
            if (!openByTool[tKey]) openByTool[tKey] = [];
            openByTool[tKey].push(matchedDaemonCmd);
            continue;
          }
        }
        var tcInv = {
          kind: "tool_call",
          toolName: tName,
          command: "",
          argsRaw: f.args || "",
          textRaw: f.text || "",
          resultRaw: f.result || "",
          durationMS: Number(f.duration_ms) || 0,
          isError: frameIsError(f),
          moments: [mIdx],
          primaryMoment: mIdx
        };
        invocations.push(tcInv);
        if (!openByTool[tKey]) openByTool[tKey] = [];
        openByTool[tKey].push(tcInv);
        if (isShellToolName(tKey)) {
          var tcInfo2 = parseToolArgsInfo(f.args);
          var tcCmd2 = trimStr(pickToolArg(tcInfo2, ["command", "CommandLine", "cmd", "script"])).replace(/\s+/g, " ");
          if (tcCmd2) recentCmdInv.push({inv: tcInv, cmdNorm: tcCmd2, sec: stampSec, fromToolCall: true});
        }
      } else if (ek === "tool_result") {
        var q = openByTool[tKey];
        var paired = null;
        if (q && q.length) {
          var resArgs = trimStr(f.args || "");
          if (resArgs) {
            for (var qi = 0; qi < q.length; qi++) {
              if (trimStr(q[qi].argsRaw) === resArgs) {
                paired = q.splice(qi, 1)[0];
                break;
              }
            }
          }
          if (!paired) paired = q.shift();
        }
        if (paired) {
          paired.moments.push(mIdx);
          if (!paired.argsRaw && f.args) paired.argsRaw = f.args;
          if (!paired.resultRaw && (f.result || f.text)) paired.resultRaw = f.result || f.text;
          paired.durationMS = Math.max(paired.durationMS, Number(f.duration_ms) || 0);
          if (frameIsError(f)) paired.isError = true;
        } else {
          invocations.push({
            kind: "tool_result",
            toolName: tName,
            command: "",
            argsRaw: f.args || "",
            textRaw: f.text || "",
            resultRaw: f.result || "",
            durationMS: Number(f.duration_ms) || 0,
            isError: frameIsError(f),
            moments: [mIdx],
            primaryMoment: mIdx
          });
        }
      } else if (ek === "subagent") {
        invocations.push({
          kind: "subagent",
          toolName: tName || "subagent",
          command: "",
          argsRaw: f.args || "",
          textRaw: f.text || "",
          resultRaw: f.result || "",
          durationMS: Number(f.duration_ms) || 0,
          isError: frameIsError(f),
          moments: [mIdx],
          primaryMoment: mIdx
        });
      }
    }

    var nodesByKey = Object.create(null);
    var nodes = [];
    var edgesByKey = Object.create(null);
    var edges = [];
    var momentToKeys = Object.create(null);

    function upsertNode(spec) {
      var n = nodesByKey[spec.key];
      if (!n) {
        var surfMeta = TG_SURFACE_META[spec.surface] || TG_SURFACE_META.tool;
        n = {
          key: spec.key,
          surface: spec.surface,
          tag: spec.tag || surfMeta.tag,
          glyph: spec.glyph || surfMeta.glyph,
          color: surfMeta.color,
          label: spec.label,
          fullName: spec.fullName || spec.label,
          relPath: spec.relPath || "",
          baseName: spec.baseName || "",
          detail: spec.detail || spec.label,
          calls: 0,
          errCount: 0,
          durationMS: 0,
          hasEdit: false,
          moments: [],
          momentSet: Object.create(null),
          jumpMoments: [],
          jumpSet: Object.create(null),
          degree: 0,
          firstOrder: nodes.length
        };
        nodesByKey[spec.key] = n;
        nodes.push(n);
      }
      if (spec.fileOp === "edit") {
        n.hasEdit = true;
        n.tag = "EDIT";
      }
      if (spec.detail && spec.detail.length > n.detail.length) {
        n.detail = spec.detail;
      }
      return n;
    }

    function attachInvocationToNode(n, inv) {
      n.calls++;
      if (inv.isError) n.errCount++;
      n.durationMS += inv.durationMS || 0;
      if (!n.jumpSet[inv.primaryMoment]) {
        n.jumpSet[inv.primaryMoment] = true;
        n.jumpMoments.push(inv.primaryMoment);
      }
      for (var mi = 0; mi < inv.moments.length; mi++) {
        var m = inv.moments[mi];
        if (!n.momentSet[m]) {
          n.momentSet[m] = true;
          n.moments.push(m);
        }
        if (!momentToKeys[m]) momentToKeys[m] = [];
        if (momentToKeys[m].indexOf(n.key) < 0) momentToKeys[m].push(n.key);
      }
    }

    function addGraphEdge(fromKey, toKey, kind) {
      if (!fromKey || !toKey || fromKey === toKey) return;
      var a = fromKey < toKey ? fromKey : toKey;
      var b = fromKey < toKey ? toKey : fromKey;
      var ek = a + "->" + b;
      var e = edgesByKey[ek];
      if (!e) {
        e = {key: ek, from: fromKey, to: toKey, count: 0, coupled: false};
        edgesByKey[ek] = e;
        edges.push(e);
        if (nodesByKey[fromKey]) nodesByKey[fromKey].degree++;
        if (nodesByKey[toKey]) nodesByKey[toKey].degree++;
      }
      e.count++;
      if (kind === "coupled") e.coupled = true;
    }

    var prevPrimaryKey = "";
    var totalErrInvocations = 0;
    for (var ii = 0; ii < invocations.length; ii++) {
      var inv = invocations[ii];
      if (inv.isError) totalErrInvocations++;
      var classified = classifyInvocationTargets(inv);
      var pNode = upsertNode(classified.primary);
      attachInvocationToNode(pNode, inv);
      if (prevPrimaryKey && prevPrimaryKey !== pNode.key) {
        addGraphEdge(prevPrimaryKey, pNode.key, "seq");
      }
      prevPrimaryKey = pNode.key;
      for (var ci = 0; ci < classified.coupled.length; ci++) {
        var cNode = upsertNode(classified.coupled[ci]);
        attachInvocationToNode(cNode, inv);
        addGraphEdge(pNode.key, cNode.key, "coupled");
      }
    }

    // Disambiguate file nodes that share the same basename across different directories
    var baseCounts = Object.create(null);
    nodes.forEach(function (n) {
      if (n.surface === "file" && n.baseName) {
        baseCounts[n.baseName] = (baseCounts[n.baseName] || 0) + 1;
      }
    });
    nodes.forEach(function (n) {
      if (n.surface === "file" && n.baseName && baseCounts[n.baseName] > 1 && n.relPath) {
        var segs = n.relPath.split("/");
        if (segs.length >= 2) {
          n.label = truncateGraphLabel(segs[segs.length - 2] + "/" + segs[segs.length - 1], 18);
        }
      }
      n.moments.sort(function (a, b) { return a - b; });
      n.jumpMoments.sort(function (a, b) { return a - b; });
    });

    var surfaceCounts = Object.create(null);
    TG_SURFACE_ORDER.forEach(function (sk) { surfaceCounts[sk] = 0; });
    nodes.forEach(function (n) {
      surfaceCounts[n.surface] = (surfaceCounts[n.surface] || 0) + n.calls;
    });

    return {
      totalCalls: invocations.length,
      totalErrors: totalErrInvocations,
      nodes: nodes,
      nodesByKey: nodesByKey,
      edges: edges,
      surfaceCounts: surfaceCounts,
      momentToKeys: momentToKeys
    };
  }

  function rankGraphNodeImportance(a, b) {
    if ((b.errCount > 0 ? 1 : 0) !== (a.errCount > 0 ? 1 : 0)) {
      return (b.errCount > 0 ? 1 : 0) - (a.errCount > 0 ? 1 : 0);
    }
    if (b.calls !== a.calls) return b.calls - a.calls;
    var ra = (TG_SURFACE_META[a.surface] || TG_SURFACE_META.tool).rank;
    var rb = (TG_SURFACE_META[b.surface] || TG_SURFACE_META.tool).rank;
    if (ra !== rb) return ra - rb;
    return a.firstOrder - b.firstOrder;
  }

  function selectVisibleGraphNodes(model, surfFilter) {
    var pool = model.nodes.filter(function (n) {
      return surfFilter === "all" || n.surface === surfFilter;
    });
    pool.sort(rankGraphNodeImportance);
    var MAX_NODES = 14;
    if (pool.length <= MAX_NODES) return pool.slice();

    var chosen = [];
    var chosenMap = Object.create(null);
    function pick(n) {
      if (!n || chosenMap[n.key] || chosen.length >= MAX_NODES) return;
      chosenMap[n.key] = true;
      chosen.push(n);
    }

    // Always include selected node if in pool
    if (toolGraphSelectedKey && model.nodesByKey[toolGraphSelectedKey]) {
      var selN = model.nodesByKey[toolGraphSelectedKey];
      if (surfFilter === "all" || selN.surface === surfFilter) pick(selN);
    }

    if (surfFilter === "all") {
      // Balanced quota per surface so Shell & Network are never drowned out by many File reads
      var quotas = {shell: 4, network: 4, agent: 2, file: 3, tool: 2};
      TG_SURFACE_ORDER.forEach(function (sk) {
        var q = quotas[sk] || 2;
        var taken = 0;
        for (var i = 0; i < pool.length && taken < q; i++) {
          if (pool[i].surface === sk && !chosenMap[pool[i].key]) {
            pick(pool[i]);
            taken++;
          }
        }
      });
    }
    for (var j = 0; j < pool.length && chosen.length < MAX_NODES; j++) {
      pick(pool[j]);
    }
    return chosen;
  }

  function orderNodesAroundRing(list) {
    return list.slice().sort(function (a, b) {
      var ra = (TG_SURFACE_META[a.surface] || TG_SURFACE_META.tool).rank;
      var rb = (TG_SURFACE_META[b.surface] || TG_SURFACE_META.tool).rank;
      if (ra !== rb) return ra - rb;
      if (b.calls !== a.calls) return b.calls - a.calls;
      return a.firstOrder - b.firstOrder;
    });
  }

  function ensureMomentVisibleForJump(mIdx) {
    var f = frames[mIdx];
    if (!f) return;
    var changedTop = false;
    if (screenshotsOnly && f.kind !== "frame") {
      screenshotsOnly = false;
      if (typeof api === "object" && api) api.screenshotsOnly = false;
      changedTop = true;
    }
    if (interactionOnly && !momentHasInteraction(mIdx)) {
      interactionOnly = false;
      if (typeof api === "object" && api) api.interactionOnly = false;
      changedTop = true;
    }
    if (errorsOnly && !momentHasError(mIdx)) {
      errorsOnly = false;
      if (typeof api === "object" && api) api.errorsOnly = false;
      changedTop = true;
    }
    var ek = frameEventFilterKey(f);
    var eventBlocked = isEventFilterActiveOnStage() && !frameMatchesActiveEventFilter(f);
    if (eventBlocked && ek) {
      if (eventFilterMode === "exclude") {
        var nextEx = excludedEventFilters.filter(function (k) { return k !== ek; });
        applyEventFilterState(nextEx.length ? "exclude" : "all", nextEx, nextEx.length === 0);
        return;
      } else if (eventFilterMode === "include") {
        var nextIn = eventFilters.slice();
        if (nextIn.indexOf(ek) < 0) nextIn.push(ek);
        applyEventFilterState("include", nextIn, false);
        return;
      }
    }
    if (changedTop) {
      syncTopFiltersUI();
      updateModeSummary();
      renderEventFilters();
      refreshActiveModeViews();
    }
  }

  function jumpToGraphNode(node, stepDelta) {
    if (!node || !node.jumpMoments.length) return;
    pause();
    var jumps = node.jumpMoments;
    var curAt = jumps.indexOf(index);
    if (curAt < 0) {
      for (var ji = 0; ji < jumps.length; ji++) {
        if (node.momentSet[index] && jumps[ji] <= index) curAt = ji;
      }
    }
    var nextPos = 0;
    if (typeof stepDelta === "number" && stepDelta !== 0) {
      var basePos = curAt >= 0 ? curAt : (toolGraphStepCursor[node.key] || 0);
      nextPos = ((basePos + stepDelta) % jumps.length + jumps.length) % jumps.length;
    } else if (toolGraphSelectedKey === node.key && curAt >= 0) {
      nextPos = (curAt + 1) % jumps.length;
    } else if (curAt >= 0) {
      nextPos = curAt;
    } else {
      nextPos = 0;
    }
    toolGraphSelectedKey = node.key;
    toolGraphStepCursor[node.key] = nextPos;
    var targetMoment = jumps[nextPos];
    ensureMomentVisibleForJump(targetMoment);
    show(targetMoment);
    syncToolGraphCurrent();
  }

  function renderToolGraphDetail() {
    if (!toolGraphDetailEl || !toolGraphModel) return;
    var activeKeys = toolGraphModel.momentToKeys[index] || [];
    var focusKey = toolGraphHoverKey || toolGraphSelectedKey || (activeKeys.length ? activeKeys[0] : "");
    var node = focusKey ? toolGraphModel.nodesByKey[focusKey] : null;
    if (!node) {
      var fallbackPool = toolGraphModel.nodes.filter(function (n) {
        return toolGraphFilter === "all" || n.surface === toolGraphFilter;
      });
      fallbackPool.sort(rankGraphNodeImportance);
      node = fallbackPool[0] || null;
    }
    if (!node) {
      toolGraphDetailEl.hidden = true;
      toolGraphDetailEl.textContent = "";
      return;
    }
    toolGraphDetailEl.hidden = false;
    toolGraphDetailEl.style.setProperty("--tg-color", node.color);
    toolGraphDetailEl.textContent = "";

    var top = document.createElement("div");
    top.className = "tg-detail-top";
    var titleWrap = document.createElement("div");
    titleWrap.className = "tg-detail-title";
    var tag = document.createElement("span");
    tag.className = "tg-surf-tag";
    tag.style.setProperty("--tg-color", node.color);
    tag.textContent = node.tag;
    var nameEl = document.createElement("span");
    nameEl.className = "tg-detail-name";
    nameEl.textContent = node.fullName;
    nameEl.title = node.fullName;
    titleWrap.appendChild(tag);
    titleWrap.appendChild(nameEl);
    top.appendChild(titleWrap);

    var jumps = node.jumpMoments;
    if (jumps.length > 0) {
      var stepper = document.createElement("div");
      stepper.className = "tg-stepper";
      var activeJumpIdx = jumps.indexOf(index);
      if (activeJumpIdx < 0 && node.momentSet[index]) {
        for (var k = 0; k < jumps.length; k++) {
          if (jumps[k] <= index) activeJumpIdx = k;
        }
      }
      var posLabel = document.createElement("span");
      posLabel.className = "tg-stepper-pos";
      posLabel.textContent = activeJumpIdx >= 0 ? ((activeJumpIdx + 1) + "/" + jumps.length) : (jumps.length === 1 ? "Jump" : (jumps.length + "×"));
      if (jumps.length > 1) {
        var prevB = document.createElement("button");
        prevB.type = "button";
        prevB.className = "tg-step-btn";
        prevB.setAttribute("aria-label", "Previous occurrence of " + node.label);
        prevB.textContent = "‹";
        prevB.addEventListener("click", function () { jumpToGraphNode(node, -1); });
        var nextB = document.createElement("button");
        nextB.type = "button";
        nextB.className = "tg-step-btn";
        nextB.setAttribute("aria-label", "Next occurrence of " + node.label);
        nextB.textContent = "›";
        nextB.addEventListener("click", function () { jumpToGraphNode(node, 1); });
        stepper.appendChild(prevB);
        stepper.appendChild(posLabel);
        stepper.appendChild(nextB);
      } else {
        var goB = document.createElement("button");
        goB.type = "button";
        goB.className = "tg-step-btn";
        goB.style.width = "auto";
        goB.style.padding = "0 6px";
        goB.setAttribute("aria-label", "Jump to " + node.label);
        goB.textContent = "Go →";
        goB.addEventListener("click", function () { jumpToGraphNode(node, 0); });
        stepper.appendChild(goB);
      }
      top.appendChild(stepper);
    }
    toolGraphDetailEl.appendChild(top);

    if (node.detail && node.detail !== node.fullName) {
      var sub = document.createElement("div");
      sub.className = "tg-detail-sub";
      sub.textContent = node.detail;
      sub.title = node.detail;
      toolGraphDetailEl.appendChild(sub);
    }

    var metaLine = document.createElement("div");
    metaLine.className = "tg-detail-meta";
    var callsSpan = document.createElement("span");
    callsSpan.textContent = node.calls === 1 ? "1 call" : (node.calls + " calls");
    metaLine.appendChild(callsSpan);
    if (node.durationMS > 0) {
      var durSpan = document.createElement("span");
      durSpan.textContent = "· " + formatStepDuration(node.durationMS, false);
      metaLine.appendChild(durSpan);
    }
    if (node.errCount > 0) {
      var errSpan = document.createElement("span");
      errSpan.className = "tg-detail-err";
      errSpan.textContent = "· " + (node.errCount === 1 ? "1 error" : (node.errCount + " errors"));
      metaLine.appendChild(errSpan);
    }
    toolGraphDetailEl.appendChild(metaLine);
  }

  function appendToolGraphNodeIcon(ns, parentG, node, px, py) {
    var iconG = document.createElementNS(ns, "g");
    iconG.setAttribute("transform", "translate(" + px + "," + py + ")");
    iconG.setAttribute("pointer-events", "none");
    var col = "var(--tg-color, #e5e7eb)";
    if (node.surface === "shell") {
      var shP = document.createElementNS(ns, "path");
      shP.setAttribute("d", "M-4,-2.7 L-1,0 L-4,2.7 M0.5,2.7 L4.2,2.7");
      shP.setAttribute("fill", "none");
      shP.setAttribute("stroke", col);
      shP.setAttribute("stroke-width", "1.5");
      shP.setAttribute("stroke-linecap", "round");
      shP.setAttribute("stroke-linejoin", "round");
      iconG.appendChild(shP);
    } else if (node.surface === "network" && node.tag === "MCP") {
      var hexP = document.createElementNS(ns, "path");
      hexP.setAttribute("d", "M0,-4.4 L3.8,-2.2 L3.8,2.2 L0,4.4 L-3.8,2.2 L-3.8,-2.2 Z");
      hexP.setAttribute("fill", "none");
      hexP.setAttribute("stroke", col);
      hexP.setAttribute("stroke-width", "1.35");
      hexP.setAttribute("stroke-linejoin", "round");
      var hexDot = document.createElementNS(ns, "circle");
      hexDot.setAttribute("cx", "0");
      hexDot.setAttribute("cy", "0");
      hexDot.setAttribute("r", "1.3");
      hexDot.setAttribute("fill", col);
      iconG.appendChild(hexP);
      iconG.appendChild(hexDot);
    } else if (node.surface === "network") {
      var glC = document.createElementNS(ns, "circle");
      glC.setAttribute("cx", "0");
      glC.setAttribute("cy", "0");
      glC.setAttribute("r", "4.3");
      glC.setAttribute("fill", "none");
      glC.setAttribute("stroke", col);
      glC.setAttribute("stroke-width", "1.3");
      var glE = document.createElementNS(ns, "ellipse");
      glE.setAttribute("cx", "0");
      glE.setAttribute("cy", "0");
      glE.setAttribute("rx", "1.9");
      glE.setAttribute("ry", "4.3");
      glE.setAttribute("fill", "none");
      glE.setAttribute("stroke", col);
      glE.setAttribute("stroke-width", "1.05");
      var glL = document.createElementNS(ns, "line");
      glL.setAttribute("x1", "-4.1");
      glL.setAttribute("y1", "0");
      glL.setAttribute("x2", "4.1");
      glL.setAttribute("y2", "0");
      glL.setAttribute("stroke", col);
      glL.setAttribute("stroke-width", "1.05");
      iconG.appendChild(glC);
      iconG.appendChild(glE);
      iconG.appendChild(glL);
    } else if (node.surface === "file") {
      var docP = document.createElementNS(ns, "path");
      docP.setAttribute("d", "M-3.1,-4.3 L1.1,-4.3 L3.3,-2.1 L3.3,4.3 L-3.1,4.3 Z");
      docP.setAttribute("fill", "none");
      docP.setAttribute("stroke", col);
      docP.setAttribute("stroke-width", "1.35");
      docP.setAttribute("stroke-linejoin", "round");
      var foldP = document.createElementNS(ns, "path");
      foldP.setAttribute("d", "M0.9,-4.2 L0.9,-1.9 L3.2,-1.9");
      foldP.setAttribute("fill", "none");
      foldP.setAttribute("stroke", col);
      foldP.setAttribute("stroke-width", "1.15");
      foldP.setAttribute("stroke-linejoin", "round");
      iconG.appendChild(docP);
      iconG.appendChild(foldP);
    } else if (node.surface === "agent") {
      var agL = document.createElementNS(ns, "path");
      agL.setAttribute("d", "M-1.7,0 L1.8,-2.5 M-1.7,0 L1.8,2.5");
      agL.setAttribute("fill", "none");
      agL.setAttribute("stroke", col);
      agL.setAttribute("stroke-width", "1.3");
      agL.setAttribute("stroke-linecap", "round");
      iconG.appendChild(agL);
      [[-3.1, 0], [3.1, -2.7], [3.1, 2.7]].forEach(function (pt) {
        var d = document.createElementNS(ns, "circle");
        d.setAttribute("cx", String(pt[0]));
        d.setAttribute("cy", String(pt[1]));
        d.setAttribute("r", "1.45");
        d.setAttribute("fill", col);
        iconG.appendChild(d);
      });
    } else {
      var tlP = document.createElementNS(ns, "path");
      tlP.setAttribute("d", "M0,-4.2 L4.2,0 L0,4.2 L-4.2,0 Z");
      tlP.setAttribute("fill", "none");
      tlP.setAttribute("stroke", col);
      tlP.setAttribute("stroke-width", "1.35");
      tlP.setAttribute("stroke-linejoin", "round");
      iconG.appendChild(tlP);
    }
    parentG.appendChild(iconG);
  }

  function syncToolGraphCurrent() {
    if (!toolGraphModel || !toolGraphSecEl || toolGraphSecEl.hidden) return;
    var curKeys = toolGraphModel.momentToKeys[index] || [];
    var curSet = Object.create(null);
    for (var i = 0; i < curKeys.length; i++) curSet[curKeys[i]] = true;

    var hoverKey = toolGraphHoverKey || "";
    var focusKey = hoverKey || toolGraphSelectedKey || "";
    var neighborSet = Object.create(null);
    if (hoverKey) {
      neighborSet[hoverKey] = true;
      toolGraphDom.arcs.forEach(function (arcObj) {
        if (arcObj.from === hoverKey) neighborSet[arcObj.to] = true;
        else if (arcObj.to === hoverKey) neighborSet[arcObj.from] = true;
      });
    }

    Object.keys(toolGraphDom.nodesByKey).forEach(function (k) {
      var g = toolGraphDom.nodesByKey[k];
      var n = toolGraphModel.nodesByKey[k];
      if (!g || !n) return;
      var isCur = !!curSet[k];
      var isSel = k === toolGraphSelectedKey;
      var isSearch = activeTerms.length > 0 && textMatchesTerms(n.fullName + "\n" + n.detail, activeTerms);
      var isDim = !!(hoverKey && !neighborSet[k] && !isCur);
      g.classList.toggle("is-current", isCur);
      g.classList.toggle("is-selected", isSel);
      g.classList.toggle("is-search", isSearch);
      g.classList.toggle("is-dim", isDim);
    });

    Object.keys(toolGraphDom.spokesByKey).forEach(function (k) {
      var sp = toolGraphDom.spokesByKey[k];
      if (!sp) return;
      var isCur = !!curSet[k];
      var isHot = k === focusKey || k === toolGraphSelectedKey;
      var isDim = !!(hoverKey && !neighborSet[k] && !isCur);
      sp.classList.toggle("is-current", isCur);
      sp.classList.toggle("is-hot", isHot);
      sp.classList.toggle("is-dim", isDim);
    });

    toolGraphDom.arcs.forEach(function (arcObj) {
      var touchesFocus = focusKey ? (arcObj.from === focusKey || arcObj.to === focusKey) : (curSet[arcObj.from] || curSet[arcObj.to]);
      var dimArc = !!(hoverKey && !(arcObj.from === hoverKey || arcObj.to === hoverKey));
      arcObj.el.classList.toggle("is-hot", touchesFocus);
      arcObj.el.classList.toggle("is-dim", dimArc);
    });

    Object.keys(toolGraphDom.rowsByKey).forEach(function (k) {
      var rowBtn = toolGraphDom.rowsByKey[k];
      if (!rowBtn) return;
      rowBtn.classList.toggle("is-current", !!curSet[k]);
      rowBtn.classList.toggle("is-selected", k === toolGraphSelectedKey);
    });

    renderToolGraphDetail();
  }

  function renderToolGraph(opts) {
    if (!toolGraphSecEl || !toolGraphHostEl) return;
    var model = buildToolGraphModel();
    toolGraphModel = model;

    if (model.totalCalls === 0) {
      toolGraphSecEl.hidden = true;
      toolGraphRenderedSig = "empty";
      syncAsideStretch();
      return;
    }

    if (toolGraphFilter !== "all" && !(model.surfaceCounts[toolGraphFilter] > 0)) {
      toolGraphFilter = "all";
    }
    if (toolGraphSelectedKey && !model.nodesByKey[toolGraphSelectedKey]) {
      toolGraphSelectedKey = "";
    }

    var sigParts = [
      toolGraphFilter,
      doc.finalized ? "fin" : "live",
      model.totalCalls,
      model.totalErrors
    ];
    model.nodes.forEach(function (n) {
      sigParts.push(n.key + ":" + n.calls + ":" + n.errCount + ":" + n.durationMS);
    });
    var nextSig = sigParts.join("|");
    toolGraphSecEl.hidden = false;

    if (!(opts && opts.force) && nextSig === toolGraphRenderedSig) {
      syncToolGraphCurrent();
      syncAsideStretch();
      return;
    }
    toolGraphRenderedSig = nextSig;

    if (toolGraphCountEl) {
      toolGraphCountEl.textContent = model.totalCalls === 1 ? "1 call" : (model.totalCalls + " calls");
    }
    if (toolGraphErrEl) {
      toolGraphErrEl.hidden = model.totalErrors === 0;
      toolGraphErrEl.textContent = model.totalErrors === 1 ? "1 err" : (model.totalErrors + " errs");
    }

    // 1. Surface filter pills
    if (toolGraphFiltersEl) {
      toolGraphFiltersEl.textContent = "";
      var activeSurfaces = TG_SURFACE_ORDER.filter(function (sk) { return model.surfaceCounts[sk] > 0; });
      if (activeSurfaces.length >= 2) {
        toolGraphFiltersEl.hidden = false;
        var allBtn = document.createElement("button");
        allBtn.type = "button";
        allBtn.className = "tg-pill" + (toolGraphFilter === "all" ? " is-on" : "");
        allBtn.setAttribute("data-tg-filter", "all");
        allBtn.setAttribute("aria-pressed", toolGraphFilter === "all" ? "true" : "false");
        allBtn.textContent = "All " + model.totalCalls;
        allBtn.addEventListener("click", function () {
          toolGraphFilter = "all";
          renderToolGraph({force: true});
        });
        toolGraphFiltersEl.appendChild(allBtn);

        activeSurfaces.forEach(function (sk) {
          var sm = TG_SURFACE_META[sk];
          var isOn = toolGraphFilter === sk;
          var pBtn = document.createElement("button");
          pBtn.type = "button";
          pBtn.className = "tg-pill" + (isOn ? " is-on" : "");
          pBtn.setAttribute("data-tg-filter", sk);
          pBtn.setAttribute("aria-pressed", isOn ? "true" : "false");
          var dot = document.createElement("span");
          dot.className = "tg-pill-dot";
          dot.style.background = sm.color;
          var txt = document.createElement("span");
          txt.textContent = sm.label + " " + model.surfaceCounts[sk];
          pBtn.appendChild(dot);
          pBtn.appendChild(txt);
          pBtn.addEventListener("click", function () {
            toolGraphFilter = (toolGraphFilter === sk) ? "all" : sk;
            renderToolGraph({force: true});
          });
          toolGraphFiltersEl.appendChild(pBtn);
        });
      } else {
        toolGraphFiltersEl.hidden = true;
      }
    }

    // 2. Concentric Hub / Shell + Network SVG
    var visibleNodes = selectVisibleGraphNodes(model, toolGraphFilter);
    var visibleSet = Object.create(null);
    visibleNodes.forEach(function (n) { visibleSet[n.key] = true; });

    var dualShell = visibleNodes.length >= 8;
    var W = 320;
    var H = dualShell ? 344 : 308;
    var cx = W / 2;
    var cy = Math.round(H / 2);

    var posByKey = Object.create(null);
    if (visibleNodes.length === 1) {
      var single = visibleNodes[0];
      posByKey[single.key] = {x: Math.round(cx + 84 * Math.cos(-Math.PI / 4)), y: Math.round(cy + 84 * Math.sin(-Math.PI / 4)), shell: 1};
    } else if (!dualShell) {
      var ring1 = orderNodesAroundRing(visibleNodes);
      var rx1 = 100;
      var ry1 = 104;
      for (var r1i = 0; r1i < ring1.length; r1i++) {
        var ang1 = -Math.PI / 2 + (2 * Math.PI * r1i) / ring1.length;
        posByKey[ring1[r1i].key] = {
          x: Math.round(cx + rx1 * Math.cos(ang1)),
          y: Math.round(cy + ry1 * Math.sin(ang1)),
          shell: 1
        };
      }
    } else {
      var innerN = visibleNodes.length >= 11 ? 5 : 4;
      var byHubScore = visibleNodes.slice().sort(function (a, b) {
        var sa = a.calls * 2 + a.degree;
        var sb = b.calls * 2 + b.degree;
        if (sb !== sa) return sb - sa;
        return rankGraphNodeImportance(a, b);
      });
      var innerList = orderNodesAroundRing(byHubScore.slice(0, innerN));
      var outerList = orderNodesAroundRing(byHubScore.slice(innerN));
      var irx = 64, iry = 66;
      var orx = 114, ory = 120;
      for (var ii = 0; ii < innerList.length; ii++) {
        var iAng = -Math.PI / 2 + (2 * Math.PI * ii) / innerList.length;
        posByKey[innerList[ii].key] = {
          x: Math.round(cx + irx * Math.cos(iAng)),
          y: Math.round(cy + iry * Math.sin(iAng)),
          shell: 1
        };
      }
      var outerOffset = -Math.PI / 2 + Math.PI / Math.max(1, outerList.length);
      for (var oi = 0; oi < outerList.length; oi++) {
        var oAng = outerOffset + (2 * Math.PI * oi) / outerList.length;
        posByKey[outerList[oi].key] = {
          x: Math.round(cx + orx * Math.cos(oAng)),
          y: Math.round(cy + ory * Math.sin(oAng)),
          shell: 2
        };
      }
    }

    toolGraphDom = {
      nodesByKey: Object.create(null),
      spokesByKey: Object.create(null),
      arcs: [],
      rowsByKey: Object.create(null)
    };
    toolGraphHostEl.textContent = "";

    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "tg-svg");
    svg.setAttribute("viewBox", "0 0 " + W + " " + H);
    svg.setAttribute("role", "group");
    svg.setAttribute("aria-label", "Concentric network and shell tool graph");

    // Guide axes & concentric shell rings
    var axisH = document.createElementNS(ns, "line");
    axisH.setAttribute("class", "tg-axis");
    axisH.setAttribute("x1", "22");
    axisH.setAttribute("y1", String(cy));
    axisH.setAttribute("x2", String(W - 22));
    axisH.setAttribute("y2", String(cy));
    svg.appendChild(axisH);

    var axisV = document.createElementNS(ns, "line");
    axisV.setAttribute("class", "tg-axis");
    axisV.setAttribute("x1", String(cx));
    axisV.setAttribute("y1", "18");
    axisV.setAttribute("x2", String(cx));
    axisV.setAttribute("y2", String(H - 18));
    svg.appendChild(axisV);

    if (dualShell) {
      var rInnerEl = document.createElementNS(ns, "ellipse");
      rInnerEl.setAttribute("class", "tg-ring is-inner");
      rInnerEl.setAttribute("cx", String(cx));
      rInnerEl.setAttribute("cy", String(cy));
      rInnerEl.setAttribute("rx", "64");
      rInnerEl.setAttribute("ry", "66");
      svg.appendChild(rInnerEl);

      var rOuterEl = document.createElementNS(ns, "ellipse");
      rOuterEl.setAttribute("class", "tg-ring");
      rOuterEl.setAttribute("cx", String(cx));
      rOuterEl.setAttribute("cy", String(cy));
      rOuterEl.setAttribute("rx", "114");
      rOuterEl.setAttribute("ry", "120");
      svg.appendChild(rOuterEl);
    } else {
      var rGuideInner = document.createElementNS(ns, "circle");
      rGuideInner.setAttribute("class", "tg-ring is-inner");
      rGuideInner.setAttribute("cx", String(cx));
      rGuideInner.setAttribute("cy", String(cy));
      rGuideInner.setAttribute("r", "48");
      svg.appendChild(rGuideInner);

      var rMainEl = document.createElementNS(ns, "ellipse");
      rMainEl.setAttribute("class", "tg-ring");
      rMainEl.setAttribute("cx", String(cx));
      rMainEl.setAttribute("cy", String(cy));
      rMainEl.setAttribute("rx", visibleNodes.length === 1 ? "84" : "100");
      rMainEl.setAttribute("ry", visibleNodes.length === 1 ? "84" : "104");
      svg.appendChild(rMainEl);
    }

    // Radial spokes (Hub -> Node)
    var spokeLayer = document.createElementNS(ns, "g");
    visibleNodes.forEach(function (n) {
      var p = posByKey[n.key];
      if (!p) return;
      var sp = document.createElementNS(ns, "line");
      sp.setAttribute("class", "tg-spoke");
      sp.style.setProperty("--tg-color", n.color);
      sp.setAttribute("x1", String(cx));
      sp.setAttribute("y1", String(cy));
      sp.setAttribute("x2", String(p.x));
      sp.setAttribute("y2", String(p.y));
      sp.setAttribute("stroke-width", (1.05 + Math.min(1.4, Math.log(n.calls + 1) * 0.5)).toFixed(2));
      spokeLayer.appendChild(sp);
      toolGraphDom.spokesByKey[n.key] = sp;
    });
    svg.appendChild(spokeLayer);

    // Network & sequential transition arcs between visible nodes
    var arcLayer = document.createElementNS(ns, "g");
    var visEdges = model.edges.filter(function (e) {
      return visibleSet[e.from] && visibleSet[e.to];
    }).sort(function (a, b) {
      if (a.coupled !== b.coupled) return a.coupled ? -1 : 1;
      return b.count - a.count;
    }).slice(0, 20);

    visEdges.forEach(function (e) {
      var p1 = posByKey[e.from];
      var p2 = posByKey[e.to];
      if (!p1 || !p2) return;
      var mx = (p1.x + p2.x) / 2;
      var my = (p1.y + p2.y) / 2;
      var pull = e.coupled ? 0.22 : 0.34;
      var qx = Math.round(mx + (cx - mx) * pull);
      var qy = Math.round(my + (cy - my) * pull);
      var pathEl = document.createElementNS(ns, "path");
      var srcNode = model.nodesByKey[e.to] || model.nodesByKey[e.from];
      pathEl.setAttribute("class", "tg-arc" + (e.coupled ? " is-coupled" : ""));
      if (srcNode) pathEl.style.setProperty("--tg-color", srcNode.color);
      pathEl.setAttribute("d", "M " + p1.x + " " + p1.y + " Q " + qx + " " + qy + " " + p2.x + " " + p2.y);
      pathEl.setAttribute("stroke-width", (1.1 + Math.min(1.5, Math.log(e.count + 1) * 0.55)).toFixed(2));
      arcLayer.appendChild(pathEl);
      toolGraphDom.arcs.push({el: pathEl, from: e.from, to: e.to, coupled: e.coupled});
    });
    svg.appendChild(arcLayer);

    // Center Step / Run Hub
    var hubG = document.createElementNS(ns, "g");
    hubG.setAttribute("class", "tg-hub" + (!doc.finalized ? " is-live" : ""));
    hubG.setAttribute("tabindex", "0");
    hubG.setAttribute("role", "button");
    hubG.setAttribute("aria-label", "Step hub: " + model.totalCalls + " tool calls — click to clear selection");
    var hubHalo = document.createElementNS(ns, "circle");
    hubHalo.setAttribute("class", "tg-hub-halo");
    hubHalo.setAttribute("cx", String(cx));
    hubHalo.setAttribute("cy", String(cy));
    hubHalo.setAttribute("r", "26");
    var hubCore = document.createElementNS(ns, "circle");
    hubCore.setAttribute("class", "tg-hub-core");
    hubCore.setAttribute("cx", String(cx));
    hubCore.setAttribute("cy", String(cy));
    hubCore.setAttribute("r", "20");
    var hubTopTxt = document.createElementNS(ns, "text");
    hubTopTxt.setAttribute("class", "tg-hub-kicker");
    hubTopTxt.setAttribute("x", String(cx));
    hubTopTxt.setAttribute("y", String(cy - 3));
    hubTopTxt.textContent = !doc.finalized ? "LIVE" : "STEP";
    var hubSubTxt = document.createElementNS(ns, "text");
    hubSubTxt.setAttribute("class", "tg-hub-sub");
    hubSubTxt.setAttribute("x", String(cx));
    hubSubTxt.setAttribute("y", String(cy + 8));
    hubSubTxt.textContent = String(model.totalCalls);
    hubG.appendChild(hubHalo);
    hubG.appendChild(hubCore);
    hubG.appendChild(hubTopTxt);
    hubG.appendChild(hubSubTxt);
    hubG.addEventListener("click", function () {
      toolGraphSelectedKey = "";
      syncToolGraphCurrent();
    });
    hubG.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter" || ev.key === " ") {
        ev.preventDefault();
        toolGraphSelectedKey = "";
        syncToolGraphCurrent();
      }
    });
    svg.appendChild(hubG);

    // Target Nodes on Shells
    var nodesLayer = document.createElementNS(ns, "g");
    visibleNodes.forEach(function (n) {
      var p = posByKey[n.key];
      if (!p) return;
      var rad = Math.round(11 + Math.min(4.5, Math.log(n.calls + 1) * 1.9));
      var g = document.createElementNS(ns, "g");
      g.setAttribute("class", "tg-node" + (n.errCount > 0 ? " is-err" : ""));
      g.setAttribute("data-tg-key", n.key);
      g.setAttribute("data-tg-surface", n.surface);
      g.setAttribute("tabindex", "0");
      g.setAttribute("role", "button");
      g.setAttribute("aria-label", n.tag + " " + n.fullName + " (" + n.calls + (n.calls === 1 ? " call" : " calls") + ")");
      g.style.setProperty("--tg-color", n.color);

      var titleEl = document.createElementNS(ns, "title");
      titleEl.textContent = n.tag + " · " + n.fullName + " (" + n.calls + (n.calls === 1 ? " call" : " calls") + (n.errCount > 0 ? ", " + n.errCount + " err" : "") + ")\n" + n.detail;
      g.appendChild(titleEl);

      var halo = document.createElementNS(ns, "circle");
      halo.setAttribute("class", "tg-node-halo");
      halo.setAttribute("cx", String(p.x));
      halo.setAttribute("cy", String(p.y));
      halo.setAttribute("r", String(rad + 4.5));
      g.appendChild(halo);

      var circ = document.createElementNS(ns, "circle");
      circ.setAttribute("class", "tg-node-circle");
      circ.setAttribute("cx", String(p.x));
      circ.setAttribute("cy", String(p.y));
      circ.setAttribute("r", String(rad));
      g.appendChild(circ);

      appendToolGraphNodeIcon(ns, g, n, p.x, p.y);

      var placeAbove = p.y < cy - 22;
      if (n.calls > 1 || n.errCount > 0) {
        var bStr = n.errCount > 0 && n.calls === 1 ? "!" : ("×" + (n.calls > 99 ? "99+" : n.calls));
        var bw = Math.max(14, bStr.length * 4.8 + 6);
        var bx = p.x + rad * 0.78;
        var by = placeAbove ? (p.y + rad * 0.62) : (p.y - rad * 0.76);
        var bRect = document.createElementNS(ns, "rect");
        bRect.setAttribute("class", "tg-badge-bg" + (n.errCount > 0 ? " is-err" : ""));
        bRect.setAttribute("x", (bx - bw / 2).toFixed(1));
        bRect.setAttribute("y", (by - 5.5).toFixed(1));
        bRect.setAttribute("width", bw.toFixed(1));
        bRect.setAttribute("height", "11");
        bRect.setAttribute("rx", "5.5");
        var bTxt = document.createElementNS(ns, "text");
        bTxt.setAttribute("class", "tg-badge-txt");
        bTxt.setAttribute("x", bx.toFixed(1));
        bTxt.setAttribute("y", by.toFixed(1));
        bTxt.textContent = bStr;
        g.appendChild(bRect);
        g.appendChild(bTxt);
      }

      var dispLbl = truncateGraphLabel(n.label, dualShell ? 14 : 16);
      var lw = Math.max(26, dispLbl.length * 5.0 + 10);
      var ly = placeAbove ? (p.y - rad - 9.5) : (p.y + rad + 10);
      var lx = Math.max(lw / 2 + 3, Math.min(W - lw / 2 - 3, p.x));

      var lBg = document.createElementNS(ns, "rect");
      lBg.setAttribute("class", "tg-label-bg");
      lBg.setAttribute("x", (lx - lw / 2).toFixed(1));
      lBg.setAttribute("y", (ly - 6.5).toFixed(1));
      lBg.setAttribute("width", lw.toFixed(1));
      lBg.setAttribute("height", "13");
      lBg.setAttribute("rx", "4");

      var lTxt = document.createElementNS(ns, "text");
      lTxt.setAttribute("class", "tg-label");
      lTxt.setAttribute("x", lx.toFixed(1));
      lTxt.setAttribute("y", ly.toFixed(1));
      lTxt.textContent = dispLbl;

      g.appendChild(lBg);
      g.appendChild(lTxt);

      g.addEventListener("mouseenter", function () {
        toolGraphHoverKey = n.key;
        syncToolGraphCurrent();
      });
      g.addEventListener("mouseleave", function () {
        if (toolGraphHoverKey === n.key) {
          toolGraphHoverKey = "";
          syncToolGraphCurrent();
        }
      });
      g.addEventListener("click", function () {
        jumpToGraphNode(n, 0);
      });
      g.addEventListener("keydown", function (ev) {
        if (ev.key === "Enter" || ev.key === " ") {
          ev.preventDefault();
          jumpToGraphNode(n, 0);
        }
      });

      nodesLayer.appendChild(g);
      toolGraphDom.nodesByKey[n.key] = g;
    });
    svg.appendChild(nodesLayer);
    toolGraphHostEl.appendChild(svg);

    // 3. Ranked Surface Target List (fills vertical space below SVG)
    if (toolGraphListEl) {
      toolGraphListEl.textContent = "";
      var listItems = model.nodes.filter(function (n) {
        return toolGraphFilter === "all" || n.surface === toolGraphFilter;
      });
      listItems.sort(rankGraphNodeImportance);
      listItems.forEach(function (n) {
        var li = document.createElement("li");
        var btn = document.createElement("button");
        btn.type = "button";
        btn.className = "tg-row-btn";
        btn.setAttribute("data-tg-row", n.key);
        btn.title = n.detail;

        var left = document.createElement("span");
        left.className = "tg-row-left";
        var sTag = document.createElement("span");
        sTag.className = "tg-surf-tag";
        sTag.style.setProperty("--tg-color", n.color);
        sTag.textContent = n.tag;
        var rLbl = document.createElement("span");
        rLbl.className = "tg-row-label";
        rLbl.textContent = n.fullName;
        left.appendChild(sTag);
        left.appendChild(rLbl);

        var right = document.createElement("span");
        right.className = "tg-row-right";
        if (n.errCount > 0) {
          var eDot = document.createElement("span");
          eDot.className = "tg-row-err";
          eDot.title = n.errCount + (n.errCount === 1 ? " error" : " errors");
          right.appendChild(eDot);
        }
        if (n.durationMS >= 1000) {
          var dTxt = document.createElement("span");
          dTxt.textContent = formatStepDuration(n.durationMS, false);
          right.appendChild(dTxt);
        }
        var cTxt = document.createElement("span");
        cTxt.textContent = "×" + n.calls;
        right.appendChild(cTxt);

        btn.appendChild(left);
        btn.appendChild(right);
        btn.addEventListener("mouseenter", function () {
          toolGraphHoverKey = n.key;
          syncToolGraphCurrent();
        });
        btn.addEventListener("mouseleave", function () {
          if (toolGraphHoverKey === n.key) {
            toolGraphHoverKey = "";
            syncToolGraphCurrent();
          }
        });
        btn.addEventListener("click", function () {
          jumpToGraphNode(n, 0);
        });
        li.appendChild(btn);
        toolGraphListEl.appendChild(li);
        toolGraphDom.rowsByKey[n.key] = btn;
      });
    }

    syncToolGraphCurrent();
    syncAsideStretch();
  }
  function nextAllowedIndex(from, dir) {
    var step = dir >= 0 ? 1 : -1;
    for (var k = from + step; k >= 0 && k < frames.length; k += step) {
      if (momentMatchesPlayerFilter(k)) return k;
    }
    return -1;
  }
  function stepAhead() {
    if (multi) {
      var plan = routeIndexes();
      var at = plan.route.indexOf(index);
      if (at >= 0) {
        if (plan.stop === at) return {fork: true, at: index};
        for (var r = at + 1; r < plan.route.length; r++) {
          var ri = plan.route[r];
          if (momentMatchesPlayerFilter(ri)) return {i: ri};
          if (plan.stop === r) return {fork: true, at: ri};
        }
        return {end: true};
      }
    }
    var ni = nextAllowedIndex(index, 1);
    if (ni < 0) return {end: true};
    return {i: ni};
  }
  function tick() {
    timer = null;
    if (!playing) return;
    var step = stepAhead();
    if (step.fork) { showForks(step.at != null ? step.at : index); return; }
    if (step.end) { pause(); return; }
    var targetFrame = frames[step.i];
    if (!frameReady(step.i) && targetFrame) {
      var waitTok = ++playTickToken;
      kickPreload(step.i);
      ensureDecodedFrame(targetFrame).then(function () {
        if (!playing || waitTok !== playTickToken) return;
        var nextStep = stepAhead();
        if (nextStep.fork) { showForks(nextStep.at != null ? nextStep.at : index); return; }
        if (nextStep.end) { pause(); return; }
        if (!frameReady(nextStep.i)) {
          tick();
          return;
        }
        show(nextStep.i);
        if (playing) {
          timer = setTimeout(tick, gap(index) / speed());
        }
      });
      return;
    }
    ++playTickToken;
    show(step.i);
    if (playing) {
      timer = setTimeout(tick, gap(index) / speed());
    }
  }
  function play() {
    if (playing || !frames.length || playBtn.disabled || isLiveTail()) return;
    var startAt = playStartIndex();
    if (startAt < 0) return;
    if (!bufferReady(startAt)) { kickPreload(startAt); refreshPlay(); return; }
    var onDisallowed = !momentMatchesPlayerFilter(index);
    var hasMore = stepAhead();
    if (multi && !onDisallowed && hasMore.fork) {
      showForks(hasMore.at != null ? hasMore.at : index);
      return;
    }
    if (startAt !== index) {
      show(startAt);
      if (isLiveTail()) return;
    }
    if (multi && forksAt(index).length) {
      var afterStart = stepAhead();
      if (afterStart.fork) {
        showForks(afterStart.at != null ? afterStart.at : index);
        return;
      }
    }
    setExpanded(false);
    playing = true;
    ++playTickToken;
    if (timer) clearTimeout(timer);
    clearPlayLiveState();
    playBtn.disabled = false;
    playBtn.textContent = "Pause";
    playBtn.setAttribute("aria-busy", "false");
    playBtn.setAttribute("aria-pressed", "true");
    api.playing = true;
    syncGoLiveButton();
    kickPreload(index);
    timer = setTimeout(tick, gap(index + 1) / speed());
  }
  function scrollContextToBottom() {
    if (!contextScrollEl) return;
    if (!ctxRendered || ctxDirty) {
      renderContextView({skipScrollRestore: true});
    } else if (ctxVirtualActive && ctxNeedsVisibleMeasure) {
      refreshContextVirtualLayout();
    }
    for (var pass = 0; pass < 4; pass++) {
      var targetTop = Math.max(0, contextScrollEl.scrollHeight - contextScrollEl.clientHeight);
      contextScrollEl.scrollTop = targetTop;
      if (!ctxVirtualActive) break;
      updateContextVirtualWindow(true);
      var afterTop = Math.max(0, contextScrollEl.scrollHeight - contextScrollEl.clientHeight);
      if (Math.abs(afterTop - contextScrollEl.scrollTop) < 1 && ctxMountEnd >= ctxItems.length) {
        break;
      }
      contextScrollEl.scrollTop = afterTop;
    }
    syncContextView({keepContextScroll: true});
  }
  function scrollRawToBottom() {
    if (!textRendered || textDirty) {
      renderTextView();
    }
    var list = document.getElementById("textlist");
    if (!list) return;
    list.scrollTop = Math.max(0, list.scrollHeight - list.clientHeight);
    markTextActive({keepTextScroll: true});
  }
  function goLive() {
    if (!frames.length) return;
    if (playing) pause();
    hideForks();
    if (stageExpanded) setExpanded(false);
    if (term) term.scrollTop = 0;
    if (traceBox) traceBox.scrollTop = 0;
    hasExplicitEventTarget = false;
    pendingTargetEventID = "";
    pendingFocusQuestion = false;
    lastOpeningFocusScroll = false;
    lastOpeningFocusMode = "";
    var lastAllowed = hasActiveStageFilter() ? nextAllowedIndex(frames.length, -1) : (frames.length - 1);
    var lastIdx = lastAllowed >= 0 ? lastAllowed : (frames.length - 1);
    show(lastIdx, {instant: true, keepTextScroll: true, keepContextScroll: true});
    if (viewMode === "context") {
      scrollContextToBottom();
    } else if (viewMode === "raw") {
      scrollRawToBottom();
    }
    syncGoLiveButton();
  }
  function scrubTargetIndex(rawVal) {
    var target = Math.max(0, Math.min(frames.length - 1, Math.round(Number(rawVal) || 0)));
    if (!frames.length || !hasActiveStageFilter() || momentMatchesPlayerFilter(target)) return target;
    if (target === index + 1) {
      var fwd = nextAllowedIndex(index, 1);
      if (fwd >= 0) return fwd;
    } else if (target === index - 1) {
      var back = nextAllowedIndex(index, -1);
      if (back >= 0) return back;
    }
    var best = -1;
    var bestDist = Infinity;
    for (var k = 0; k < frames.length; k++) {
      if (!momentMatchesPlayerFilter(k)) continue;
      var dist = Math.abs(k - target);
      if (dist < bestDist) {
        bestDist = dist;
        best = k;
      }
    }
    return best >= 0 ? best : index;
  }
  playBtn.addEventListener("click", function () { if (playing) pause(); else play(); });
  if (goLiveBtn) goLiveBtn.addEventListener("click", goLive);
  (function bindRawScrollSync() {
    var rawListEl = document.getElementById("textlist");
    if (rawListEl) {
      rawListEl.addEventListener("scroll", scheduleSyncGoLiveButton, {passive: true});
    }
  })();
  scrub.addEventListener("input", function () { pause(); show(scrubTargetIndex(scrub.value)); });
  scrub.addEventListener("keydown", function (ev) {
    if (!hasActiveStageFilter()) return;
    if (ev.code === "ArrowRight" || ev.code === "ArrowUp") {
      ev.preventDefault();
      pause();
      var nr = nextAllowedIndex(index, 1);
      if (nr >= 0) show(nr);
    } else if (ev.code === "ArrowLeft" || ev.code === "ArrowDown") {
      ev.preventDefault();
      pause();
      var nl = nextAllowedIndex(index, -1);
      if (nl >= 0) show(nl);
    }
  });
  var copyTimer = null;
  document.getElementById("copy").addEventListener("click", function () {
    var copyBtn = document.getElementById("copy");
    link.select();
    var ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
    if (!ok && navigator.clipboard) navigator.clipboard.writeText(link.value);
    if (copyBtn) {
      copyBtn.textContent = "Copied!";
      clearTimeout(copyTimer);
      copyTimer = setTimeout(function () { copyBtn.textContent = "Copy run link"; }, 1400);
    }
  });
  var visHumanDescriptions = {
    private: "Private \u2014 only you can open this link",
    squad: "Squad only \u2014 members of your squads can open",
    team: "Team only \u2014 members of your teams can open",
    org: "Org only \u2014 everyone in your organization can open",
    public: "Public \u2014 anyone with the link can open"
  };

  function closeViewerSharePop() {
    if (viewerSharePop) viewerSharePop.hidden = true;
    if (viewerShareAnchor) {
      viewerShareAnchor.setAttribute("aria-expanded", "false");
      viewerShareAnchor = null;
    }
  }

  function positionFloatingPop(popEl, anchorEl) {
    if (!popEl || !anchorEl || !anchorEl.getBoundingClientRect) return;
    var rect = anchorEl.getBoundingClientRect();
    var vw = window.innerWidth || document.documentElement.clientWidth || 360;
    var vh = window.innerHeight || document.documentElement.clientHeight || 640;
    var popW = popEl.offsetWidth || Math.min(368, vw - 24);
    var popH = popEl.offsetHeight || 220;
    var left = Math.round(rect.right - popW);
    if (left < 12) left = Math.max(12, Math.round(rect.left));
    if (left + popW > vw - 12) left = Math.max(12, vw - popW - 12);
    var top = Math.round(rect.bottom + 8);
    if (top + popH > vh - 12 && rect.top > popH + 16) {
      top = Math.max(12, Math.round(rect.top - popH - 8));
    }
    popEl.style.left = left + "px";
    popEl.style.top = top + "px";
  }

  function ensureViewerSharePop() {
    if (viewerSharePop && viewerSharePop.isConnected) return viewerSharePop;
    viewerSharePop = document.createElement("div");
    viewerSharePop.id = "viewer-share-pop";
    viewerSharePop.className = "share-pop is-floating";
    viewerSharePop.setAttribute("role", "dialog");
    viewerSharePop.setAttribute("aria-label", "Share");
    viewerSharePop.setAttribute("data-ui-chrome", "1");
    viewerSharePop.hidden = true;
    viewerSharePop.innerHTML =
      '<div class="share-pop-head">' +
        '<div class="share-pop-title-group">' +
          '<strong class="share-pop-title" data-share-pop-title>Share</strong>' +
          '<span class="chip chip-compact chip-vis" data-share-pop-badge>private</span>' +
        '</div>' +
        '<button type="button" class="share-pop-close" data-share-pop-close aria-label="Close share menu">\u00d7</button>' +
      '</div>' +
      '<div class="share-pop-scopes seg" role="group" aria-label="Share target" data-share-pop-scopes>' +
        '<button type="button" class="seg-btn is-on" data-share-scope="step">Selected step</button>' +
        '<button type="button" class="seg-btn" data-share-scope="run">Whole run</button>' +
        '<button type="button" class="seg-btn" data-share-scope="session" hidden>Session</button>' +
      '</div>' +
      '<div class="share-pop-url-row">' +
        '<input type="text" class="share-pop-input" data-share-pop-url readonly aria-label="Shareable URL">' +
        '<button type="button" class="btn-xs share-pop-copy-btn" data-share-pop-copy>Copy URL</button>' +
      '</div>' +
      '<div class="share-pop-actions">' +
        '<button type="button" class="ghost btn-xs" data-share-pop-md>Copy Markdown</button>' +
        '<button type="button" class="ghost btn-xs" data-share-pop-native hidden>System Share\u2026</button>' +
        '<button type="button" class="ghost btn-xs" data-share-pop-mcp hidden>Copy MCP ref</button>' +
      '</div>' +
      '<div class="share-pop-launch" data-share-pop-launch hidden>' +
        '<div class="share-pop-launch-title">Continue in agent</div>' +
        '<div class="share-pop-launch-links">' +
          '<a class="ghost btn-xs share-pop-launch-link" data-share-launch-session hidden>Resume session</a>' +
          '<a class="ghost btn-xs share-pop-launch-link" data-share-launch-run hidden>Launch with run (MCP)</a>' +
          '<a class="ghost btn-xs share-pop-launch-link is-step" data-share-launch-step hidden>Launch from step</a>' +
        '</div>' +
      '</div>' +
      '<div class="share-pop-access" data-share-pop-access>' +
        '<div class="share-pop-access-row" data-share-pop-manage-row>' +
          '<label class="ctrl-pill ctrl-pill-sm"><span class="ctrl-label">Visibility</span>' +
            '<select data-share-pop-vis aria-label="Share visibility">' +
              '<option value="private">Private</option>' +
              '<option value="squad">Squad only</option>' +
              '<option value="team">Team only</option>' +
              '<option value="org">Org only</option>' +
              '<option value="public">Public</option>' +
            '</select>' +
          '</label>' +
          '<label class="ctrl-pill ctrl-pill-sm"><span class="ctrl-label">Listed in</span>' +
            '<select data-share-pop-disc aria-label="Share discoverability">' +
              '<option value="hidden">Hidden</option>' +
              '<option value="squad">Squad</option>' +
              '<option value="team">Team</option>' +
              '<option value="org">Org</option>' +
            '</select>' +
          '</label>' +
          '<span class="access-save-note" data-share-pop-status hidden></span>' +
        '</div>' +
        '<p class="share-pop-hint" data-share-pop-hint></p>' +
      '</div>';
    document.body.appendChild(viewerSharePop);

    viewerSharePop.querySelector("[data-share-pop-close]").addEventListener("click", closeViewerSharePop);
    Array.prototype.forEach.call(viewerSharePop.querySelectorAll("[data-share-scope]"), function (b) {
      b.addEventListener("click", function () {
        var nextScope = b.getAttribute("data-share-scope") || "step";
        viewerShareState.scope = nextScope;
        if (nextScope === "step" && frames.length) {
          syncSelectedStepInURL(true);
        }
        refreshViewerSharePopContent();
      });
    });
    var urlIn = viewerSharePop.querySelector("[data-share-pop-url]");
    var copyBtnEl = viewerSharePop.querySelector("[data-share-pop-copy]");
    var mdBtnEl = viewerSharePop.querySelector("[data-share-pop-md]");
    var natBtnEl = viewerSharePop.querySelector("[data-share-pop-native]");
    var mcpBtnEl = viewerSharePop.querySelector("[data-share-pop-mcp]");
    var popVis = viewerSharePop.querySelector("[data-share-pop-vis]");
    var popDisc = viewerSharePop.querySelector("[data-share-pop-disc]");
    var popStatus = viewerSharePop.querySelector("[data-share-pop-status]");

    urlIn.addEventListener("click", function () { urlIn.select(); });
    copyBtnEl.addEventListener("click", function () {
      var u = buildViewerShareURL({scope: viewerShareState.scope, stepIndex: viewerShareState.stepIndex, preserveQuery: viewerShareState.scope === "step"});
      if (viewerShareState.scope === "step" && frames.length) syncSelectedStepInURL(true);
      writeClipboardText(u);
      flashCopyButton(copyBtnEl, "Copy URL");
    });
    mdBtnEl.addEventListener("click", function () {
      var md = buildViewerShareMarkdown({scope: viewerShareState.scope, stepIndex: viewerShareState.stepIndex, preserveQuery: viewerShareState.scope === "step"});
      writeClipboardText(md);
      flashCopyButton(mdBtnEl, "Copy Markdown");
    });
    natBtnEl.addEventListener("click", function () {
      if (!navigator.share) return;
      var u = buildViewerShareURL({scope: viewerShareState.scope, stepIndex: viewerShareState.stepIndex, preserveQuery: viewerShareState.scope === "step"});
      var ttl = viewerShareState.scope === "session"
        ? (doc.session_title || "23step Session")
        : (viewerShareState.scope === "step" && frames.length ? ("Step #" + ((viewerShareState.stepIndex != null ? viewerShareState.stepIndex : index) + 1) + " \u00b7 " + viewerRunTitle()) : viewerRunTitle());
      navigator.share({title: ttl, url: u}).catch(function () {});
    });
    if (mcpBtnEl) {
      mcpBtnEl.addEventListener("click", function () {
        var rid = doc.run_id ? String(doc.run_id) : "";
        var sid = resolveViewerSessionID();
        var sIdx = (typeof viewerShareState.stepIndex === "number" && viewerShareState.stepIndex >= 0) ? viewerShareState.stepIndex : index;
        var stepNum = frames.length ? Math.min(frames.length, Math.max(1, sIdx + 1)) : 0;
        var snippet = "";
        if (viewerShareState.scope === "step" && rid && stepNum > 0) {
          snippet = 'inspect_step(run_id="' + rid + '", step=' + stepNum + ')';
        } else if (viewerShareState.scope === "session" && sid && sid.indexOf("run:") !== 0) {
          snippet = 'get_run_summary(session_id="' + sid + '")';
        } else if (rid) {
          snippet = 'get_run_summary(run_id="' + rid + '")';
        }
        if (snippet) {
          writeClipboardText(snippet);
          flashCopyButton(mcpBtnEl, "Copy MCP ref");
        }
      });
    }

    function flashPopSaved(msg, isErr) {
      if (!popStatus) return;
      popStatus.textContent = msg;
      popStatus.classList.toggle("is-err", !!isErr);
      popStatus.hidden = false;
      clearTimeout(popStatus.__t);
      popStatus.__t = setTimeout(function () { popStatus.hidden = true; }, 1600);
    }

    var pVisRanks = {private: 0, squad: 1, team: 2, org: 3, public: 4};
    var pDiscRanks = {hidden: 0, squad: 1, team: 2, org: 3};
    function syncPopDiscOpts() {
      var vr = pVisRanks[popVis.value] || 0;
      var opts = popDisc.querySelectorAll("option");
      for (var oi = 0; oi < opts.length; oi++) {
        opts[oi].disabled = (pDiscRanks[opts[oi].value] || 0) > vr;
      }
      if ((pDiscRanks[popDisc.value] || 0) > vr) {
        popDisc.value = vr >= 2 ? "team" : (vr === 1 ? "squad" : "hidden");
      }
    }

    popVis.addEventListener("change", function () {
      if (!doc.can_manage) return;
      syncPopDiscOpts();
      var nextV = popVis.value;
      if (viewerShareState.scope === "session") {
        var sid = resolveViewerSessionID();
        if (!sid) return;
        fetch("/app/sessions/" + encodeURIComponent(sid), {
          method: "PATCH",
          headers: {"Content-Type": "application/json", "Accept": "application/json"},
          body: JSON.stringify({visibility: nextV})
        }).then(function (r) {
          if (!r.ok) throw new Error("status");
          return r.json();
        }).then(function (resp) {
          notifyStepMutation();
          var appliedV = resp.visibility || nextV;
          var appliedD = resp.discoverability || popDisc.value || "hidden";
          doc.visibility = appliedV;
          doc.discoverability = appliedD;
          doc.session_visibility = appliedV;
          doc.session_discoverability = appliedD;
          doc.session_mixed_visibility = false;
          var topVis = document.getElementById("visibility");
          var topDisc = document.getElementById("discoverability");
          if (topVis) topVis.value = appliedV;
          if (topDisc) topDisc.value = appliedD;
          flashPopSaved("Saved", false);
          refreshViewerSharePopContent();
        }).catch(function () {
          flashPopSaved("Failed", true);
          refreshViewerSharePopContent();
        });
      } else {
        var topVisEl = document.getElementById("visibility");
        if (topVisEl) {
          topVisEl.value = nextV;
          topVisEl.dispatchEvent(new Event("change"));
          flashPopSaved("Saved", false);
          setTimeout(refreshViewerSharePopContent, 60);
        }
      }
    });

    popDisc.addEventListener("change", function () {
      if (!doc.can_manage) return;
      var nextD = popDisc.value;
      if (viewerShareState.scope === "session") {
        var sid = resolveViewerSessionID();
        if (!sid) return;
        fetch("/app/sessions/" + encodeURIComponent(sid), {
          method: "PATCH",
          headers: {"Content-Type": "application/json", "Accept": "application/json"},
          body: JSON.stringify({discoverability: nextD})
        }).then(function (r) {
          if (!r.ok) throw new Error("status");
          return r.json();
        }).then(function (resp) {
          notifyStepMutation();
          var appliedD = resp.discoverability || nextD;
          doc.discoverability = appliedD;
          doc.session_discoverability = appliedD;
          var topDisc = document.getElementById("discoverability");
          if (topDisc) topDisc.value = appliedD;
          flashPopSaved("Saved", false);
          refreshViewerSharePopContent();
        }).catch(function () {
          flashPopSaved("Failed", true);
          refreshViewerSharePopContent();
        });
      } else {
        var topDiscEl = document.getElementById("discoverability");
        if (topDiscEl) {
          topDiscEl.value = nextD;
          topDiscEl.dispatchEvent(new Event("change"));
          flashPopSaved("Saved", false);
          setTimeout(refreshViewerSharePopContent, 60);
        }
      }
    });

    listenGlobal(document, "pointerdown", function (ev) {
      if (!viewerSharePop || viewerSharePop.hidden) return;
      if (viewerSharePop.contains(ev.target)) return;
      if (viewerShareAnchor && viewerShareAnchor.contains && viewerShareAnchor.contains(ev.target)) return;
      closeViewerSharePop();
    });
    listenGlobal(document, "keydown", function (ev) {
      if (ev.key === "Escape" && viewerSharePop && !viewerSharePop.hidden) {
        closeViewerSharePop();
      }
    });
    return viewerSharePop;
  }

  function refreshViewerSharePopContent() {
    if (!viewerSharePop || viewerSharePop.hidden) return;
    var hasSteps = frames.length > 0;
    var sid = resolveViewerSessionID();
    var scope = viewerShareState.scope || (hasSteps ? "step" : "run");
    if (scope === "step" && !hasSteps) scope = "run";
    if (scope === "session" && !sid) scope = hasSteps ? "step" : "run";
    viewerShareState.scope = scope;

    var sIdx = (typeof viewerShareState.stepIndex === "number" && viewerShareState.stepIndex >= 0) ? viewerShareState.stepIndex : index;
    var stepNum = hasSteps ? Math.min(frames.length, Math.max(1, sIdx + 1)) : 1;

    var scopesWrap = viewerSharePop.querySelector("[data-share-pop-scopes]");
    var stepScopeBtn = viewerSharePop.querySelector('[data-share-scope="step"]');
    var runScopeBtn = viewerSharePop.querySelector('[data-share-scope="run"]');
    var sessScopeBtn = viewerSharePop.querySelector('[data-share-scope="session"]');
    if (stepScopeBtn) {
      stepScopeBtn.hidden = !hasSteps;
      stepScopeBtn.textContent = "Step #" + stepNum;
      stepScopeBtn.classList.toggle("is-on", scope === "step");
    }
    if (runScopeBtn) {
      runScopeBtn.classList.toggle("is-on", scope === "run");
    }
    if (sessScopeBtn) {
      sessScopeBtn.hidden = !sid;
      sessScopeBtn.classList.toggle("is-on", scope === "session");
    }
    if (scopesWrap) {
      scopesWrap.hidden = !hasSteps && !sid;
    }

    var curVis = scope === "session" ? (doc.session_visibility || doc.visibility || "private") : (doc.visibility || "private");
    var curDisc = scope === "session" ? (doc.session_discoverability || doc.discoverability || "hidden") : (doc.discoverability || "hidden");
    var titleEl = viewerSharePop.querySelector("[data-share-pop-title]");
    if (titleEl) {
      titleEl.textContent = scope === "session" ? "Share Session" : (scope === "step" ? ("Share Step #" + stepNum) : "Share Run");
    }
    var badgeEl = viewerSharePop.querySelector("[data-share-pop-badge]");
    if (badgeEl) {
      badgeEl.className = "chip chip-compact chip-vis chip-vis-" + curVis;
      badgeEl.textContent = curVis;
    }
    var urlIn = viewerSharePop.querySelector("[data-share-pop-url]");
    if (urlIn) {
      urlIn.value = buildViewerShareURL({scope: scope, stepIndex: sIdx, preserveQuery: scope === "step"});
    }
    var natBtn = viewerSharePop.querySelector("[data-share-pop-native]");
    if (natBtn) {
      natBtn.hidden = !(typeof navigator !== "undefined" && typeof navigator.share === "function");
    }
    var launchTopBtn = document.getElementById("launch-resume-btn");
    var canShowLaunch = !!(launchTopBtn && launchTopBtn.getAttribute("href"));
    var rid = doc.run_id ? String(doc.run_id).trim() : "";
    var mcpBtn = viewerSharePop.querySelector("[data-share-pop-mcp]");
    if (mcpBtn) {
      mcpBtn.hidden = !canShowLaunch || (!rid && !sid);
    }
    var launchBox = viewerSharePop.querySelector("[data-share-pop-launch]");
    if (launchBox) {
      var lSess = launchBox.querySelector("[data-share-launch-session]");
      var lRun = launchBox.querySelector("[data-share-launch-run]");
      var lStep = launchBox.querySelector("[data-share-launch-step]");
      var anyLink = false;
      if (canShowLaunch) {
        var primaryHref = launchTopBtn.getAttribute("href") || "";
        var isNative = launchTopBtn.classList.contains("is-native-resume");
        if (lSess && sid && sid.indexOf("run:") !== 0 && primaryHref) {
          lSess.href = primaryHref;
          lSess.textContent = isNative ? "Resume session" : "Continue session (MCP)";
          lSess.classList.toggle("is-native", isNative);
          lSess.hidden = false;
          anyLink = true;
        } else if (lSess) {
          lSess.hidden = true;
        }
        if (lRun && rid) {
          lRun.href = "/app/launch?run=" + encodeURIComponent(rid);
          lRun.hidden = false;
          anyLink = true;
        } else if (lRun) {
          lRun.hidden = true;
        }
        if (lStep && rid && hasSteps) {
          lStep.href = "/app/launch?run=" + encodeURIComponent(rid) + "&step=" + encodeURIComponent(rid + ":" + stepNum);
          lStep.textContent = "Launch from Step #" + stepNum + " (MCP)";
          lStep.hidden = false;
          anyLink = true;
        } else if (lStep) {
          lStep.hidden = true;
        }
      }
      launchBox.hidden = !canShowLaunch || !anyLink;
    }
    var manageRow = viewerSharePop.querySelector("[data-share-pop-manage-row]");
    var popVis = viewerSharePop.querySelector("[data-share-pop-vis]");
    var popDisc = viewerSharePop.querySelector("[data-share-pop-disc]");
    var hintEl = viewerSharePop.querySelector("[data-share-pop-hint]");
    if (manageRow) manageRow.hidden = !doc.can_manage;
    if (doc.can_manage && popVis && popDisc) {
      popVis.value = curVis;
      var pVisR = ({private: 0, squad: 1, team: 2, org: 3, public: 4})[curVis] || 0;
      var pDiscR = {hidden: 0, squad: 1, team: 2, org: 3};
      var dOpts = popDisc.querySelectorAll("option");
      for (var di = 0; di < dOpts.length; di++) {
        dOpts[di].disabled = (pDiscR[dOpts[di].value] || 0) > pVisR;
      }
      popDisc.value = (pDiscR[curDisc] || 0) <= pVisR ? curDisc : (pVisR >= 2 ? "team" : (pVisR === 1 ? "squad" : "hidden"));
    }
    if (hintEl) {
      if (doc.can_manage && curVis === "private") {
        hintEl.textContent = "Currently private \u2014 only you can open this link. Change Visibility above to share with your squad, team, org, or anyone.";
        hintEl.classList.add("is-private-warn");
      } else {
        hintEl.textContent = visHumanDescriptions[curVis] || ("Visibility: " + curVis);
        hintEl.classList.remove("is-private-warn");
      }
    }
  }

  function openViewerSharePopover(anchorEl, opts) {
    var o = opts || {};
    var pop = ensureViewerSharePop();
    if (viewerShareAnchor === anchorEl && !pop.hidden) {
      closeViewerSharePop();
      return;
    }
    if (viewerShareAnchor) viewerShareAnchor.setAttribute("aria-expanded", "false");
    viewerShareAnchor = anchorEl || topbarShareBtn;
    if (viewerShareAnchor) viewerShareAnchor.setAttribute("aria-expanded", "true");
    viewerShareState = {
      scope: o.scope || (frames.length ? "step" : "run"),
      stepIndex: typeof o.stepIndex === "number" ? o.stepIndex : null
    };
    pop.hidden = false;
    refreshViewerSharePopContent();
    positionFloatingPop(pop, viewerShareAnchor);
  }

  if (topbarShareBtn) {
    topbarShareBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      openViewerSharePopover(topbarShareBtn, {scope: (stepPinnedInURL && frames.length) ? "step" : (frames.length ? "step" : "run")});
    });
  }
  if (promptCopyBtn) {
    promptCopyBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      copyViewerTarget(promptCopyBtn, {scope: "run"}, "Copy URL");
    });
  }
  if (promptShareBtn) {
    promptShareBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      openViewerSharePopover(promptShareBtn, {scope: "run"});
    });
  }
  if (transportCopyBtn) {
    transportCopyBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      copyViewerTarget(transportCopyBtn, {scope: "step", preserveQuery: true}, "Copy step URL");
    });
  }
  if (transportShareBtn) {
    transportShareBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      openViewerSharePopover(transportShareBtn, {scope: "step"});
    });
  }
  if (inspectorCopyBtn) {
    inspectorCopyBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      copyViewerTarget(inspectorCopyBtn, {scope: frames.length ? "step" : "run", preserveQuery: true}, "Copy URL");
    });
  }
  if (inspectorShareBtn) {
    inspectorShareBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      openViewerSharePopover(inspectorShareBtn, {scope: frames.length ? "step" : "run"});
    });
  }

  function stepFlagKeysForItem(f, idx) {
    var keys = [];
    if (typeof idx === "number" && idx >= 0) keys.push("step:" + (idx + 1));
    if (f) {
      if (f.id) keys.push("ev:" + f.id);
      if ((f.kind === "frame" || f.kind === "command") && f.seq > 0) {
        keys.push(f.kind + ":" + f.seq + ":" + (f.branch || ""));
      }
    }
    return keys;
  }
  function markStepFlagged(flagRec) {
    if (!flagRec) return;
    if (flagRec.event_id) flaggedStepKeys["ev:" + flagRec.event_id] = flagRec.status || "open";
    if (flagRec.step_index > 0) flaggedStepKeys["step:" + flagRec.step_index] = flagRec.status || "open";
    if ((flagRec.step_kind === "frame" || flagRec.step_kind === "command") && flagRec.frame_seq > 0) {
      flaggedStepKeys[flagRec.step_kind + ":" + flagRec.frame_seq + ":" + (flagRec.branch || "")] = flagRec.status || "open";
    }
  }
  function isStepIndexFlagged(idx) {
    var f = (typeof idx === "number" && idx >= 0 && idx < frames.length) ? frames[idx] : null;
    var keys = stepFlagKeysForItem(f, idx);
    for (var k = 0; k < keys.length; k++) {
      if (flaggedStepKeys[keys[k]]) return true;
    }
    return false;
  }
  function syncActiveFlagButtons() {
    var activeFlagged = frames.length ? isStepIndexFlagged(index) : false;
    var stepLbl = frames.length ? ("step #" + (index + 1)) : "run";
    if (transportFlagBtn) {
      transportFlagBtn.hidden = !canFlagWatchtower;
      transportFlagBtn.classList.toggle("is-flagged", activeFlagged);
      transportFlagBtn.textContent = activeFlagged ? "Flagged" : "Flag";
      transportFlagBtn.title = "Flag " + stepLbl + " for Watchtower review";
    }
    if (inspectorFlagBtn) {
      inspectorFlagBtn.hidden = !canFlagWatchtower;
      inspectorFlagBtn.classList.toggle("is-flagged", activeFlagged);
      inspectorFlagBtn.textContent = activeFlagged ? "Flagged" : "Flag";
      inspectorFlagBtn.title = "Flag " + stepLbl + " for Watchtower review";
    }
    document.querySelectorAll("[data-flag-step-idx]").forEach(function (btn) {
      var idx = parseInt(btn.getAttribute("data-flag-step-idx"), 10);
      if (isNaN(idx)) return;
      var fl = isStepIndexFlagged(idx);
      btn.classList.toggle("is-flagged", fl);
      btn.textContent = fl ? "Flagged" : "Flag";
    });
  }
  function summarizeStepForFlagPop(idx) {
    var f = (idx >= 0 && idx < frames.length) ? frames[idx] : null;
    if (!f) return "Run " + (doc.share_id || doc.run_id || "");
    var prefix = "Step #" + (idx + 1) + " · ";
    if (f.kind === "command") return prefix + "$ " + trimStr(f.command || "command").slice(0, 140);
    if (f.kind === "frame") {
      return prefix + "Screenshot" + (f.app ? (" · " + f.app) : "") + (f.url ? (" (" + f.url + ")") : (f.window_title ? (" — " + f.window_title) : ""));
    }
    var ek = String(f.event_kind || "event").replace(/_/g, " ");
    var detail = trimStr(f.tool_name || "");
    var body = trimStr(f.text || f.args || f.result || "").split(/\r?\n/)[0];
    if (body && body !== detail) detail = detail ? (detail + " — " + body) : body;
    return (prefix + ek + (detail ? (": " + detail) : "")).slice(0, 180);
  }
  function closeWatchtowerFlagPopover() {
    if (wtFlagPop) wtFlagPop.hidden = true;
    wtFlagAnchor = null;
  }
  function positionWatchtowerFlagPop(anchor) {
    if (!wtFlagPop || wtFlagPop.hidden) return;
    var vw = window.innerWidth || 1024;
    var vh = window.innerHeight || 768;
    var pw = wtFlagPop.offsetWidth || 380;
    var ph = wtFlagPop.offsetHeight || 300;
    var left = Math.max(12, Math.floor((vw - pw) / 2));
    var top = Math.max(12, Math.floor((vh - ph) / 3));
    if (anchor && anchor.getBoundingClientRect) {
      var r = anchor.getBoundingClientRect();
      var inView = (r.width > 0 || r.height > 0) && r.bottom >= 0 && r.top <= vh;
      if (inView) {
        left = Math.min(vw - pw - 12, Math.max(12, r.right - pw));
        top = r.bottom + 8;
        if (top + ph > vh - 12) top = r.top - ph - 8;
        top = Math.min(vh - ph - 12, Math.max(12, top));
      }
    }
    wtFlagPop.style.left = Math.round(left) + "px";
    wtFlagPop.style.top = Math.round(top) + "px";
  }
  function ensureWatchtowerFlagPopover() {
    if (wtFlagPop && wtFlagPop.isConnected) return wtFlagPop;
    wtFlagPop = document.createElement("div");
    wtFlagPop.id = "wt-flag-pop";
    wtFlagPop.className = "wt-flag-pop";
    wtFlagPop.setAttribute("role", "dialog");
    wtFlagPop.setAttribute("aria-label", "Flag step for Watchtower");
    wtFlagPop.setAttribute("data-ui-chrome", "1");
    wtFlagPop.hidden = true;

    var head = document.createElement("div");
    head.className = "wt-flag-pop-head";
    var titleEl = document.createElement("strong");
    titleEl.textContent = "Flag step for Watchtower";
    var closeBtn = document.createElement("button");
    closeBtn.type = "button";
    closeBtn.className = "ghost btn-xs";
    closeBtn.textContent = "×";
    closeBtn.setAttribute("aria-label", "Close");
    closeBtn.addEventListener("click", closeWatchtowerFlagPopover);
    head.appendChild(titleEl);
    head.appendChild(closeBtn);

    var stepBox = document.createElement("div");
    stepBox.className = "wt-flag-pop-step";
    stepBox.setAttribute("data-wt-flag-pop-step", "1");

    var hint = document.createElement("p");
    hint.className = "wt-flag-pop-hint";
    hint.textContent = "Includes the run prompt, full step arguments/output, screenshot, and surrounding steps in Watchtower's Flagged Steps tab so an org admin can decide to block it without opening the replay.";

    var form = document.createElement("form");
    form.className = "stack";
    var row = document.createElement("div");
    row.className = "wt-flag-pop-row";

    var actLbl = document.createElement("label");
    actLbl.appendChild(document.createTextNode("Suggested action"));
    var actSel = document.createElement("select");
    actSel.name = "suggested_action";
    [["deny", "DENY (Block)"], ["ask", "ASK (Confirm)"]].forEach(function (pair) {
      var o = document.createElement("option");
      o.value = pair[0];
      o.textContent = pair[1];
      actSel.appendChild(o);
    });
    actLbl.appendChild(actSel);

    var sevLbl = document.createElement("label");
    sevLbl.appendChild(document.createTextNode("Severity"));
    var sevSel = document.createElement("select");
    sevSel.name = "severity";
    ["low", "medium", "high", "critical"].forEach(function (sv) {
      var o = document.createElement("option");
      o.value = sv;
      o.textContent = sv;
      if (sv === "high") o.selected = true;
      sevSel.appendChild(o);
    });
    sevLbl.appendChild(sevSel);
    row.appendChild(actLbl);
    row.appendChild(sevLbl);

    var reasonLbl = document.createElement("label");
    reasonLbl.appendChild(document.createTextNode("Reason (optional)"));
    var reasonTa = document.createElement("textarea");
    reasonTa.name = "reason";
    reasonTa.rows = 3;
    reasonTa.maxLength = 2000;
    reasonTa.placeholder = "Explain why this step should be blocked or gated in Watchtower config…";
    reasonLbl.appendChild(reasonTa);

    var statusEl = document.createElement("div");
    statusEl.className = "wt-flag-pop-status";
    statusEl.setAttribute("data-wt-flag-pop-status", "1");
    statusEl.hidden = true;

    var actions = document.createElement("div");
    actions.className = "wt-flag-pop-actions";
    var cancelBtn = document.createElement("button");
    cancelBtn.type = "button";
    cancelBtn.className = "ghost btn-xs";
    cancelBtn.textContent = "Cancel";
    cancelBtn.addEventListener("click", closeWatchtowerFlagPopover);
    var submitBtn = document.createElement("button");
    submitBtn.type = "submit";
    submitBtn.className = "btn-xs";
    submitBtn.textContent = "Flag in Watchtower";
    actions.appendChild(cancelBtn);
    actions.appendChild(submitBtn);

    form.appendChild(row);
    form.appendChild(reasonLbl);
    form.appendChild(statusEl);
    form.appendChild(actions);

    form.addEventListener("submit", function (ev) {
      ev.preventDefault();
      var idx = wtFlagStepIdx;
      var f = (idx >= 0 && idx < frames.length) ? frames[idx] : null;
      var payload = {
        share_id: doc.share_id || "",
        run_id: doc.run_id || "",
        step_index: frames.length ? (idx + 1) : 0,
        step_kind: f ? (f.kind || "telemetry") : "",
        event_id: (f && f.kind === "telemetry" && f.id) ? f.id : "",
        frame_seq: (f && (f.kind === "frame" || f.kind === "command") && f.seq > 0) ? f.seq : 0,
        branch: (f && f.branch) ? f.branch : "",
        suggested_action: actSel.value || "deny",
        severity: sevSel.value || "high",
        reason: trimStr(reasonTa.value || "")
      };
      submitBtn.disabled = true;
      statusEl.hidden = false;
      statusEl.className = "wt-flag-pop-status";
      statusEl.textContent = "Flagging step…";
      fetch("/api/watchtower/flags", {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify(payload)
      })
        .then(function (res) {
          return res.text().then(function (txt) {
            var body = null;
            try { body = txt ? JSON.parse(txt) : null; } catch (_) {}
            if (!res.ok) throw new Error((body && (body.error || body.message)) || ("HTTP " + res.status));
            return body;
          });
        })
        .then(function (created) {
          submitBtn.disabled = false;
          markStepFlagged(created);
          syncActiveFlagButtons();
          statusEl.className = "wt-flag-pop-status is-ok";
          statusEl.textContent = "Flagged for Watchtower review.";
          var linkEl = document.createElement("a");
          linkEl.href = "/app/watchtower#flagged";
          linkEl.textContent = "Open Flagged Steps →";
          statusEl.appendChild(linkEl);
        })
        .catch(function (err) {
          submitBtn.disabled = false;
          statusEl.className = "wt-flag-pop-status is-err";
          statusEl.textContent = "Could not flag step: " + err.message;
        });
    });

    wtFlagPop.appendChild(head);
    wtFlagPop.appendChild(stepBox);
    wtFlagPop.appendChild(hint);
    wtFlagPop.appendChild(form);
    document.body.appendChild(wtFlagPop);

    listenGlobal(document, "pointerdown", function (ev) {
      if (!wtFlagPop || wtFlagPop.hidden) return;
      if (wtFlagPop.contains(ev.target)) return;
      if (wtFlagAnchor && wtFlagAnchor.contains && wtFlagAnchor.contains(ev.target)) return;
      closeWatchtowerFlagPopover();
    }, true);
    listenGlobal(document, "keydown", function (ev) {
      if (ev.key === "Escape" && wtFlagPop && !wtFlagPop.hidden) {
        closeWatchtowerFlagPopover();
      }
    });
    return wtFlagPop;
  }
  function openWatchtowerFlagPopover(anchorEl, stepIdx) {
    if (!canFlagWatchtower) return;
    closeViewerSharePop();
    var pop = ensureWatchtowerFlagPopover();
    wtFlagAnchor = anchorEl || null;
    wtFlagStepIdx = (typeof stepIdx === "number" && stepIdx >= 0) ? stepIdx : index;
    var stepBox = pop.querySelector("[data-wt-flag-pop-step]");
    if (stepBox) stepBox.textContent = summarizeStepForFlagPop(wtFlagStepIdx);
    var statusEl = pop.querySelector("[data-wt-flag-pop-status]");
    if (statusEl) { statusEl.hidden = true; statusEl.textContent = ""; }
    var ta = pop.querySelector('textarea[name="reason"]');
    if (ta) ta.value = "";
    pop.hidden = false;
    positionWatchtowerFlagPop(anchorEl);
    if (ta) {
      try { ta.focus({preventScroll: true}); } catch (_) { ta.focus(); }
    }
  }
  if (transportFlagBtn) {
    transportFlagBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      openWatchtowerFlagPopover(transportFlagBtn, index);
    });
  }
  if (inspectorFlagBtn) {
    inspectorFlagBtn.addEventListener("click", function (ev) {
      ev.stopPropagation();
      openWatchtowerFlagPopover(inspectorFlagBtn, index);
    });
  }
  syncActiveFlagButtons();
  if (canFlagWatchtower && doc.run_id) {
    fetch("/api/watchtower/flags?run_id=" + encodeURIComponent(doc.run_id) + "&status=all&limit=200", {
      credentials: "same-origin",
      headers: {"Accept": "application/json"}
    })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (data) {
        if (stepDisposed || !data || !Array.isArray(data.flags) || !data.flags.length) return;
        data.flags.forEach(markStepFlagged);
        syncActiveFlagButtons();
      })
      .catch(function () {});
  }
  function focusStepSearch(ev, opts) {
    if (!stepSearchInput || !viewBarEl || viewBarEl.hidden) return false;
    ev.preventDefault();
    var wantPin = !!(opts && opts.pin);
    if (wantPin) {
      pinStepSearch();
      try { stepSearchInput.focus({preventScroll: true}); } catch (e) { stepSearchInput.focus(); }
    } else {
      stepSearchInput.focus();
    }
    stepSearchInput.select();
    return true;
  }
  listenGlobal(document, "keydown", function (ev) {
    if (sgFullscreenOpen) {
      if (ev.key === "Escape") {
        ev.preventDefault();
        closeSessionGraphFullscreen();
        return;
      }
      var fsTag = (ev.target && ev.target.tagName) || "";
      if (fsTag !== "INPUT" && fsTag !== "TEXTAREA" && fsTag !== "SELECT" && !ev.metaKey && !ev.ctrlKey && !ev.altKey) {
        if (ev.key === "+" || ev.key === "=") {
          ev.preventDefault();
          setSessionGraphZoom(sgZoom + SG_ZOOM_STEP);
          return;
        }
        if (ev.key === "-" || ev.key === "_") {
          ev.preventDefault();
          setSessionGraphZoom(sgZoom - SG_ZOOM_STEP);
          return;
        }
        if (ev.key === "0") {
          ev.preventDefault();
          setSessionGraphZoom(1);
          return;
        }
      }
      return;
    }
    var key = String(ev.key || "").toLowerCase();
    if ((ev.metaKey || ev.ctrlKey) && !ev.altKey && !ev.shiftKey && key === "f") {
      if (focusStepSearch(ev, {pin: true})) return;
    }
    if ((ev.metaKey || ev.ctrlKey) && !ev.altKey && !ev.shiftKey && key === "k") {
      if (focusStepSearch(ev, {pin: false})) return;
    }
    if ((ev.metaKey || ev.ctrlKey) && !ev.altKey && key === "g" && activeTerms.length > 0) {
      ev.preventDefault();
      stepSearchHit(ev.shiftKey ? -1 : 1);
      return;
    }
    if (ev.key === "Escape" && isSearchPinned) {
      ev.preventDefault();
      if (textQuery) setSearchQuery("", {jump: false, syncURL: true});
      unpinStepSearch();
      if (stepSearchInput) stepSearchInput.blur();
      return;
    }
    if (ev.target && ev.target.closest && ev.target.closest("[data-profile]")) return;
    var tag = (ev.target && ev.target.tagName) || "";
    if (tag === "TEXTAREA" || tag === "INPUT" || tag === "SELECT" || tag === "BUTTON" || tag === "SUMMARY") return;
    if (ev.key === "Escape") hideMarkerTip(true);
    if (ev.key === "/" && !ev.metaKey && !ev.ctrlKey && !ev.altKey) {
      if (focusStepSearch(ev)) return;
    }
    if (ev.key === "Delete" || ev.key === "Backspace") { ev.preventDefault(); deleteSelected(); }
    if (ev.code === "Space") { ev.preventDefault(); if (playing) pause(); else play(); }
    if (ev.code === "ArrowRight") {
      pause();
      var nr = nextAllowedIndex(index, 1);
      if (nr >= 0) show(nr);
    }
    if (ev.code === "ArrowLeft") {
      pause();
      var nl = nextAllowedIndex(index, -1);
      if (nl >= 0) show(nl);
    }
  });
  function lastAllowedOpeningIndex() {
    if (!frames.length) return 0;
    var lastAllowed = hasActiveStageFilter() ? nextAllowedIndex(frames.length, -1) : (frames.length - 1);
    if (lastAllowed >= 0) return lastAllowed;
    if (isSearchFilterActive()) {
      for (var j = frames.length - 1; j >= 0; j--) {
        if (momentMatchesStageFilter(j)) return j;
      }
    }
    return frames.length - 1;
  }
  function resolveOpeningTarget(rawSearch) {
    var focusMode = "";
    try {
      var sp0 = new URLSearchParams(typeof rawSearch === "string" ? rawSearch : location.search);
      focusMode = trimStr(sp0.get("focus") || "").toLowerCase();
    } catch (e) {}
    if (!frames.length) return {index: 0, tail: false, focusScroll: focusMode === "question", focusMode: focusMode};
    var asked = 0;
    var askedIdx = -1;
    var askedStep = -1;
    var askedEventID = "";
    try {
      var sp = new URLSearchParams(typeof rawSearch === "string" ? rawSearch : location.search);
      if (sp.has("step")) {
        var rawStep = Number(sp.get("step"));
        if (!isNaN(rawStep) && isFinite(rawStep)) {
          askedStep = Math.max(0, Math.floor(rawStep) - 1);
        }
      }
      asked = Number(sp.get("frame"));
      if (sp.has("index")) {
        var rawIdx = Number(sp.get("index"));
        if (!isNaN(rawIdx) && rawIdx >= 0) askedIdx = Math.floor(rawIdx);
      }
      askedEventID = extractQueryEventParams(sp).eventID;
    } catch (e) { asked = 0; askedIdx = -1; askedStep = -1; askedEventID = ""; }
    if (askedStep >= 0) {
      return {index: Math.min(frames.length - 1, askedStep), tail: false, focusScroll: focusMode === "question", focusMode: focusMode};
    }
    if (askedIdx >= 0) {
      return {index: Math.min(frames.length - 1, askedIdx), tail: false, focusScroll: focusMode === "question", focusMode: focusMode};
    }
    if (asked) {
      for (var n = 0; n < frames.length; n++) if (frames[n].kind === "frame" && frames[n].seq === asked) return {index: n, tail: false, focusScroll: focusMode === "question", focusMode: focusMode};
      for (var m = 0; m < frames.length; m++) if (frames[m].seq === asked) return {index: m, tail: false, focusScroll: focusMode === "question", focusMode: focusMode};
    }
    if (askedEventID) {
      var evIdx = findFrameIndexByEventID(askedEventID);
      if (evIdx >= 0) return {index: evIdx, tail: false, focusScroll: true, focusMode: focusMode};
    }
    if (focusMode === "question") {
      var qIdx = findWaitingQuestionFrameIndex();
      if (qIdx >= 0) return {index: qIdx, tail: false, focusScroll: true, focusMode: "question"};
      return {index: lastAllowedOpeningIndex(), tail: true, focusScroll: true, focusMode: "question"};
    }
    if (activeTerms.length) {
      for (var s = 0; s < frames.length; s++) {
        if (matchedFrames[s]) return {index: s, tail: false, focusScroll: false, focusMode: ""};
      }
    }
    return {index: lastAllowedOpeningIndex(), tail: !activeTerms.length, focusScroll: false, focusMode: ""};
  }
  function openingIndex() {
    return resolveOpeningTarget().index;
  }
  function pulseJumpHighlight(el) {
    if (!el || !el.classList) return;
    if (jumpHighlightTimer) {
      clearTimeout(jumpHighlightTimer);
      jumpHighlightTimer = null;
    }
    if (jumpHighlightEl && jumpHighlightEl !== el && jumpHighlightEl.classList) {
      jumpHighlightEl.classList.remove("is-jump-highlight");
    }
    el.classList.remove("is-jump-highlight");
    try { void el.offsetWidth; } catch (e) {}
    el.classList.add("is-jump-highlight");
    jumpHighlightEl = el;
    jumpHighlightTimer = setTimeout(function () {
      if (jumpHighlightEl && jumpHighlightEl.classList) {
        jumpHighlightEl.classList.remove("is-jump-highlight");
      }
      jumpHighlightEl = null;
      jumpHighlightTimer = null;
    }, 1800);
  }
  function ensureChildFullyVisibleInContainer(container, child) {
    if (!container || !child) return;
    var cRect = container.getBoundingClientRect();
    var eRect = child.getBoundingClientRect();
    if (!cRect.height) return;
    var relTop = eRect.top - cRect.top + container.scrollTop;
    var relBottom = relTop + eRect.height;
    var target = container.scrollTop;
    if (eRect.height >= cRect.height - 16) {
      target = Math.max(0, relTop - 8);
    } else if (relBottom > container.scrollTop + cRect.height - 10) {
      target = Math.max(0, relBottom - cRect.height + 14);
    } else if (relTop < container.scrollTop + 8) {
      target = Math.max(0, relTop - 10);
    }
    var maxScroll = Math.max(0, container.scrollHeight - container.clientHeight);
    if (target > maxScroll) target = maxScroll;
    if (Math.abs(container.scrollTop - target) >= 1) {
      container.scrollTop = target;
    }
  }
  function scrollFocusedStepIntoView(focusMode) {
    var mode = focusMode || lastOpeningFocusMode || "";
    var reducedMotion = false;
    try {
      reducedMotion = !!(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
    } catch (e) {}
    var behavior = reducedMotion ? "auto" : "smooth";
    var uqWrap = document.getElementById("user-questions-wrap");
    if (mode === "question" && hasPendingInteractiveUserQuestion() && uqWrap && !uqWrap.hidden) {
      if (typeof uqWrap.scrollIntoView === "function") {
        uqWrap.scrollIntoView({ behavior: behavior, block: "center" });
      }
      pulseJumpHighlight(uqWrap.querySelector(".uq-card") || uqWrap);
      return true;
    }
    var targetEl = null;
    var innerScroll = null;
    if (frames.length) {
      var curFrame = frames[index];
      var fKey = curFrame ? frameIdentity(curFrame) : "";
      if (fKey) {
        var expandedNow = false;
        if (collapsedCtxEvents && collapsedCtxEvents[fKey]) {
          delete collapsedCtxEvents[fKey];
          ctxDirty = true;
          expandedNow = true;
        }
        if (collapsedTextEvents && collapsedTextEvents[fKey]) {
          delete collapsedTextEvents[fKey];
          textDirty = true;
          expandedNow = true;
        }
        if (expandedNow) refreshActiveModeViews();
      }
      if (viewMode === "context") {
        syncContextView();
        innerScroll = contextScrollEl;
        if (contextListEl) {
          targetEl = contextListEl.querySelector('.ctx-card[data-index="' + index + '"]');
        }
        if (!targetEl) targetEl = document.getElementById("contextview") || stageEl;
      } else if (viewMode === "raw") {
        markTextActive();
        innerScroll = document.getElementById("textlist");
        if (innerScroll) {
          targetEl = innerScroll.querySelector('.text-entry[data-index="' + index + '"]');
        }
        if (!targetEl) targetEl = document.getElementById("textview") || stageEl;
      } else {
        targetEl = stageEl;
      }
    } else if (uqWrap && !uqWrap.hidden) {
      targetEl = uqWrap;
    }
    if (!targetEl) return false;
    if (innerScroll) {
      ensureChildFullyVisibleInContainer(innerScroll, targetEl);
      var innerUpsell = targetEl.querySelector ? targetEl.querySelector('[data-ask-upsell="1"]') : null;
      if (innerUpsell) {
        ensureChildFullyVisibleInContainer(innerScroll, innerUpsell);
      }
    }
    var outerTarget = innerScroll || targetEl;
    if (outerTarget && typeof outerTarget.getBoundingClientRect === "function" && typeof window.scrollTo === "function") {
      var rect = targetEl.getBoundingClientRect();
      var vh = window.innerHeight || 760;
      var curY = window.scrollY || window.pageYOffset || 0;
      var desiredTop = Math.max(76, Math.round((vh - Math.min(rect.height, vh * 0.72)) / 2));
      var targetY = Math.max(0, Math.round(curY + rect.top - desiredTop));
      try {
        window.scrollTo({ top: targetY, behavior: behavior });
      } catch (e) {
        window.scrollTo(0, targetY);
      }
    } else if (typeof targetEl.scrollIntoView === "function") {
      targetEl.scrollIntoView({ behavior: behavior, block: "center" });
    }
    pulseJumpHighlight(targetEl);
    return true;
  }
  function scheduleScrollFocusedIntoView(focusMode) {
    var mode = focusMode || lastOpeningFocusMode || "";
    var runScroll = function () {
      if (stepDisposed) return;
      scrollFocusedStepIntoView(mode);
    };
    if (typeof requestAnimationFrame === "function") {
      requestAnimationFrame(function () {
        requestAnimationFrame(runScroll);
      });
    } else {
      setTimeout(runScroll, 0);
    }
  }
  function showOpeningTarget(opening, initialOpen) {
    var openAtTail = !!(opening && opening.tail);
    lastOpeningFocusScroll = !!(opening && opening.focusScroll);
    lastOpeningFocusMode = (opening && opening.focusMode) || "";
    show(opening.index, {
      instant: true,
      initialOpen: initialOpen,
      keepContextScroll: openAtTail && viewMode === "context",
      keepTextScroll: openAtTail && viewMode === "raw"
    });
    if (openAtTail) {
      if (viewMode === "context") scrollContextToBottom();
      else if (viewMode === "raw") scrollRawToBottom();
      syncGoLiveButton();
    }
    if (lastOpeningFocusScroll) {
      scheduleScrollFocusedIntoView(lastOpeningFocusMode);
    }
  }
  var api = {
    show: show, play: play, pause: pause, goLive: goLive, setView: setView, view: viewMode,
    screenshotsOnly: screenshotsOnly, setScreenshotsOnly: setScreenshotsOnly,
    interactionOnly: interactionOnly, setInteractionOnly: setInteractionOnly,
    errorsOnly: errorsOnly, setErrorsOnly: setErrorsOnly,
    eventFilterMode: eventFilterMode, eventFilter: eventFilter, eventFilters: eventFilters.slice(), excludedEventFilters: excludedEventFilters.slice(), setEventFilter: setEventFilter, toggleEventFilter: toggleEventFilter,
    search: function (q) { setSearchQuery(q, {jump: true, syncURL: true}); },
    nextMatch: function () { stepSearchHit(1); },
    prevMatch: function () { stepSearchHit(-1); },
    matches: function () { return searchHits.slice(); },
    index: 0, strokes: strokes, pins: pins, playing: false, live: false, saved: Promise.resolve(), opening: 0, selected: null,
    shareID: doc.share_id || "",
    stepURL: function (sIdx) {
      return buildViewerShareURL({scope: "step", stepIndex: typeof sIdx === "number" ? sIdx : index, preserveQuery: false});
    },
    runURL: function () {
      return buildViewerShareURL({scope: "run"});
    },
    hasFocusedTarget: function () { return !!lastOpeningFocusScroll; },
    scrollFocusedIntoView: function () { return scrollFocusedStepIntoView(lastOpeningFocusMode); },
    syncFromURL: function (syncOpts) {
      try {
        var rawSearch = location.search;
        var sp = new URLSearchParams(rawSearch);
        var hasStep = sp.has("step");
        var focusMode = trimStr(sp.get("focus") || "").toLowerCase();
        var parsedEv = extractQueryEventParams(sp);
        var hasDirectTarget = hasStep || sp.has("index") || sp.has("frame") || !!parsedEv.eventID || focusMode === "question";
        stepPinnedInURL = false;
        hasExplicitEventTarget = !!(parsedEv.eventID || focusMode === "question");
        pendingTargetEventID = parsedEv.eventID || "";
        pendingFocusQuestion = focusMode === "question";
        var rv = normalizeViewMode(sp.get("view")) || defaultViewMode;
        if (rv !== viewMode) setView(rv);
        var nextShots = !hasDirectTarget && sp.get("screenshots") === "1";
        var nextInt = !hasDirectTarget && sp.get("interaction") === "1";
        var nextErr = !hasDirectTarget && (sp.get("errors") === "1" || sp.get("has_errors") === "1" || sp.get("with_errors") === "1");
        if (nextErr) nextShots = false;
        var topChanged = (nextShots !== screenshotsOnly) || (nextInt !== interactionOnly) || (nextErr !== errorsOnly);
        if (topChanged) {
          screenshotsOnly = nextShots;
          interactionOnly = nextInt;
          errorsOnly = nextErr;
          api.screenshotsOnly = screenshotsOnly;
          api.interactionOnly = interactionOnly;
          api.errorsOnly = errorsOnly;
        }
        var nextSpec = (!hasDirectTarget && parsedEv.filterValues.length)
          ? parseEventFilterSpec(parsedEv.filterValues)
          : {mode: "all", keys: []};
        var prevEvSig = currentEventFilterSignature();
        setEventFilterState(nextSpec.mode, nextSpec.keys);
        var evChanged = prevEvSig !== currentEventFilterSignature();
        if (hasDirectTarget && stripReplayFilterParams(sp, true)) {
          replaceViewerSearch(sp);
        }
        if (topChanged || evChanged) {
          syncTopFiltersUI();
          updateModeSummary();
          renderEventFilters();
          refreshActiveModeViews();
        }
        stepPinnedInURL = hasStep;
        if (hasStep) hadExplicitStepQueryParam = true;
        if (frames.length) {
          if (parsedEv.eventID) {
            var evIdx = findFrameIndexByEventID(parsedEv.eventID);
            if (evIdx >= 0) {
              pendingTargetEventID = "";
              pendingFocusQuestion = false;
            }
          } else if (pendingFocusQuestion) {
            var fqIdx = findWaitingQuestionFrameIndex();
            if (fqIdx >= 0) {
              if (!parsedEv.filterValues.length && ensureFrameVisibleInEventFilter(fqIdx)) {
                renderEventFilters();
                refreshActiveModeViews();
              }
              pendingFocusQuestion = false;
            }
          }
          var opening = resolveOpeningTarget(rawSearch);
          if (syncOpts && syncOpts.scrollIntoView) opening.focusScroll = true;
          index = opening.index;
          showOpeningTarget(opening, !hasStep);
        } else {
          renderUserQuestions();
          if (focusMode === "question" || (syncOpts && syncOpts.scrollIntoView)) {
            lastOpeningFocusScroll = true;
            lastOpeningFocusMode = focusMode;
            scheduleScrollFocusedIntoView(focusMode);
          }
          syncTopbarSteplink();
        }
      } catch (e) {}
    },
    commentSelection: function (commentText) { return commitTextSelectionPin(commentText, resolveTextSelectionContext()); },
    contextVirtualState: function () {
      return {
        active: ctxVirtualActive,
        total: ctxItems.length,
        mounted: ctxVirtualActive ? Math.max(0, ctxMountEnd - ctxMountStart) : ctxItems.length,
        start: ctxVirtualActive ? ctxMountStart : 0,
        end: ctxVirtualActive ? ctxMountEnd : ctxItems.length
      };
    },
    toolGraph: function () {
      return {
        visible: !!(toolGraphSecEl && !toolGraphSecEl.hidden),
        filter: toolGraphFilter,
        selectedKey: toolGraphSelectedKey,
        totalCalls: toolGraphModel ? toolGraphModel.totalCalls : 0,
        totalErrors: toolGraphModel ? toolGraphModel.totalErrors : 0,
        surfaceCounts: toolGraphModel ? Object.assign({}, toolGraphModel.surfaceCounts) : {},
        nodes: toolGraphModel ? toolGraphModel.nodes.map(function (n) {
          return {key: n.key, surface: n.surface, tag: n.tag, label: n.label, fullName: n.fullName, calls: n.calls, errCount: n.errCount, moments: n.moments.slice()};
        }) : [],
        edges: toolGraphModel ? toolGraphModel.edges.map(function (e) {
          return {from: e.from, to: e.to, count: e.count, coupled: e.coupled};
        }) : []
      };
    },
    box: function (i) { return strokeBox(strokes[i]); }
  };
  window.__step = api;
  listenGlobal(window, "popstate", function () {
    if (doc && doc.share_id && location.pathname === "/s/" + doc.share_id) {
      api.syncFromURL();
    }
  });
  updateModeSummary();
  renderPromptSurface();
  renderEventFilters();
  if (textQuery) rebuildSearch({jump: false, syncURL: false});
  if ((textQuery || viewMode === "raw") && doc.events_deferred) ensureAllEventsHydrated();
  if (frames.length) {
    if (viewMode === "raw") renderTextView();
    else textDirty = true;
    if (viewMode === "preview") renderPreviewView();
  } else if ((interactionOnly && (promptHasInteraction() || stepCommentsList().length)) || (errorsOnly && hasStepOutcomeOnlyError())) {
    syncViewVisibility();
    if (viewMode === "raw") renderTextView();
    else {
      textDirty = true;
      if (viewMode === "context") renderContextView();
      else if (viewMode === "preview") renderPreviewView();
    }
  } else if (viewMode === "preview" && (doc.prompt || stepCommentsList().length)) {
    renderPreviewView();
  }
  if (!frames.length) {
    renderChips(null);
    meta(null);
    renderAgentNote(null);
  }
  drawJourney();
  renderThread();
  renderToolGraph();
  (  function setupIdentity() {
    var account = document.getElementById("account");
    if (account && !doc.viewer) {
      account.classList.add("public-account-cta");
      account.textContent = "";
      var slot = document.createElement("div");
      slot.id = "signin";
      slot.className = "public-cta-group";
      var loginLink = document.createElement("a");
      loginLink.className = "ghost btn btn-sm";
      loginLink.href = "/auth/start?next=" + encodeURIComponent("/s/" + doc.share_id + (location.search || ""));
      loginLink.textContent = "Sign in";
      var startLink = document.createElement("a");
      startLink.className = "btn btn-sm public-start-free";
      startLink.href = "/auth/start";
      startLink.textContent = "Start free";
      slot.appendChild(loginLink);
      slot.appendChild(startLink);
      account.appendChild(slot);
    }
    var pubBanner = document.getElementById("public-demo-banner");
    var pubDismiss = document.getElementById("public-demo-dismiss");
    if (pubBanner) {
      try {
        if (sessionStorage.getItem("23step_public_banner_dismissed") === "1") {
          pubBanner.hidden = true;
        }
      } catch (e) {}
      if (pubDismiss) {
        pubDismiss.addEventListener("click", function () {
          pubBanner.hidden = true;
          try { sessionStorage.setItem("23step_public_banner_dismissed", "1"); } catch (e) {}
        });
      }
    }
    var vis = document.getElementById("visibility");
    var disc = document.getElementById("discoverability");
    var visCtrlWrap = document.getElementById("vis-ctrl-wrap");
    if (vis && disc) {
      vis.value = doc.visibility || "private";
      disc.value = doc.discoverability || "hidden";
      vis.disabled = !doc.can_manage;
      disc.disabled = !doc.can_manage;
      if (!doc.can_manage) {
        if (disc.parentElement) disc.parentElement.hidden = true;
        if (vis.parentElement) vis.parentElement.classList.add("is-readonly");
        if (!doc.viewer && visCtrlWrap) visCtrlWrap.hidden = true;
      }
      var visRanks = {private: 0, squad: 1, team: 2, org: 3, public: 4};
      var discRanks = {hidden: 0, squad: 1, team: 2, org: 3};
      function clampDiscValue(v, d) {
        var vr = visRanks[v] || 0;
        var dr = discRanks[d] || 0;
        if (dr <= vr) return d;
        if (vr >= 2) return "team";
        if (vr === 1) return "squad";
        return "hidden";
      }
      function syncDisc() {
        var vr = visRanks[vis.value] || 0;
        var opts = disc.querySelectorAll("option");
        for (var i = 0; i < opts.length; i++) {
          var o = opts[i];
          o.disabled = (discRanks[o.value] || 0) > vr;
        }
        disc.value = clampDiscValue(vis.value, disc.value);
      }
      syncDisc();
      var visLabels = {private: "Private", squad: "Squad only", team: "Team only", org: "Org only", public: "Public"};
      var sessVisWrap = document.getElementById("vis-ctrl-wrap");
      var sessVisPop = document.getElementById("session-vis-pop");
      var sessVisMsg = document.getElementById("session-vis-pop-msg");
      var sessVisApply = document.getElementById("session-vis-apply");
      var sessVisSkip = document.getElementById("session-vis-skip");
      function recomputeLocalSessionAccess() {
        var arr = doc.session || [];
        if (!arr.length) {
          doc.session_visibility = doc.visibility || "private";
          doc.session_discoverability = doc.discoverability || "hidden";
          doc.session_mixed_visibility = false;
          return;
        }
        var seen = {};
        var seenCount = 0;
        var latestVis = doc.visibility || "private";
        var latestDisc = doc.discoverability || "hidden";
        for (var i = 0; i < arr.length; i++) {
          if (arr[i].current) {
            arr[i].visibility = doc.visibility || "private";
            arr[i].discoverability = doc.discoverability || "hidden";
          }
          var rv = arr[i].visibility || "private";
          var rd = arr[i].discoverability || "hidden";
          if (!seen[rv]) { seen[rv] = true; seenCount++; }
          if (!arr[i].is_background || i === 0) {
            latestVis = rv;
            latestDisc = rd;
          }
        }
        doc.session_visibility = latestVis;
        doc.session_discoverability = latestDisc;
        doc.session_mixed_visibility = seenCount > 1;
      }
      function closeSessVisPop() {
        if (sessVisPop) sessVisPop.hidden = true;
      }
      function promptApplyVisToSession(nextVis) {
        if (!sessVisPop || !sessVisMsg) return;
        var arr = doc.session || [];
        var hasSession = !!(doc.session_id || arr.length > 1);
        if (!hasSession) return;
        var totalRuns = Math.max(doc.session_run_count || 0, arr.length);
        var lbl = visLabels[nextVis] || nextVis;
        if (totalRuns > 1) {
          var sName = doc.session_title ? ('"' + doc.session_title + '"') : "this session";
          sessVisMsg.textContent = 'Apply "' + lbl + '" visibility to all ' + totalRuns + ' runs in ' + sName + '?';
        } else {
          sessVisMsg.textContent = 'Apply "' + lbl + '" visibility to this entire session (including future runs)?';
        }
        if (sessVisApply) {
          sessVisApply.disabled = false;
          sessVisApply.textContent = "Apply to session";
        }
        if (sessVisSkip) sessVisSkip.disabled = false;
        sessVisPop.removeAttribute("data-applied");
        sessVisPop.hidden = false;
      }
      if (sessVisSkip) {
        sessVisSkip.addEventListener("click", closeSessVisPop);
      }
      if (sessVisApply) {
        sessVisApply.addEventListener("click", function () {
          if (!doc.can_manage) return;
          var targetVis = doc.visibility || vis.value || "private";
          var targetDisc = doc.discoverability || disc.value || "hidden";
          sessVisApply.disabled = true;
          sessVisApply.textContent = "Applying…";
          if (sessVisSkip) sessVisSkip.disabled = true;
          fetch("/s/" + doc.share_id, {
            method: "PATCH",
            headers: {"Content-Type": "application/json"},
            body: JSON.stringify({visibility: targetVis, discoverability: targetDisc, apply_to_session: true})
          }).then(function (r) {
            if (!r.ok) {
              sessVisApply.disabled = false;
              sessVisApply.textContent = "Apply to session";
              if (sessVisSkip) sessVisSkip.disabled = false;
              return;
            }
            notifyStepMutation();
            var arr = doc.session || [];
            for (var i = 0; i < arr.length; i++) {
              arr[i].visibility = targetVis;
              arr[i].discoverability = targetDisc;
            }
            doc.session_visibility = targetVis;
            doc.session_discoverability = targetDisc;
            doc.session_mixed_visibility = false;
            if (sessVisPop) sessVisPop.setAttribute("data-applied", "true");
            sessVisMsg.textContent = "Applied \"" + (visLabels[targetVis] || targetVis) + "\" to session.";
            sessVisApply.textContent = "Applied";
            setTimeout(closeSessVisPop, 650);
          }).catch(function () {
            sessVisApply.disabled = false;
            sessVisApply.textContent = "Apply to session";
            if (sessVisSkip) sessVisSkip.disabled = false;
          });
        });
      }
      listenGlobal(document, "mousedown", function (ev) {
        if (!sessVisPop || sessVisPop.hidden) return;
        if (sessVisWrap && sessVisWrap.contains(ev.target)) return;
        closeSessVisPop();
      });
      listenGlobal(document, "keydown", function (ev) {
        if (ev.key === "Escape" && sessVisPop && !sessVisPop.hidden) {
          closeSessVisPop();
        }
      });
      vis.addEventListener("change", function () {
        if (!doc.can_manage) return;
        var next = vis.value;
        syncDisc();
        fetch("/s/" + doc.share_id, {method: "PATCH", headers: {"Content-Type": "application/json"}, body: JSON.stringify({visibility: next})}).then(function (r) {
          if (!r.ok) { vis.value = doc.visibility || "private"; disc.value = doc.discoverability || "hidden"; syncDisc(); return; }
          notifyStepMutation();
          doc.visibility = next;
          doc.discoverability = clampDiscValue(next, doc.discoverability || "hidden");
          disc.value = doc.discoverability;
          syncDisc();
          recomputeLocalSessionAccess();
          promptApplyVisToSession(next);
        });
      });
      disc.addEventListener("change", function () {
        if (!doc.can_manage) return;
        var next = disc.value;
        fetch("/s/" + doc.share_id, {method: "PATCH", headers: {"Content-Type": "application/json"}, body: JSON.stringify({discoverability: next})}).then(function (r) {
          if (!r.ok) { disc.value = doc.discoverability || "hidden"; return; }
          notifyStepMutation();
          doc.discoverability = next;
          recomputeLocalSessionAccess();
        });
      });
    }
    if (!doc.can_write) {
      document.querySelectorAll(".write-control").forEach(function (el) { el.hidden = true; });
    }
    syncLiveCommentUI();
    function submitStepComment() {
      if (!doc.can_write) return;
      var threadTextEl = document.getElementById("threadtext");
      if (!threadTextEl) return;
      var text = threadTextEl.value.replace(/^\s+|\s+$/g, "");
      if (!text) return;
      fetch("/s/" + doc.share_id + "/comments", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({text: text})}).then(function (r) { return r.json(); }).then(function (body) {
        if (body && body.comments) {
          notifyStepMutation();
          doc.comments = body.comments;
          threadTextEl.value = "";
          syncViewVisibility();
          updateModeSummary();
          renderEventFilters();
          refreshActiveModeViews();
          if (activeTerms.length) rebuildSearch({jump: false, syncURL: false});
          else renderThread();
        }
      });
    }
    var threadAddBtn = document.getElementById("threadadd");
    var threadTextInput = document.getElementById("threadtext");
    if (threadAddBtn) threadAddBtn.addEventListener("click", submitStepComment);
    if (threadTextInput) {
      threadTextInput.addEventListener("keydown", function (ev) {
        if (ev.key === "Enter" && (ev.metaKey || ev.ctrlKey)) {
          ev.preventDefault();
          submitStepComment();
        }
      });
    }
  })();
  renderThread();
  renderUserQuestions();
  if (frames.length) {
    var opening = resolveOpeningTarget();
    api.opening = opening.index;
    syncViewVisibility();
    showOpeningTarget(opening, true);
    if (activeTerms.length && searchFocusTarget) {
      if (searchFocusTarget.type === "moment") scrollFocusedSearchHitIntoList(searchFocusTarget, false);
      else syncActiveSearchMarks();
    }
  } else {
    syncViewVisibility();
    renderPins();
    syncDeleteBtn();
    refreshPlay();
    var empty = document.getElementById("empty");
    var stage = document.getElementById("stage");
    if (empty) empty.hidden = !!(viewMode === "preview" && doc.prompt);
    if (stage) stage.hidden = true;
    fit();
    if (pendingFocusQuestion) {
      lastOpeningFocusScroll = true;
      lastOpeningFocusMode = "question";
      scheduleScrollFocusedIntoView("question");
    }
  }
  listenGlobal(window, "resize", fit);
  if (window.ResizeObserver && stageEl) {
    var fitQueued = false;
    trackObserver(new ResizeObserver(function () {
      if (fitQueued) return;
      fitQueued = true;
      requestAnimationFrame(function () { fitQueued = false; if (!stepDisposed) fit(); });
    })).observe(stageEl);
  }

  // Active-tab live step updates via window.__step23Live + lightweight /s/{id}.json?delta=1 fetches.
  // Browser tabs never hold open SSE EventSource connections and pause all polling when hidden.
  (function setupStepLiveSync() {
    if (doc.finalized) return;

    var syncBusy = false;
    var syncQueued = false;
    var pendingLiveDoc = null;
    var deferredApplyTimer = null;
    var unsubShared = null;
    var stepPollTimer = null;
    var stepSyncAbort = null;
    var perStepPollMode = false;
    var dirtyWhileHidden = false;
    var lastAgentSig = "";
    var composerEl = document.getElementById("composer");

    function isStepTabActive() {
      return typeof document !== "undefined" && document.visibilityState !== "hidden";
    }

    function isUserAnnotatingLive() {
      return !!(
        drawing ||
        drag ||
        pinAt ||
        activeInlinePop ||
        isFocusedInUserQuestions() ||
        (composerEl && !composerEl.hidden) ||
        (textSelPopEl && !textSelPopEl.hidden) ||
        (expiresPop && !expiresPop.hidden)
      );
    }

    function scheduleDeferredApply() {
      if (deferredApplyTimer) return;
      deferredApplyTimer = setTimeout(function () {
        deferredApplyTimer = null;
        if (!pendingLiveDoc) return;
        if (isUserAnnotatingLive()) {
          scheduleDeferredApply();
          return;
        }
        var next = pendingLiveDoc;
        pendingLiveDoc = null;
        applyLiveStepDoc(next);
      }, 300);
    }

    function applyLiveStepDoc(nextDoc) {
      if (!nextDoc || typeof nextDoc !== "object") return;
      if (isUserAnnotatingLive()) {
        pendingLiveDoc = nextDoc;
        scheduleDeferredApply();
        return;
      }
      pendingLiveDoc = null;

      var prevWinX = window.scrollX || window.pageXOffset || 0;
      var prevWinY = window.scrollY || window.pageYOffset || 0;
      var textListEl = document.getElementById("textlist");
      var liveTxtSnap = (viewMode === "raw" && frames.length > 0) ? captureScrollState(textListEl, ".text-entry") : null;
      var liveCtxSnap = (viewMode === "context" && frames.length > 0) ? captureScrollState(contextScrollEl, ".ctx-card") : null;

      var wasEmpty = frames.length === 0;
      var prevFilterActive = hasActiveStageFilter();
      var prevLastAllowed = prevFilterActive ? nextAllowedIndex(frames.length, -1) : (frames.length - 1);
      var wasAtTail = wasEmpty || (prevFilterActive && prevLastAllowed < 0) || (prevLastAllowed >= 0 ? index >= prevLastAllowed : index >= frames.length - 1);
      var prevKey = frames[index] ? frameIdentity(frames[index]) : "";
      var userReadingStageCard = !wasEmpty && (
        stageExpanded ||
        (term && !term.hidden && term.scrollTop > 2) ||
        (traceBox && !traceBox.hidden && traceBox.scrollTop > 2) ||
        dirty
      );

      doc = nextDoc;
      if (doc.prompt_annotations) {
        promptAnn = cloneAnnotationObj(doc.prompt_annotations, 0);
      }
      multi = (doc.branches || []).length > 1;
      buildStepFrames();
      defaultViewMode = getDefaultViewMode();

      imageCount = 0;
      frames.forEach(function (f) { if (f.kind === "frame" && f.image_url) imageCount++; });
      scrub.max = Math.max(0, frames.length - 1);

      renderPrompt();
      renderPromptSurface();
      renderUserQuestions();
      renderStepFollowUp();
      renderExpires();
      initStepStatus();
      renderThread();
      if (!frames.length) {
        renderPins();
        refreshPlay();
      }
      rebuildMarkers();
      updateModeSummary();
      drawJourney();
      renderToolGraph();

      if (frames.length) {
        var emptyEl = document.getElementById("empty");
        if (emptyEl) emptyEl.hidden = true;
        syncViewVisibility();
        ctxDirty = true;
        previewDirty = true;
        textDirty = true;
        if (activeTerms.length) {
          renderEventFilters();
          rebuildSearch({jump: false, syncURL: false, liveSync: true});
        } else {
          renderEventFilters();
          if (viewMode === "raw") renderTextView({reuse: true});
          else if (viewMode === "context") renderContextView({scrollSnap: liveCtxSnap});
          else if (viewMode === "preview") renderPreviewView();
        }
        var targetIdx = index;
        var nextLastAllowed = hasActiveStageFilter() ? nextAllowedIndex(frames.length, -1) : (frames.length - 1);
        var pendingEvIdx = pendingTargetEventID ? findFrameIndexByEventID(pendingTargetEventID) : -1;
        var resolvedPendingFocus = false;
        if (pendingEvIdx >= 0) {
          if (ensureFrameVisibleInEventFilter(pendingEvIdx)) {
            renderEventFilters();
            refreshActiveModeViews();
          }
          pendingTargetEventID = "";
          pendingFocusQuestion = false;
          resolvedPendingFocus = true;
          targetIdx = pendingEvIdx;
        } else if (pendingFocusQuestion) {
          var liveQIdx = findWaitingQuestionFrameIndex();
          if (liveQIdx >= 0) {
            if (ensureFrameVisibleInEventFilter(liveQIdx)) {
              renderEventFilters();
              refreshActiveModeViews();
            }
            pendingFocusQuestion = false;
            resolvedPendingFocus = true;
            targetIdx = liveQIdx;
          }
        }
        if (!resolvedPendingFocus) {
          if (wasEmpty) {
            targetIdx = nextLastAllowed >= 0 ? nextLastAllowed : (frames.length - 1);
          } else if (wasAtTail && !playing && !userReadingStageCard && !hasExplicitEventTarget) {
            targetIdx = nextLastAllowed >= 0 ? nextLastAllowed : (frames.length - 1);
          } else if (prevKey) {
            for (var k = 0; k < frames.length; k++) {
              if (frameIdentity(frames[k]) === prevKey) {
                targetIdx = k;
                break;
              }
            }
          }
        }
        if (targetIdx >= frames.length) targetIdx = frames.length - 1;
        if (targetIdx < 0) targetIdx = 0;
        if (hasActiveStageFilter() && !momentMatchesPlayerFilter(targetIdx) && nextLastAllowed >= 0) {
          var nearLive = nearestAllowedMomentIndex(targetIdx);
          if (nearLive >= 0) targetIdx = nearLive;
        }
        if (playing && hasActiveStageFilter() && nextLastAllowed < 0) {
          pause();
        }
        var staysOnSameMoment = !!(prevKey && frames[targetIdx] && frameIdentity(frames[targetIdx]) === prevKey);
        if (!playing) {
          show(targetIdx, {
            instant: true,
            keepTextScroll: true,
            keepContextScroll: true,
            liveSync: true,
            sameMoment: staysOnSameMoment
          });
        } else {
          index = targetIdx;
          api.index = index;
          syncScrubReadout();
          markTextActive({keepTextScroll: true});
          syncContextView({keepContextScroll: true});
          syncPreviewView();
          syncMarkerCurrent();
          drawJourney();
          syncToolGraphCurrent();
          kickPreload(index);
        }
        if (liveTxtSnap && viewMode === "raw" && !resolvedPendingFocus) {
          restoreScrollState(textListEl, ".text-entry", liveTxtSnap);
        }
        if (liveCtxSnap && viewMode === "context" && !resolvedPendingFocus) {
          restoreCtxScrollState(liveCtxSnap);
        }
        renderUserQuestions();
        if (resolvedPendingFocus) {
          lastOpeningFocusScroll = true;
          scheduleScrollFocusedIntoView(lastOpeningFocusMode);
        }
      } else {
        renderAgentNote(null, {preserveOpen: true});
      }
      syncGoLiveButton();

      if ((window.scrollX || window.pageXOffset || 0) !== prevWinX || (window.scrollY || window.pageYOffset || 0) !== prevWinY) {
        window.scrollTo(prevWinX, prevWinY);
      }

      if (doc.finalized) {
        teardownStepLiveSync();
      }
    }

    var deltaStats = {deltaFetches: 0, fullFetches: 0, sseDeltas: 0, sseDocs: 0, lastBytes: 0};
    window.__step23LiveDeltaStats = deltaStats;

    function utf8ByteLen(s) {
      if (!s) return 0;
      var str = String(s);
      var n = 0;
      for (var i = 0; i < str.length; i++) {
        var c = str.charCodeAt(i);
        if (c < 0x80) n += 1;
        else if (c < 0x800) n += 2;
        else if (c >= 0xd800 && c <= 0xdbff && i + 1 < str.length) {
          var c2 = str.charCodeAt(i + 1);
          if (c2 >= 0xdc00 && c2 <= 0xdfff) { n += 4; i++; }
          else n += 3;
        } else {
          n += 3;
        }
      }
      return n;
    }

    function fnv1aByte(h, b) {
      return Math.imul(h ^ (b & 0xff), 0x01000193) >>> 0;
    }

    function fnv1aASCII(h, s, limit) {
      if (!s) return h;
      var str = String(s);
      var fed = 0;
      for (var i = 0; i < str.length; i++) {
        var c = str.charCodeAt(i);
        if (c < 128) {
          h = fnv1aByte(h, c);
          fed++;
          if (limit > 0 && fed >= limit) break;
        }
      }
      return h;
    }

    function syncLocalAnnotationsToDoc(baseDoc) {
      if (!baseDoc || !Array.isArray(frames)) return;
      var frameMap = Object.create(null);
      var cmdMap = Object.create(null);
      var evMap = Object.create(null);
      for (var i = 0; i < frames.length; i++) {
        var m = frames[i];
        if (!m || !m.annotations || !(m.annotations.version > 0)) continue;
        if (m.kind === "frame") {
          frameMap[(m.branch || "main") + ":" + (m.seq || 0)] = m.annotations;
        } else if (m.kind === "command") {
          cmdMap[(m.branch || "main") + ":" + (m.seq || 0)] = m.annotations;
        } else if (m.kind === "telemetry" && m.event_id) {
          evMap[m.event_id] = m.annotations;
        }
      }
      var dfs = baseDoc.frames || [];
      for (var fi = 0; fi < dfs.length; fi++) {
        var df = dfs[fi];
        if (!df) continue;
        var fa = frameMap[(df.branch || "main") + ":" + (df.seq || 0)];
        if (fa && fa.version > ((df.annotations && df.annotations.version) || 0)) {
          df.annotations = cloneAnnotationObj(fa, df.seq);
        }
      }
      var dcs = baseDoc.commands || [];
      for (var ci = 0; ci < dcs.length; ci++) {
        var dc = dcs[ci];
        if (!dc) continue;
        var ca = cmdMap[(dc.branch || "main") + ":" + (dc.seq || 0)];
        if (ca && ca.version > ((dc.annotations && dc.annotations.version) || 0)) {
          dc.annotations = cloneAnnotationObj(ca, dc.seq);
        }
      }
      var des = baseDoc.events || [];
      for (var ei = 0; ei < des.length; ei++) {
        var de = des[ei];
        if (!de || !de.id) continue;
        var ea = evMap[de.id];
        if (ea && ea.version > ((de.annotations && de.annotations.version) || 0)) {
          de.annotations = cloneAnnotationObj(ea, 0);
        }
      }
      if (promptAnn && promptAnn.version > ((baseDoc.prompt_annotations && baseDoc.prompt_annotations.version) || 0)) {
        baseDoc.prompt_annotations = cloneAnnotationObj(promptAnn, 0);
      }
    }

    function computeStepPrefixDigest(d) {
      var fs = (d && d.frames) || [];
      var cs = (d && d.commands) || [];
      var es = (d && d.events) || [];
      var fc = fs.length, cc = cs.length, ec = es.length;
      var h = 0x811c9dc5;
      h = fnv1aASCII(h, "v1|" + fc + "|" + cc + "|" + ec + "\n", 0);
      for (var i = 0; i < fc; i++) {
        var f = fs[i] || {};
        var br = f.branch || "main";
        var fAnnVer = (f.annotations && f.annotations.version) || 0;
        var idSeq = f.identical_to_seq || 0;
        var desc = f.description || "";
        h = fnv1aASCII(h, "F|" + (f.seq || 0) + "|", 0);
        h = fnv1aASCII(h, br, 64);
        h = fnv1aASCII(h, "|" + fAnnVer + "|" + idSeq + "|" + utf8ByteLen(desc) + "|", 0);
        h = fnv1aASCII(h, desc, 64);
        h = fnv1aByte(h, 10);
      }
      for (var j = 0; j < cc; j++) {
        var c = cs[j] || {};
        var cbr = c.branch || "main";
        var exitStr = c.exit_code == null ? "_" : String(c.exit_code);
        var durStr = c.duration_ms == null ? "_" : String(c.duration_ms);
        var cAnnVer = (c.annotations && c.annotations.version) || 0;
        var cNote = c.description || "";
        h = fnv1aASCII(h, "C|" + (c.seq || 0) + "|", 0);
        h = fnv1aASCII(h, cbr, 64);
        h = fnv1aASCII(h, "|" + exitStr + "|" + durStr + "|" + cAnnVer + "|" + utf8ByteLen(cNote) + "|", 0);
        h = fnv1aASCII(h, cNote, 64);
        h = fnv1aByte(h, 10);
      }
      for (var k = 0; k < ec; k++) {
        var ev = es[k] || {};
        var eAnnVer = (ev.annotations && ev.annotations.version) || 0;
        var txt = ev.text || "";
        var args = ev.args || "";
        var res = ev.result || "";
        h = fnv1aASCII(h, "E|", 0);
        h = fnv1aASCII(h, ev.id || "", 96);
        h = fnv1aByte(h, 124);
        h = fnv1aASCII(h, ev.kind || "", 32);
        h = fnv1aByte(h, 124);
        h = fnv1aASCII(h, ev.status || "", 32);
        h = fnv1aByte(h, 124);
        h = fnv1aASCII(h, ev.model || "", 64);
        var argsLen = (ev.args_deferred && ev.args_bytes > 0) ? ev.args_bytes : utf8ByteLen(args);
        var resLen = (ev.result_deferred && ev.result_bytes > 0) ? ev.result_bytes : utf8ByteLen(res);
        h = fnv1aASCII(h, "|" + (ev.duration_ms || 0) + "|" + (ev.total_tokens || 0) + "|" + eAnnVer + "|" + utf8ByteLen(txt) + "|" + argsLen + "|" + resLen + "|", 0);
        h = fnv1aASCII(h, txt, 64);
        h = fnv1aByte(h, 10);
      }
      return ("00000000" + (h >>> 0).toString(16)).slice(-8);
    }

    function buildDeltaQuery(baseDoc) {
      syncLocalAnnotationsToDoc(baseDoc);
      var fc = ((baseDoc && baseDoc.frames) || []).length;
      var cc = ((baseDoc && baseDoc.commands) || []).length;
      var ec = ((baseDoc && baseDoc.events) || []).length;
      var pdig = computeStepPrefixDigest(baseDoc);
      return "delta=1&fc=" + fc + "&cc=" + cc + "&ec=" + ec + "&pdig=" + encodeURIComponent(pdig);
    }

    function stepMetaSignature(d) {
      if (!d || typeof d !== "object") return "";
      var keys = Object.keys(d).filter(function (k) {
        return k !== "frames" && k !== "commands" && k !== "events";
      }).sort();
      var copy = {};
      for (var i = 0; i < keys.length; i++) {
        copy[keys[i]] = d[keys[i]];
      }
      try { return JSON.stringify(copy); } catch (e) { return ""; }
    }

    function isNoopStepDelta(baseDoc, payload) {
      if (!baseDoc || !payload || !payload.delta || !payload.meta) return false;
      if ((payload.append_frames || []).length > 0) return false;
      if ((payload.append_commands || []).length > 0) return false;
      if ((payload.append_events || []).length > 0) return false;
      if ((Number(payload.base_frames) || 0) !== (baseDoc.frames || []).length) return false;
      if ((Number(payload.base_commands) || 0) !== (baseDoc.commands || []).length) return false;
      if ((Number(payload.base_events) || 0) !== (baseDoc.events || []).length) return false;
      var prevSig = stepMetaSignature(baseDoc);
      var nextSig = stepMetaSignature(payload.meta);
      return prevSig !== "" && prevSig === nextSig;
    }

    function expandStepDelta(baseDoc, payload) {
      if (!payload || typeof payload !== "object") return null;
      if (!payload.delta) return payload;
      if (!baseDoc || !payload.meta) return null;
      syncLocalAnnotationsToDoc(baseDoc);
      var curFrames = baseDoc.frames || [];
      var curCommands = baseDoc.commands || [];
      var curEvents = baseDoc.events || [];
      var bf = Number(payload.base_frames) || 0;
      var bc = Number(payload.base_commands) || 0;
      var be = Number(payload.base_events) || 0;
      if (bf < 0 || bc < 0 || be < 0 || curFrames.length < bf || curCommands.length < bc || curEvents.length < be) {
        return null;
      }
      var merged = {};
      for (var mk in payload.meta) {
        if (Object.prototype.hasOwnProperty.call(payload.meta, mk)) {
          merged[mk] = payload.meta[mk];
        }
      }
      merged.frames = curFrames.slice(0, bf).concat(payload.append_frames || []);
      merged.commands = curCommands.slice(0, bc).concat(payload.append_commands || []);
      merged.events = curEvents.slice(0, be).concat(payload.append_events || []);
      return merged;
    }

    function schedulePerStepPoll(delayMs) {
      if (stepPollTimer) {
        clearTimeout(stepPollTimer);
        stepPollTimer = null;
      }
      if (!perStepPollMode || doc.finalized || !doc.share_id || !isStepTabActive()) return;
      stepPollTimer = setTimeout(function () {
        stepPollTimer = null;
        if (perStepPollMode && !doc.finalized && isStepTabActive()) {
          fetchFreshDoc(false);
        }
      }, delayMs || 900);
    }

    function startPerStepPolling() {
      if (doc.finalized || !doc.share_id) return;
      var wasPolling = perStepPollMode;
      perStepPollMode = true;
      if (!isStepTabActive()) {
        dirtyWhileHidden = true;
        return;
      }
      if (!wasPolling && !syncBusy) {
        fetchFreshDoc(false);
      } else if (!stepPollTimer && !syncBusy) {
        schedulePerStepPoll(900);
      }
    }

    function stopPerStepPolling() {
      perStepPollMode = false;
      if (stepPollTimer) {
        clearTimeout(stepPollTimer);
        stepPollTimer = null;
      }
    }

    function fetchFreshDoc(forceFull) {
      if (doc.finalized || !doc.share_id) return;
      if (!isStepTabActive()) {
        dirtyWhileHidden = true;
        return;
      }
      if (syncBusy) {
        syncQueued = true;
        return;
      }
      syncBusy = true;
      dirtyWhileHidden = false;
      var baseDoc = pendingLiveDoc || doc;
      var url = "/s/" + encodeURIComponent(doc.share_id) + ".json";
      if (!forceFull && baseDoc) {
        url += "?" + buildDeltaQuery(baseDoc);
      }
      var controller = typeof AbortController === "function" ? new AbortController() : null;
      stepSyncAbort = controller;
      fetch(url, {
        credentials: "same-origin",
        cache: "no-store",
        signal: controller ? controller.signal : undefined
      })
        .then(function (r) { return r.ok ? r.text() : null; })
        .then(function (rawText) {
          syncBusy = false;
          stepSyncAbort = null;
          if (!isStepTabActive()) {
            dirtyWhileHidden = true;
            return;
          }
          if (rawText) {
            deltaStats.lastBytes = rawText.length;
            var parsed = null;
            try { parsed = JSON.parse(rawText); } catch (e) {}
            if (parsed) {
              if (parsed.delta) {
                var curBase = pendingLiveDoc || doc;
                if (isNoopStepDelta(curBase, parsed)) {
                  deltaStats.deltaFetches++;
                } else {
                  var expanded = expandStepDelta(curBase, parsed);
                  if (expanded) {
                    deltaStats.deltaFetches++;
                    applyLiveStepDoc(expanded);
                  } else {
                    setTimeout(function () { fetchFreshDoc(true); }, 10);
                    return;
                  }
                }
              } else {
                deltaStats.fullFetches++;
                applyLiveStepDoc(parsed);
              }
            }
          }
          if (doc.finalized) {
            teardownStepLiveSync();
            return;
          }
          if (syncQueued) {
            syncQueued = false;
            setTimeout(function () { fetchFreshDoc(false); }, 180);
          } else if (perStepPollMode) {
            schedulePerStepPoll(900);
          }
        })
        .catch(function (err) {
          syncBusy = false;
          stepSyncAbort = null;
          if (err && err.name === "AbortError") return;
          if (perStepPollMode && !doc.finalized && isStepTabActive()) {
            schedulePerStepPoll(1800);
          }
        });
    }

    function handleStreamPayload(payload) {
      if (!payload || !Array.isArray(payload.agents)) return;
      var found = false;
      var knownIds = Object.create(null);
      if (doc.run_id) knownIds[doc.run_id] = true;
      var sessList = doc.session || [];
      for (var si = 0; si < sessList.length; si++) {
        if (sessList[si] && sessList[si].id) knownIds[sessList[si].id] = true;
      }
      var sigParts = [];
      for (var i = 0; i < payload.agents.length; i++) {
        var a = payload.agents[i];
        if (!a) continue;
        var isSelf = (doc.share_id && a.share_id === doc.share_id) || (doc.run_id && a.run_id === doc.run_id);
        var isLinked = !isSelf && ((a.run_id && knownIds[a.run_id]) || (a.previous_step_id && knownIds[a.previous_step_id]));
        if (isSelf) found = true;
        if (isSelf || isLinked) {
          sigParts.push([
            a.run_id, a.frame_count, a.event_count, a.command_count,
            a.total_tokens, a.error_count || 0, a.finalized, a.status,
            a.stage || "", a.activity || ""
          ].join(":"));
        }
      }
      if (typeof payload.ask_in_23step === "boolean" && canManageAskIn23step) {
        if (askIn23stepEnabled !== payload.ask_in_23step) {
          askIn23stepEnabled = payload.ask_in_23step;
          doc.ask_in_23step = payload.ask_in_23step;
          if (!payload.ask_in_23step) askUpsellJustEnabled = false;
          refreshAskUpsellUI();
        }
      }
      var pendingUQResolved = false;
      if (Array.isArray(payload.user_questions)) {
        var matchingUQs = [];
        var matchingByID = Object.create(null);
        for (var ui = 0; ui < payload.user_questions.length; ui++) {
          var uq = payload.user_questions[ui];
          if (!uq || !uq.id) continue;
          if ((doc.run_id && uq.run_id === doc.run_id) || (doc.share_id && uq.share_id === doc.share_id)) {
            matchingUQs.push(uq);
            matchingByID[uq.id] = uq;
            sigParts.push("uq:" + uq.id + ":" + (uq.status || ""));
          }
        }
        var existingUQs = Array.isArray(doc.user_questions) ? doc.user_questions : [];
        for (var ei = 0; ei < existingUQs.length; ei++) {
          var exUQ = existingUQs[ei];
          if (exUQ && exUQ.id && exUQ.status === "pending" && !matchingByID[exUQ.id]) {
            pendingUQResolved = true;
            sigParts.push("uq:resolved:" + exUQ.id);
          }
        }
        if (matchingUQs.length) {
          var curUQs = existingUQs.slice();
          var byID = Object.create(null);
          for (var ci = 0; ci < curUQs.length; ci++) {
            if (curUQs[ci] && curUQs[ci].id) byID[curUQs[ci].id] = ci;
          }
          var uqChanged = false;
          for (var mi = 0; mi < matchingUQs.length; mi++) {
            var incoming = matchingUQs[mi];
            if (byID[incoming.id] !== undefined) {
              var prev = curUQs[byID[incoming.id]];
              if (prev.status !== incoming.status) {
                curUQs[byID[incoming.id]] = incoming;
                uqChanged = true;
              }
            } else {
              curUQs.unshift(incoming);
              uqChanged = true;
            }
          }
          if (uqChanged) {
            doc.user_questions = curUQs;
            renderUserQuestions();
          }
        }
      }
      if (found && perStepPollMode) {
        stopPerStepPolling();
      }
      if (sigParts.length) {
        sigParts.sort();
        var sig = sigParts.join("||");
        if (sig !== lastAgentSig) {
          var hadPrior = lastAgentSig !== "";
          lastAgentSig = sig;
          var shouldRefresh = hadPrior || pendingUQResolved;
          if (!shouldRefresh) {
            for (var ai = 0; ai < payload.agents.length; ai++) {
              var ag = payload.agents[ai];
              if (!ag) continue;
              if ((doc.share_id && ag.share_id === doc.share_id) || (doc.run_id && ag.run_id === doc.run_id)) {
                var curTotalEntries = (doc.frames || []).length + (doc.commands || []).length + (doc.events || []).length;
                var incomingEntries = (Number(ag.frame_count) || 0) + (Number(ag.command_count) || 0) + (Number(ag.event_count) || 0);
                if (incomingEntries !== curTotalEntries || !!ag.finalized !== !!doc.finalized) shouldRefresh = true;
              } else if (ag.previous_step_id && knownIds[ag.previous_step_id] && !knownIds[ag.run_id]) {
                shouldRefresh = true;
              }
            }
          }
          if (shouldRefresh) {
            fetchFreshDoc(false);
          }
        }
      }
      if (!found && !doc.finalized) {
        startPerStepPolling();
      }
    }

    function onStepTabVisibilityOrFocus() {
      if (doc.finalized) return;
      if (!isStepTabActive()) {
        if (stepPollTimer) {
          clearTimeout(stepPollTimer);
          stepPollTimer = null;
        }
        if (stepSyncAbort) {
          try { stepSyncAbort.abort(); } catch (e) {}
          stepSyncAbort = null;
          syncBusy = false;
          dirtyWhileHidden = true;
        }
        return;
      }
      if (dirtyWhileHidden || perStepPollMode) {
        fetchFreshDoc(false);
      }
    }

    function teardownStepLiveSync() {
      if (deferredApplyTimer) {
        clearTimeout(deferredApplyTimer);
        deferredApplyTimer = null;
      }
      stopPerStepPolling();
      if (stepSyncAbort) {
        try { stepSyncAbort.abort(); } catch (e) {}
        stepSyncAbort = null;
        syncBusy = false;
      }
      pendingLiveDoc = null;
      if (unsubShared) {
        unsubShared();
        unsubShared = null;
      }
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onStepTabVisibilityOrFocus);
      }
      window.removeEventListener("focus", onStepTabVisibilityOrFocus);
    }

    stopStepLiveSyncFn = teardownStepLiveSync;

    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onStepTabVisibilityOrFocus);
    }
    window.addEventListener("focus", onStepTabVisibilityOrFocus);

    if (window.__step23Live && typeof window.__step23Live.subscribe === "function") {
      unsubShared = window.__step23Live.subscribe(handleStreamPayload);
    } else {
      startPerStepPolling();
    }

    listenGlobal(window, "pagehide", teardownStepLiveSync);
  })();

  if (window.__step23StepHooks && typeof window.__step23StepHooks.onMount === "function") {
    try { window.__step23StepHooks.onMount({ doc: doc, listenGlobal: listenGlobal }); } catch (e) {}
  }

  return function cleanupStepInstance() {
    if (stepDisposed) return;
    stepDisposed = true;
    try { pause(); } catch (e) {}
    ++playTickToken;
    preloadQueue = [];
    if (stepStatusTimer) {
      clearInterval(stepStatusTimer);
      stepStatusTimer = null;
    }
    cancelStageFullUpgrade();
    if (inlineScrollRecheckTimer) {
      clearTimeout(inlineScrollRecheckTimer);
      inlineScrollRecheckTimer = null;
    }
    if (selChangeTimer) {
      clearTimeout(selChangeTimer);
      selChangeTimer = null;
    }
    if (expiresTipHideTimer) {
      clearTimeout(expiresTipHideTimer);
      expiresTipHideTimer = null;
    }
    if (textPinHintTimer) {
      clearTimeout(textPinHintTimer);
      textPinHintTimer = null;
    }
    if (copyTimer) {
      clearTimeout(copyTimer);
      copyTimer = null;
    }
    if (copyTranscriptTimer) {
      clearTimeout(copyTranscriptTimer);
      copyTranscriptTimer = null;
    }
    closeViewerSharePop();
    if (viewerSharePop && viewerSharePop.parentNode) {
      viewerSharePop.parentNode.removeChild(viewerSharePop);
      viewerSharePop = null;
    }
    viewerShareAnchor = null;
    closeWatchtowerFlagPopover();
    if (wtFlagPop && wtFlagPop.parentNode) {
      wtFlagPop.parentNode.removeChild(wtFlagPop);
      wtFlagPop = null;
    }
    wtFlagAnchor = null;
    if (stopStepLiveSyncFn) {
      try { stopStepLiveSyncFn(); } catch (e) {}
      stopStepLiveSyncFn = null;
    }
    stopFollowUpLiveWatch();
    for (var oi = 0; oi < observerCleanups.length; oi++) {
      try { observerCleanups[oi].disconnect(); } catch (e) {}
    }
    observerCleanups = [];
    for (var gi = 0; gi < globalCleanups.length; gi++) {
      try { globalCleanups[gi](); } catch (e) {}
    }
    globalCleanups = [];
    closeSessionGraphFullscreen();
    if (sgModalOwned && sgModalEl && sgModalEl.parentNode) {
      sgModalEl.parentNode.removeChild(sgModalEl);
      sgModalEl = null;
      sgModalOwned = false;
    }
    if (document && document.body) {
      document.body.classList.remove("is-live-commentable");
    }
    if (window.__step === api) {
      window.__step = null;
    }
  };
  }

  function initStepPage() {
    var stepDataEl = document.getElementById("step-data");
    if (!stepDataEl) {
      teardownActiveStep();
      return;
    }
    if (stepDataEl === mountedStepDataEl && activeStepCleanup) {
      return;
    }
    teardownActiveStep();
    mountedStepDataEl = stepDataEl;
    activeStepCleanup = mountStepInstance(stepDataEl);
  }

  window.__step23InitStepPage = initStepPage;
  window.__step23TeardownStepPage = teardownActiveStep;
  initStepPage();
})();
