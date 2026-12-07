(function () {
  if (typeof document === "undefined" || window.__step23SupportChatReady) return;
  window.__step23SupportChatReady = true;

  var STORAGE_KEY = "step23_support_chat_v1";
  var SUPPORT_EMAIL = "support@23step.com";
  var ENDPOINT = "/api/support/chat";
  var MAX_STORED = 20;
  var MAX_INPUT = 1500;

  var state = {
    open: false,
    sending: false,
    messages: [],
    lastError: null,
    lastFailedText: "",
    coldStartTimer: null
  };

  function loadHistory() {
    try {
      var raw = sessionStorage.getItem(STORAGE_KEY);
      if (!raw) return;
      var parsed = JSON.parse(raw);
      if (!Array.isArray(parsed)) return;
      state.messages = parsed.filter(function (m) {
        return m && (m.role === "user" || m.role === "assistant") && typeof m.content === "string" && m.content.trim();
      }).slice(-MAX_STORED);
    } catch (e) {}
  }

  function saveHistory() {
    try {
      sessionStorage.setItem(STORAGE_KEY, JSON.stringify(state.messages.slice(-MAX_STORED)));
    } catch (e) {}
  }

  function defaultQuickPrompts() {
    var p = (location.pathname || "/").toLowerCase();
    if (p.indexOf("/billing") !== -1) {
      return [
        "How do shared AI credits and credit packs work?",
        "What's the difference between Free, Pro, and Team?",
        "How do I upgrade, downgrade, or cancel?"
      ];
    }
    if (p.indexOf("/marketplace") !== -1 || p.indexOf("/plugins") !== -1) {
      return [
        "How does LastLook review pull requests?",
        "Are all 1st-party plugins included in my plan?",
        "How does CodeStamp attach PR badges?"
      ];
    }
    if (p.indexOf("/brain") !== -1) {
      return [
        "What gets indexed in Shared Team Brain?",
        "How do agents query recall_memory over MCP?",
        "Does Team Brain respect step visibility?"
      ];
    }
    if (p.indexOf("/account") !== -1 || p.indexOf("/settings") !== -1) {
      return [
        "How do I sign in with OAuth 2.1 vs API keys?",
        "How do I configure PII redaction or pause a repo?",
        "My runs aren't appearing — how do I debug?"
      ];
    }
    return [
      "How do I install 23step hooks for my coding agent?",
      "What's included in the Free plan?",
      "How does LastLook review pull requests?",
      "My runs aren't appearing — how do I troubleshoot?"
    ];
  }

  function isSafeHref(href) {
    if (typeof href !== "string") return false;
    var trimmed = href.trim();
    if (!trimmed) return false;
    if (trimmed.charAt(0) === "/" && trimmed.charAt(1) !== "/") return true;
    if (/^https:\/\//i.test(trimmed)) return true;
    if (/^mailto:support@23step\.com$/i.test(trimmed)) return true;
    return false;
  }

  function appendInlineMarkdown(parent, text) {
    var re = /(\[([^\]]+)\]\(([^)\s]+)\)|`([^`]+)`|\*\*([^*]+)\*\*|(https:\/\/[^\s<>()]+)|(support@23step\.com))/g;
    var last = 0;
    var m;
    while ((m = re.exec(text)) !== null) {
      if (m.index > last) {
        parent.appendChild(document.createTextNode(text.slice(last, m.index)));
      }
      if (m[2] && m[3]) {
        if (isSafeHref(m[3])) {
          var a = document.createElement("a");
          a.href = m[3];
          a.textContent = m[2];
          if (/^https:\/\//i.test(m[3])) {
            a.target = "_blank";
            a.rel = "noopener noreferrer";
          }
          parent.appendChild(a);
        } else {
          parent.appendChild(document.createTextNode(m[2]));
        }
      } else if (m[4]) {
        var code = document.createElement("code");
        code.textContent = m[4];
        parent.appendChild(code);
      } else if (m[5]) {
        var strong = document.createElement("strong");
        strong.textContent = m[5];
        parent.appendChild(strong);
      } else if (m[6]) {
        var cleanUrl = m[6].replace(/[.,;:!?)]+$/, "");
        var trail = m[6].slice(cleanUrl.length);
        if (isSafeHref(cleanUrl)) {
          var link = document.createElement("a");
          link.href = cleanUrl;
          link.textContent = cleanUrl.replace(/^https:\/\//i, "");
          link.target = "_blank";
          link.rel = "noopener noreferrer";
          parent.appendChild(link);
          if (trail) parent.appendChild(document.createTextNode(trail));
        } else {
          parent.appendChild(document.createTextNode(m[6]));
        }
      } else if (m[7]) {
        var mail = document.createElement("a");
        mail.href = "mailto:" + SUPPORT_EMAIL;
        mail.textContent = SUPPORT_EMAIL;
        parent.appendChild(mail);
      }
      last = re.lastIndex;
    }
    if (last < text.length) {
      parent.appendChild(document.createTextNode(text.slice(last)));
    }
  }

  function renderRichText(container, text) {
    var src = String(text || "").replace(/\r\n/g, "\n");
    var fenceRe = /```([a-zA-Z0-9_-]*)\n([\s\S]*?)```/g;
    var segments = [];
    var idx = 0;
    var fm;
    while ((fm = fenceRe.exec(src)) !== null) {
      if (fm.index > idx) segments.push({ kind: "text", val: src.slice(idx, fm.index) });
      segments.push({ kind: "code", lang: fm[1] || "", val: fm[2].replace(/\n$/, "") });
      idx = fenceRe.lastIndex;
    }
    if (idx < src.length) segments.push({ kind: "text", val: src.slice(idx) });

    for (var s = 0; s < segments.length; s++) {
      var seg = segments[s];
      if (seg.kind === "code") {
        var wrap = document.createElement("div");
        wrap.className = "support-chat-codeblock";
        var pre = document.createElement("pre");
        var codeEl = document.createElement("code");
        codeEl.textContent = seg.val;
        pre.appendChild(codeEl);
        var copyBtn = document.createElement("button");
        copyBtn.type = "button";
        copyBtn.className = "support-chat-copy";
        copyBtn.textContent = "Copy";
        copyBtn.setAttribute("aria-label", "Copy command");
        (function (btn, txt) {
          btn.addEventListener("click", function () {
            if (navigator.clipboard && navigator.clipboard.writeText) {
              navigator.clipboard.writeText(txt).then(function () {
                btn.textContent = "Copied";
                setTimeout(function () { btn.textContent = "Copy"; }, 1400);
              }).catch(function () {});
            }
          });
        })(copyBtn, seg.val);
        wrap.appendChild(copyBtn);
        wrap.appendChild(pre);
        container.appendChild(wrap);
        continue;
      }

      var lines = seg.val.split("\n");
      var listEl = null;
      var paraLines = [];

      function flushPara() {
        if (!paraLines.length) return;
        var p = document.createElement("p");
        appendInlineMarkdown(p, paraLines.join(" "));
        container.appendChild(p);
        paraLines = [];
      }
      function flushList() {
        if (!listEl) return;
        container.appendChild(listEl);
        listEl = null;
      }

      for (var i = 0; i < lines.length; i++) {
        var line = lines[i].trim();
        if (!line) {
          flushPara();
          flushList();
          continue;
        }
        var bullet = line.match(/^(?:[-*•]|\d+\.)\s+(.*)$/);
        if (bullet) {
          flushPara();
          if (!listEl) listEl = document.createElement("ul");
          var li = document.createElement("li");
          appendInlineMarkdown(li, bullet[1]);
          listEl.appendChild(li);
        } else {
          flushList();
          paraLines.push(line);
        }
      }
      flushPara();
      flushList();
    }
  }

  function svgEl(tag, attrs, children) {
    var el = document.createElementNS("http://www.w3.org/2000/svg", tag);
    if (attrs) {
      for (var k in attrs) {
        if (Object.prototype.hasOwnProperty.call(attrs, k)) {
          el.setAttribute(k, attrs[k]);
        }
      }
    }
    if (children) {
      for (var i = 0; i < children.length; i++) el.appendChild(children[i]);
    }
    return el;
  }

  function buildChatIcon(size) {
    return svgEl("svg", {
      viewBox: "0 0 24 24",
      width: String(size || 18),
      height: String(size || 18),
      fill: "none",
      stroke: "currentColor",
      "stroke-width": "1.9",
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true"
    }, [
      svgEl("path", { d: "M21 11.5a8.38 8.38 0 0 1-.9 3.8 8.5 8.5 0 0 1-7.6 4.7 8.38 8.38 0 0 1-3.8-.9L3 21l1.9-5.7a8.38 8.38 0 0 1-.9-3.8 8.5 8.5 0 0 1 4.7-7.6 8.38 8.38 0 0 1 3.8-.9h.5a8.48 8.48 0 0 1 8 8v.5z" })
    ]);
  }

  function buildSendIcon() {
    return svgEl("svg", {
      viewBox: "0 0 24 24",
      width: "16",
      height: "16",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": "2",
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true"
    }, [
      svgEl("path", { d: "M22 2 11 13" }),
      svgEl("path", { d: "m22 2-7 20-4-9-9-4 20-7z" })
    ]);
  }

  var root, launcher, panel, clearBtn, closeBtn, bodyEl, form, textarea, honeypot, sendBtn;

  function mount() {
    if (!document.body || document.getElementById("step23-support-chat")) return;
    loadHistory();

    root = document.createElement("div");
    root.id = "step23-support-chat";
    root.className = "support-chat-root";
    root.setAttribute("data-support-chat", "app");

    launcher = document.createElement("button");
    launcher.type = "button";
    launcher.className = "support-chat-launcher";
    launcher.setAttribute("aria-label", "Open 23step AI support chat");
    launcher.setAttribute("aria-expanded", "false");
    launcher.setAttribute("aria-controls", "step23-support-panel");
    var dot = document.createElement("span");
    dot.className = "support-chat-dot";
    dot.setAttribute("aria-hidden", "true");
    var lbl = document.createElement("span");
    lbl.className = "support-chat-launcher-label";
    lbl.textContent = "Ask AI";
    launcher.appendChild(dot);
    launcher.appendChild(buildChatIcon(16));
    launcher.appendChild(lbl);

    panel = document.createElement("section");
    panel.id = "step23-support-panel";
    panel.className = "support-chat-panel";
    panel.setAttribute("role", "dialog");
    panel.setAttribute("aria-label", "23step AI Support");
    panel.hidden = true;

    var head = document.createElement("div");
    head.className = "support-chat-head";
    var titleWrap = document.createElement("div");
    titleWrap.className = "support-chat-title-wrap";
    var badge = document.createElement("span");
    badge.className = "support-chat-badge";
    badge.setAttribute("aria-hidden", "true");
    badge.appendChild(buildChatIcon(15));
    var titleGroup = document.createElement("div");
    titleGroup.className = "support-chat-title-group";
    var heading = document.createElement("h2");
    heading.className = "support-chat-title";
    heading.textContent = "23step Support";
    var sub = document.createElement("p");
    sub.className = "support-chat-sub";
    sub.textContent = "AI assistant · instant answers";
    titleGroup.appendChild(heading);
    titleGroup.appendChild(sub);
    titleWrap.appendChild(badge);
    titleWrap.appendChild(titleGroup);

    var headActions = document.createElement("div");
    headActions.className = "support-chat-head-actions";
    clearBtn = document.createElement("button");
    clearBtn.type = "button";
    clearBtn.className = "support-chat-icon-btn support-chat-clear-btn";
    clearBtn.textContent = "Clear";
    clearBtn.hidden = state.messages.length === 0;
    clearBtn.setAttribute("aria-label", "Clear conversation");

    closeBtn = document.createElement("button");
    closeBtn.type = "button";
    closeBtn.className = "support-chat-icon-btn";
    closeBtn.textContent = "×";
    closeBtn.setAttribute("aria-label", "Close support chat");
    headActions.appendChild(clearBtn);
    headActions.appendChild(closeBtn);
    head.appendChild(titleWrap);
    head.appendChild(headActions);

    bodyEl = document.createElement("div");
    bodyEl.className = "support-chat-messages";
    bodyEl.setAttribute("role", "log");
    bodyEl.setAttribute("aria-live", "polite");

    form = document.createElement("form");
    form.className = "support-chat-form";
    form.setAttribute("novalidate", "");

    honeypot = document.createElement("input");
    honeypot.type = "text";
    honeypot.name = "website";
    honeypot.className = "support-chat-hp";
    honeypot.tabIndex = -1;
    honeypot.autocomplete = "off";
    honeypot.setAttribute("aria-hidden", "true");

    var inputRow = document.createElement("div");
    inputRow.className = "support-chat-input-row";
    textarea = document.createElement("textarea");
    textarea.className = "support-chat-input";
    textarea.rows = 1;
    textarea.maxLength = MAX_INPUT;
    textarea.placeholder = "Ask about setup, pricing, plugins, MCP…";
    textarea.setAttribute("aria-label", "Ask 23step support");

    sendBtn = document.createElement("button");
    sendBtn.type = "submit";
    sendBtn.className = "support-chat-send";
    sendBtn.setAttribute("aria-label", "Send message");
    sendBtn.disabled = true;
    sendBtn.appendChild(buildSendIcon());

    inputRow.appendChild(textarea);
    inputRow.appendChild(sendBtn);

    var foot = document.createElement("div");
    foot.className = "support-chat-foot";
    foot.appendChild(document.createTextNode("AI answers can make mistakes · "));
    var mailLink = document.createElement("a");
    mailLink.href = "mailto:" + SUPPORT_EMAIL;
    mailLink.textContent = "Email human support";
    foot.appendChild(mailLink);

    form.appendChild(honeypot);
    form.appendChild(inputRow);
    form.appendChild(foot);

    panel.appendChild(head);
    panel.appendChild(bodyEl);
    panel.appendChild(form);

    root.appendChild(panel);
    root.appendChild(launcher);
    document.body.appendChild(root);

    launcher.addEventListener("click", function () { toggle(); });
    closeBtn.addEventListener("click", function () { close(true); });
    clearBtn.addEventListener("click", function () { clearChat(); });

    textarea.addEventListener("input", function () {
      autoResize();
      syncSendButton();
    });
    textarea.addEventListener("keydown", function (e) {
      if (e.key === "Enter" && !e.shiftKey) {
        e.preventDefault();
        submitFromInput();
      }
    });
    form.addEventListener("submit", function (e) {
      e.preventDefault();
      submitFromInput();
    });

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && state.open) {
        e.preventDefault();
        close(true);
      }
    });

    document.addEventListener("click", function (e) {
      var target = e.target && e.target.closest ? e.target.closest("[data-support-chat-open]") : null;
      if (!target) return;
      e.preventDefault();
      var preset = (target.getAttribute("data-support-chat-prompt") || "").trim();
      open();
      if (preset) {
        textarea.value = preset;
        autoResize();
        syncSendButton();
      }
    });

    renderMessages();
  }

  function autoResize() {
    if (!textarea) return;
    textarea.style.height = "auto";
    textarea.style.height = Math.min(textarea.scrollHeight, 120) + "px";
  }

  function syncSendButton() {
    if (!sendBtn || !textarea) return;
    sendBtn.disabled = state.sending || !textarea.value.trim();
  }

  function open() {
    if (!panel || !launcher) return;
    state.open = true;
    panel.hidden = false;
    launcher.setAttribute("aria-expanded", "true");
    root.setAttribute("data-open", "true");
    scrollToBottom();
    if (textarea) {
      setTimeout(function () {
        try { textarea.focus(); } catch (e) {}
      }, 20);
    }
  }

  function close(focusLauncher) {
    if (!panel || !launcher) return;
    state.open = false;
    panel.hidden = true;
    launcher.setAttribute("aria-expanded", "false");
    root.removeAttribute("data-open");
    if (focusLauncher) {
      try { launcher.focus(); } catch (e) {}
    }
  }

  function toggle() {
    if (state.open) close(false);
    else open();
  }

  function clearChat() {
    state.messages = [];
    state.lastError = null;
    state.lastFailedText = "";
    saveHistory();
    renderMessages();
    if (textarea) textarea.focus();
  }

  function scrollToBottom() {
    if (!bodyEl) return;
    bodyEl.scrollTop = bodyEl.scrollHeight;
  }

  function renderMessages() {
    if (!bodyEl) return;
    bodyEl.textContent = "";
    clearBtn.hidden = state.messages.length === 0;

    if (state.messages.length === 0) {
      var welcome = document.createElement("div");
      welcome.className = "support-chat-welcome";
      var wp = document.createElement("p");
      wp.className = "support-chat-welcome-copy";
      wp.textContent = "Hi! Ask me anything about 23step—setup, agent hooks, pricing, AI review plugins, MCP, or troubleshooting.";
      welcome.appendChild(wp);

      var chips = document.createElement("div");
      chips.className = "support-chat-chips";
      var prompts = defaultQuickPrompts();
      for (var i = 0; i < prompts.length; i++) {
        var chip = document.createElement("button");
        chip.type = "button";
        chip.className = "support-chat-chip";
        chip.textContent = prompts[i];
        (function (q) {
          chip.addEventListener("click", function () { sendMessage(q); });
        })(prompts[i]);
        chips.appendChild(chip);
      }
      welcome.appendChild(chips);
      bodyEl.appendChild(welcome);
    } else {
      for (var idx = 0; idx < state.messages.length; idx++) {
        var msg = state.messages[idx];
        var isLast = idx === state.messages.length - 1;
        var row = document.createElement("div");
        row.className = "support-chat-msg is-" + msg.role;

        var bubble = document.createElement("div");
        bubble.className = "support-chat-bubble";
        if (msg.role === "user") {
          bubble.textContent = msg.content;
        } else {
          renderRichText(bubble, msg.content);
        }
        row.appendChild(bubble);

        if (msg.role === "assistant" && Array.isArray(msg.citations) && msg.citations.length > 0) {
          var cites = document.createElement("div");
          cites.className = "support-chat-citations";
          for (var c = 0; c < msg.citations.length; c++) {
            var ci = msg.citations[c];
            if (!ci || !ci.title || !isSafeHref(ci.url)) continue;
            var cl = document.createElement("a");
            cl.className = "support-chat-cite";
            cl.href = ci.url;
            cl.textContent = ci.title + " ↗";
            if (/^https:\/\//i.test(ci.url)) {
              cl.target = "_blank";
              cl.rel = "noopener noreferrer";
            }
            cites.appendChild(cl);
          }
          if (cites.childNodes.length) row.appendChild(cites);
        }

        if (msg.role === "assistant" && isLast && !state.sending && Array.isArray(msg.suggestions) && msg.suggestions.length > 0) {
          var sugg = document.createElement("div");
          sugg.className = "support-chat-chips support-chat-followups";
          for (var f = 0; f < msg.suggestions.length; f++) {
            var fb = document.createElement("button");
            fb.type = "button";
            fb.className = "support-chat-chip";
            fb.textContent = msg.suggestions[f];
            (function (q) {
              fb.addEventListener("click", function () { sendMessage(q); });
            })(msg.suggestions[f]);
            sugg.appendChild(fb);
          }
          row.appendChild(sugg);
        }
        bodyEl.appendChild(row);
      }
    }

    if (state.sending) {
      var typing = document.createElement("div");
      typing.className = "support-chat-msg is-assistant";
      typing.setAttribute("data-support-typing", "1");
      var tb = document.createElement("div");
      tb.className = "support-chat-bubble support-chat-typing";
      var dots = document.createElement("span");
      dots.className = "support-chat-typing-dots";
      dots.setAttribute("aria-hidden", "true");
      dots.appendChild(document.createElement("span"));
      dots.appendChild(document.createElement("span"));
      dots.appendChild(document.createElement("span"));
      var statusText = document.createElement("span");
      statusText.className = "support-chat-typing-label";
      statusText.textContent = "Thinking…";
      tb.appendChild(dots);
      tb.appendChild(statusText);
      typing.appendChild(tb);
      bodyEl.appendChild(typing);
    }

    if (state.lastError) {
      var errBox = document.createElement("div");
      errBox.className = "support-chat-error";
      errBox.setAttribute("role", "alert");
      var errText = document.createElement("span");
      errText.textContent = state.lastError;
      errBox.appendChild(errText);
      if (state.lastFailedText) {
        var retry = document.createElement("button");
        retry.type = "button";
        retry.className = "support-chat-retry";
        retry.textContent = "Retry";
        retry.addEventListener("click", function () {
          var txt = state.lastFailedText;
          state.lastError = null;
          state.lastFailedText = "";
          sendMessage(txt, true);
        });
        errBox.appendChild(retry);
      }
      bodyEl.appendChild(errBox);
    }

    syncSendButton();
    scrollToBottom();
  }

  function submitFromInput() {
    if (!textarea || state.sending) return;
    var text = textarea.value.trim();
    if (!text) return;
    textarea.value = "";
    autoResize();
    sendMessage(text);
  }

  function sendMessage(text, isRetry) {
    text = String(text || "").trim();
    if (!text || state.sending) return;
    if (text.length > MAX_INPUT) text = text.slice(0, MAX_INPUT);

    if (!state.open) open();
    state.lastError = null;
    state.lastFailedText = "";

    var history = state.messages.slice(-8).map(function (m) {
      return { role: m.role, content: m.content };
    });

    if (!isRetry) {
      state.messages.push({ role: "user", content: text });
      saveHistory();
    } else if (state.messages.length === 0 || state.messages[state.messages.length - 1].role !== "user") {
      state.messages.push({ role: "user", content: text });
      saveHistory();
    } else {
      history = state.messages.slice(0, -1).slice(-8).map(function (m) {
        return { role: m.role, content: m.content };
      });
    }

    state.sending = true;
    renderMessages();

    if (state.coldStartTimer) clearTimeout(state.coldStartTimer);
    state.coldStartTimer = setTimeout(function () {
      var lblEl = bodyEl && bodyEl.querySelector(".support-chat-typing-label");
      if (lblEl) lblEl.textContent = "Waking up AI assistant…";
    }, 2500);

    var payload = {
      message: text,
      history: history,
      page: location.pathname || "/",
      site: "app",
      website: honeypot ? honeypot.value : ""
    };

    fetch(ENDPOINT, {
      method: "POST",
      credentials: "omit",
      headers: {
        "Content-Type": "application/json",
        "Accept": "application/json"
      },
      body: JSON.stringify(payload)
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        if (!res.ok) {
          throw new Error((data && data.error) || "Could not reach support assistant (" + res.status + ").");
        }
        return data;
      });
    }).then(function (data) {
      var reply = (data && typeof data.reply === "string" && data.reply.trim())
        ? data.reply.trim()
        : "I couldn't generate an answer just now. Please email " + SUPPORT_EMAIL + ".";
      state.messages.push({
        role: "assistant",
        content: reply,
        citations: Array.isArray(data.citations) ? data.citations : [],
        suggestions: Array.isArray(data.suggestions) ? data.suggestions : []
      });
      saveHistory();
    }).catch(function (err) {
      state.lastError = (err && err.message) ? err.message : "Network error reaching support assistant. Email " + SUPPORT_EMAIL + ".";
      state.lastFailedText = text;
    }).finally(function () {
      if (state.coldStartTimer) {
        clearTimeout(state.coldStartTimer);
        state.coldStartTimer = null;
      }
      state.sending = false;
      renderMessages();
    });
  }

  window.__step23SupportChat = {
    open: open,
    close: function () { close(false); },
    toggle: toggle,
    clear: clearChat,
    send: sendMessage
  };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", mount, { once: true });
  } else {
    mount();
  }
})();
