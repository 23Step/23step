(function () {
  window.__step23CloudStep = window.__step23CloudStep || {};
  window.__step23CloudStep.billingUrl = "/app/billing";
  var prevHooks = window.__step23StepHooks || {};
  var prevOnMount = prevHooks.onMount;

  function readPluginsBootstrap() {
    var el = document.getElementById("step-plugins-bootstrap");
    if (!el) return null;
    try {
      var parsed = JSON.parse(el.textContent || "null");
      if (parsed && typeof parsed === "object") return parsed;
    } catch (e) {}
    return null;
  }

  window.__step23StepHooks = {
    onMount: function (ctx) {
      if (typeof prevOnMount === "function") {
        try { prevOnMount(ctx); } catch (e) {}
      }
      if (!ctx || !ctx.doc) return;
      var doc = ctx.doc;
      var listenGlobal = ctx.listenGlobal || function (target, type, fn, opts) {
        target.addEventListener(type, fn, opts);
      };

      var pluginState = readPluginsBootstrap();
      var shareID = (pluginState && pluginState.share_id) || doc.share_id || "";
      var lastlookSid = doc.lastlook_session_id || (doc.session_id ? String(doc.session_id) : ("run:" + doc.run_id));
      var isExternalStep = !!(pluginState && pluginState.is_external);

      var pluginBar = document.getElementById("step-plugin-bar");
      var pluginPills = document.getElementById("step-plugin-pills");
      var statusNote = document.getElementById("step-plugin-status-note");
      var pluginsCtrl = document.getElementById("step-plugins-ctrl");
      var pluginsBtn = document.getElementById("step-plugins-btn");
      var pluginsPop = document.getElementById("step-plugins-pop");
      var pluginsTitle = document.getElementById("step-plugins-title");
      var pluginsCredits = document.getElementById("step-plugins-credits");
      var pluginsSub = document.getElementById("step-plugins-sub");
      var pluginsNotice = document.getElementById("step-plugins-notice");
      var pluginsList = document.getElementById("step-plugins-list");
      var pluginsFoot = document.getElementById("step-plugins-foot");

      var pollTimer = null;
      var noteTimer = null;
      var popOpen = false;
      var highlightedPlugin = "";

      function findPlugin(id) {
        if (!pluginState || !Array.isArray(pluginState.plugins)) return null;
        for (var i = 0; i < pluginState.plugins.length; i++) {
          if (pluginState.plugins[i] && pluginState.plugins[i].id === id) return pluginState.plugins[i];
        }
        return null;
      }

      function setStatusNote(text, isErr, autoHideMs) {
        if (!statusNote) return;
        if (noteTimer) {
          clearTimeout(noteTimer);
          noteTimer = null;
        }
        if (!text) {
          statusNote.hidden = true;
          statusNote.textContent = "";
          statusNote.classList.remove("is-err");
          return;
        }
        statusNote.textContent = text;
        statusNote.classList.toggle("is-err", !!isErr);
        statusNote.hidden = false;
        if (autoHideMs && autoHideMs > 0) {
          noteTimer = setTimeout(function () {
            statusNote.hidden = true;
          }, autoHideMs);
        }
      }

      function hasPendingPlugins() {
        if (!pluginState || !Array.isArray(pluginState.plugins)) return false;
        for (var i = 0; i < pluginState.plugins.length; i++) {
          var st = pluginState.plugins[i] && pluginState.plugins[i].status;
          if (st === "queued" || st === "processing") return true;
        }
        return false;
      }

      function stopPoll() {
        if (pollTimer) {
          clearInterval(pollTimer);
          pollTimer = null;
        }
      }

      function refreshPluginState(silent) {
        if (!shareID) return Promise.resolve();
        var prevStatuses = {};
        if (pluginState && Array.isArray(pluginState.plugins)) {
          for (var i = 0; i < pluginState.plugins.length; i++) {
            var p = pluginState.plugins[i];
            if (p && p.id) prevStatuses[p.id] = p.status || "";
          }
        }
        return fetch("/s/" + encodeURIComponent(shareID) + "/plugins", {
          method: "GET",
          credentials: "same-origin",
          headers: { "Accept": "application/json" }
        }).then(function (r) {
          if (!r.ok) return null;
          return r.json();
        }).then(function (next) {
          if (!next || typeof next !== "object") return;
          pluginState = next;
          isExternalStep = !!pluginState.is_external;
          if (pluginState.finalized) doc.finalized = true;
          var newlyReady = [];
          if (Array.isArray(pluginState.plugins)) {
            for (var j = 0; j < pluginState.plugins.length; j++) {
              var np = pluginState.plugins[j];
              if (!np || !np.id) continue;
              if (np.id === "lastlook" && np.session_id) lastlookSid = np.session_id;
              if (np.status === "ready" && (prevStatuses[np.id] === "queued" || prevStatuses[np.id] === "processing")) {
                newlyReady.push(np.name || np.id);
              }
            }
          }
          if (newlyReady.length > 0) {
            setStatusNote(newlyReady.join(", ") + " ready!", false, 4000);
          }
          renderPluginsUI();
          if (!hasPendingPlugins()) {
            stopPoll();
          }
        }).catch(function () {
          if (!silent) stopPoll();
        });
      }

      function ensurePoll() {
        if (pollTimer || !hasPendingPlugins()) return;
        pollTimer = setInterval(function () {
          if (document.hidden) return;
          refreshPluginState(true);
        }, 1800);
      }

      function showNotice(text, isErr, linkHref, linkLabel) {
        if (!pluginsNotice) return;
        if (!text) {
          pluginsNotice.hidden = true;
          pluginsNotice.textContent = "";
          pluginsNotice.classList.remove("is-err");
          return;
        }
        pluginsNotice.textContent = "";
        pluginsNotice.classList.toggle("is-err", !!isErr);
        var span = document.createElement("span");
        span.textContent = text;
        pluginsNotice.appendChild(span);
        if (linkHref && linkLabel) {
          var a = document.createElement("a");
          a.href = linkHref;
          a.className = "step-plugins-notice-link";
          a.textContent = linkLabel;
          pluginsNotice.appendChild(document.createTextNode(" "));
          pluginsNotice.appendChild(a);
        }
        pluginsNotice.hidden = false;
      }

      function formatCreditsLabel(c) {
        if (!c) return "";
        if (c.byok_free) return "BYOK";
        if (c.unlimited) return "Unlimited credits";
        return c.remaining + (c.remaining === 1 ? " credit left" : " credits left");
      }

      function pluginTooltipText(pl) {
        if (!pl) return "";
        var name = pl.name || pl.id || "Plugin";
        var tag = pl.tagline || "";
        return tag ? (name + " \u2014 " + tag) : name;
      }

      function requestPluginRun(pluginID, depth, triggerBtn) {
        if (!shareID || !pluginID) return;
        var pl = findPlugin(pluginID);
        if (triggerBtn) triggerBtn.disabled = true;
        showNotice("", false);

        var url = "/s/" + encodeURIComponent(shareID) + "/plugins/" + encodeURIComponent(pluginID) + "/request";
        var payload = depth ? { analysis_depth: depth } : {};
        if (pluginID === "lastlook" && !isExternalStep && doc.lastlook_subscribed && !depth) {
          url = "/app/marketplace/lastlook/request";
          payload = { session_id: lastlookSid, run_id: doc.run_id };
        }

        if (pl) {
          pl.status = "queued";
          pl.source = "own";
          pl.error_message = "";
        }
        var name = (pl && pl.name) || pluginID;
        setStatusNote(
          isExternalStep
            ? ("Running " + name + " with your credits \u2014 ready soon\u2026")
            : (name + " queued \u2014 ready soon\u2026"),
          false,
          0
        );
        renderPluginsUI();

        fetch(url, {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json", "Accept": "application/json" },
          body: JSON.stringify(payload)
        }).then(function (r) {
          return r.json().catch(function () { return {}; }).then(function (body) {
            if (!r.ok) {
              var err = new Error((body && body.error) || ("Request failed (" + r.status + ")"));
              err.status = r.status;
              err.billingUrl = body && body.billing_url;
              throw err;
            }
            return body;
          });
        }).then(function (resp) {
          if (pl) {
            pl.status = (resp && resp.status) || "queued";
            pl.source = "own";
            if (resp && resp.url) pl.url = resp.url;
            if (resp && resp.session_id) pl.session_id = resp.session_id;
          }
          if (pluginID === "lastlook" && resp && resp.session_id) {
            lastlookSid = resp.session_id;
          }
          var msg = (resp && resp.message) || (name + " queued \u2014 ready soon.");
          setStatusNote(msg, false, 0);
          showNotice(msg, false);
          renderPluginsUI();
          ensurePoll();
          if (window.__step23Live && typeof window.__step23Live.refresh === "function") {
            window.__step23Live.refresh();
          }
        }).catch(function (err) {
          if (pl) {
            pl.status = "";
            if (err && err.status === 402) pl.out_of_credits = true;
          }
          var msg = (err && err.message) || "Plugin request failed";
          var bUrl = (err && err.billingUrl) || (err && err.status === 402 ? ((pluginState && pluginState.billing_url) || "/app/billing") : "");
          setStatusNote(msg, true, 6000);
          showNotice(msg, true, bUrl, bUrl ? "Billing \u2192" : "");
          renderPluginsUI();
        });
      }

      function setPopOpen(next) {
        if (!pluginsPop || !pluginsBtn) return;
        popOpen = !!next;
        pluginsPop.hidden = !popOpen;
        pluginsBtn.setAttribute("aria-expanded", popOpen ? "true" : "false");
        if (popOpen) {
          renderPluginsUI();
        }
      }

      function renderPluginPillsBar() {
        if (!pluginBar || !pluginPills) return;
        pluginPills.textContent = "";
        var activeCount = 0;

        for (var i = 0; i < pluginState.plugins.length; i++) {
          var pl = pluginState.plugins[i];
          if (!pl) continue;
          if (pl.status === "ready") {
            activeCount++;
            var pill = document.createElement("a");
            pill.className = "step-plugin-pill is-ready" + (pl.tone ? (" is-" + pl.tone) : "");
            pill.href = pl.url || pl.author_public_url || "#";
            pill.setAttribute("data-step-plugin-pill", pl.id);
            pill.setAttribute("data-plugin-status", "ready");
            var tip = pluginTooltipText(pl);
            pill.title = tip;
            pill.setAttribute("data-plugin-tip", tip);

            var dot = document.createElement("span");
            dot.className = "step-plugin-pill-dot";
            dot.setAttribute("aria-hidden", "true");
            pill.appendChild(dot);

            var nm = document.createElement("span");
            nm.className = "step-plugin-pill-name";
            nm.textContent = pl.name || pl.id;
            pill.appendChild(nm);

            if (pl.has_score || pl.verdict) {
              var sv = document.createElement("span");
              sv.className = "step-plugin-pill-score";
              var parts = [];
              if (pl.has_score) parts.push(String(pl.score));
              if (pl.verdict) parts.push(pl.verdict);
              sv.textContent = parts.join(" \u00b7 ");
              pill.appendChild(sv);
            }
            if (pl.source === "author_public" && pluginState.is_external) {
              var srcTag = document.createElement("span");
              srcTag.className = "step-plugin-pill-src";
              srcTag.textContent = "Public";
              pill.appendChild(srcTag);
            }
            var arr = document.createElement("span");
            arr.className = "step-plugin-pill-arrow";
            arr.setAttribute("aria-hidden", "true");
            arr.textContent = "\u2192";
            pill.appendChild(arr);

            pluginPills.appendChild(pill);
          } else if (pl.status === "queued" || pl.status === "processing") {
            activeCount++;
            var pLink = document.createElement("a");
            pLink.className = "step-plugin-pill is-pending";
            pLink.href = pl.url || "#";
            pLink.setAttribute("data-step-plugin-pill", pl.id);
            pLink.setAttribute("data-plugin-status", pl.status);
            var pTip = (pl.name || pl.id) + " \u2014 Running analysis; updates live when ready";
            pLink.title = pTip;
            pLink.setAttribute("data-plugin-tip", pTip);
            pLink.textContent = "\u27f3 " + (pl.name || pl.id) + " \u00b7 Running\u2026";
            pluginPills.appendChild(pLink);
          }
        }

        if (activeCount === 0) {
          var emptySpan = document.createElement("span");
          emptySpan.className = "step-plugin-empty";
          if (!pluginState.signed_in && pluginState.is_external) {
            emptySpan.textContent = "No plugin runs yet \u2014 sign in to run LastLook, DebtRadar, Aegis & more with your credits";
          } else if (pluginState.is_external) {
            emptySpan.textContent = "No plugin runs yet \u2014 select any plugin to run with your credits";
          } else if (!doc.finalized) {
            emptySpan.textContent = "Step is still running \u2014 plugins can be run once complete";
          } else {
            emptySpan.textContent = "No plugin runs yet \u2014 select a plugin to analyze this step";
          }
          pluginPills.appendChild(emptySpan);
        }
      }

      function renderPluginsUI() {
        if (!pluginBar || !pluginsCtrl || !pluginsBtn || !pluginsList) return;
        if (!pluginState || !Array.isArray(pluginState.plugins) || pluginState.plugins.length === 0) {
          pluginBar.hidden = true;
          return;
        }
        pluginBar.hidden = false;
        renderPluginPillsBar();

        var runningCount = 0;
        var readyCount = 0;
        for (var i = 0; i < pluginState.plugins.length; i++) {
          var st = pluginState.plugins[i] && pluginState.plugins[i].status;
          if (st === "queued" || st === "processing") runningCount++;
          else if (st === "ready") readyCount++;
        }
        if (runningCount > 0) {
          pluginsBtn.textContent = "\u27f3 Running (" + runningCount + ") \u25be";
          pluginsBtn.classList.add("is-pending");
        } else {
          pluginsBtn.classList.remove("is-pending");
          pluginsBtn.textContent = readyCount > 0 ? "+ Run plugin \u25be" : "+ Select plugin \u25be";
        }

        if (pluginsTitle) {
          if (pluginState.is_external && pluginState.signed_in) {
            pluginsTitle.textContent = "Select or run plugins with your credits";
          } else if (pluginState.is_external) {
            pluginsTitle.textContent = "Run AI plugins on this step";
          } else {
            pluginsTitle.textContent = "Select or run AI plugins";
          }
        }
        if (pluginsCredits) {
          if (pluginState.signed_in && pluginState.credits) {
            pluginsCredits.textContent = formatCreditsLabel(pluginState.credits);
            pluginsCredits.classList.toggle("is-low", !pluginState.credits.unlimited && !pluginState.credits.byok_free && pluginState.credits.remaining <= 2);
            pluginsCredits.hidden = false;
          } else {
            pluginsCredits.hidden = true;
          }
        }
        if (pluginsSub) {
          if (pluginState.is_external && pluginState.signed_in) {
            pluginsSub.textContent = "Uses your own AI credits and saves privately in your workspace without modifying the author\u2019s step.";
          } else if (pluginState.is_external) {
            pluginsSub.textContent = "Sign in to run LastLook, DebtRadar, SchemaWatch, Aegis, and more on this public step using your own AI credits (20 free/month).";
          } else {
            pluginsSub.textContent = "Open completed reports or run any AI Marketplace plugin on this session using your organization\u2019s AI credits.";
          }
        }

        pluginsList.textContent = "";
        var creditsRem = pluginState.credits ? pluginState.credits.remaining : 0;
        var creditsUnlimited = !!(pluginState.credits && (pluginState.credits.unlimited || pluginState.credits.byok_free));

        for (var j = 0; j < pluginState.plugins.length; j++) {
          (function (pl) {
            if (!pl) return;
            var row = document.createElement("div");
            row.className = "step-plugin-row";
            row.setAttribute("data-step-plugin", pl.id);
            if (highlightedPlugin && (highlightedPlugin === pl.id || highlightedPlugin === pl.slug)) {
              row.classList.add("is-highlight");
            }

            var meta = document.createElement("div");
            meta.className = "step-plugin-meta";

            var nameLine = document.createElement("div");
            nameLine.className = "step-plugin-name-line";
            var iconSpan = document.createElement("span");
            iconSpan.className = "step-plugin-icon";
            iconSpan.setAttribute("aria-hidden", "true");
            iconSpan.textContent = pl.icon || "\u2726";
            var nameStrong = document.createElement("strong");
            nameStrong.className = "step-plugin-name";
            nameStrong.textContent = pl.name || pl.id;
            nameLine.appendChild(iconSpan);
            nameLine.appendChild(nameStrong);

            if (pl.status === "ready" && (pl.has_score || pl.verdict)) {
              var badge = document.createElement("span");
              badge.className = "step-plugin-verdict";
              var parts = [];
              if (pl.has_score) parts.push(String(pl.score));
              if (pl.verdict) parts.push(pl.verdict);
              badge.textContent = parts.join(" \u00b7 ");
              nameLine.appendChild(badge);
            } else if (pl.status === "failed" && pl.error_message) {
              var errBadge = document.createElement("span");
              errBadge.className = "step-plugin-verdict is-err";
              errBadge.textContent = "Failed";
              errBadge.title = pl.error_message;
              nameLine.appendChild(errBadge);
            }

            var tag = document.createElement("div");
            tag.className = "step-plugin-tagline";
            tag.textContent = (pl.status === "failed" && pl.error_message) ? pl.error_message : (pl.tagline || "");
            meta.appendChild(nameLine);
            meta.appendChild(tag);
            row.appendChild(meta);

            var actions = document.createElement("div");
            actions.className = "step-plugin-actions";
            var costTxt = (pluginState.credits && pluginState.credits.byok_free) ? "BYOK" : (pl.credit_cost + " cr");
            var tipText = pluginTooltipText(pl);

            if (pl.status === "queued" || pl.status === "processing") {
              var pendA = document.createElement("a");
              pendA.className = "ghost btn-xs step-plugin-action is-pending";
              pendA.href = pl.url || "#";
              pendA.textContent = "\u27f3 Running\u2026";
              actions.appendChild(pendA);
            } else if (pl.status === "ready" && pl.source === "own") {
              var openA = document.createElement("a");
              openA.className = "btn btn-xs step-plugin-action";
              openA.href = pl.url || "#";
              openA.textContent = "Open \u2192";
              openA.title = tipText;
              openA.setAttribute("data-plugin-tip", tipText);
              actions.appendChild(openA);
              if (pl.can_run) {
                var rerunBtn = document.createElement("button");
                rerunBtn.type = "button";
                rerunBtn.className = "ghost btn-xs step-plugin-rerun";
                rerunBtn.textContent = "Re-run";
                rerunBtn.title = "Re-run " + pl.name + " (" + costTxt + ")";
                rerunBtn.addEventListener("click", function () {
                  requestPluginRun(pl.id, "standard", rerunBtn);
                });
                actions.appendChild(rerunBtn);
              }
            } else if (pl.status === "ready" && pl.source === "author_public") {
              var pubA = document.createElement("a");
              pubA.className = "btn btn-xs step-plugin-action";
              pubA.href = pl.author_public_url || pl.url || "#";
              pubA.textContent = "View \u2192";
              pubA.title = "Open author\u2019s public " + pl.name + " report";
              pubA.setAttribute("data-plugin-tip", tipText);
              actions.appendChild(pubA);
              if (pluginState.signed_in && pl.can_run) {
                var ownRunBtn = document.createElement("button");
                ownRunBtn.type = "button";
                ownRunBtn.className = "ghost btn-xs step-plugin-run";
                ownRunBtn.setAttribute("data-run-plugin", pl.id);
                ownRunBtn.textContent = "Run yours \u00b7 " + costTxt;
                ownRunBtn.title = tipText;
                ownRunBtn.setAttribute("data-plugin-tip", tipText);
                ownRunBtn.addEventListener("click", function () {
                  requestPluginRun(pl.id, "standard", ownRunBtn);
                });
                actions.appendChild(ownRunBtn);
              }
            } else if (!pluginState.signed_in) {
              var costPill = document.createElement("span");
              costPill.className = "step-plugin-cost-pill";
              costPill.textContent = costTxt;
              actions.appendChild(costPill);
            } else if (pl.can_run) {
              var runBtn = document.createElement("button");
              runBtn.type = "button";
              runBtn.className = "ghost btn-xs step-plugin-run";
              runBtn.setAttribute("data-run-plugin", pl.id);
              runBtn.textContent = (pl.status === "failed" ? "Retry" : "Run") + " \u00b7 " + costTxt;
              runBtn.title = tipText;
              runBtn.setAttribute("data-plugin-tip", tipText);
              runBtn.addEventListener("click", function () {
                requestPluginRun(pl.id, "standard", runBtn);
              });
              actions.appendChild(runBtn);

              if (pl.supports_deep && pl.deep_credit_cost > 0 && (creditsUnlimited || creditsRem >= pl.deep_credit_cost)) {
                var deepBtn = document.createElement("button");
                deepBtn.type = "button";
                deepBtn.className = "ghost btn-xs step-plugin-deep";
                deepBtn.setAttribute("data-run-plugin-deep", pl.id);
                deepBtn.textContent = "Deep \u00b7 " + ((pluginState.credits && pluginState.credits.byok_free) ? "BYOK" : (pl.deep_credit_cost + " cr"));
                deepBtn.title = "Run " + pl.name + " in Deep reasoning mode";
                deepBtn.addEventListener("click", function () {
                  requestPluginRun(pl.id, "deep", deepBtn);
                });
                actions.appendChild(deepBtn);
              }
            } else if (pl.out_of_credits) {
              var billA = document.createElement("a");
              billA.className = "ghost btn-xs step-plugin-action is-warn";
              billA.href = (pluginState && pluginState.billing_url) || "/app/billing";
              billA.textContent = "Buy credits \u2192";
              actions.appendChild(billA);
            } else if (pl.requires_enterprise) {
              var entPill = document.createElement("span");
              entPill.className = "step-plugin-cost-pill";
              entPill.textContent = "Enterprise";
              entPill.title = pl.blocked_reason || "Enterprise plan required";
              actions.appendChild(entPill);
            } else {
              var blkPill = document.createElement("span");
              blkPill.className = "step-plugin-cost-pill";
              blkPill.textContent = doc.finalized ? "Unavailable" : "Running\u2026";
              if (pl.blocked_reason) blkPill.title = pl.blocked_reason;
              actions.appendChild(blkPill);
            }

            row.appendChild(actions);
            pluginsList.appendChild(row);
          })(pluginState.plugins[j]);
        }

        if (pluginsFoot) {
          pluginsFoot.textContent = "";
          if (!pluginState.signed_in && pluginState.sign_in_url) {
            var signA = document.createElement("a");
            signA.className = "btn btn-sm step-plugins-signin-btn";
            signA.href = pluginState.sign_in_url;
            signA.textContent = "Sign in to run with your credits \u2192";
            pluginsFoot.appendChild(signA);
            pluginsFoot.hidden = false;
          } else if (pluginState.signed_in && pluginState.credits && !pluginState.credits.unlimited && !pluginState.credits.byok_free && pluginState.credits.remaining <= 3) {
            var footA = document.createElement("a");
            footA.className = "step-plugins-foot-link";
            footA.href = pluginState.billing_url || "/app/billing";
            footA.textContent = pluginState.credits.remaining <= 0
              ? "Out of AI credits \u2014 buy extra credits or upgrade in Billing \u2192"
              : ("Low on AI credits (" + pluginState.credits.remaining + " left) \u2014 manage in Billing \u2192");
            pluginsFoot.appendChild(footA);
            pluginsFoot.hidden = false;
          } else {
            pluginsFoot.hidden = true;
          }
        }
      }

      if (pluginsBtn && pluginsPop) {
        pluginsBtn.addEventListener("click", function (ev) {
          ev.stopPropagation();
          setPopOpen(!popOpen);
        });
        listenGlobal(document, "click", function (ev) {
          if (!popOpen) return;
          if (pluginsCtrl && !pluginsCtrl.contains(ev.target)) {
            setPopOpen(false);
          }
        });
        listenGlobal(document, "keydown", function (ev) {
          if (popOpen && ev.key === "Escape") {
            setPopOpen(false);
            pluginsBtn.focus();
          }
        });
      }

      renderPluginsUI();
      if (hasPendingPlugins()) {
        ensurePoll();
      }

      try {
        var qs = new URLSearchParams(window.location.search || "");
        if (qs.get("open_plugins") === "1") {
          highlightedPlugin = (qs.get("plugin") || "").toLowerCase();
          setPopOpen(true);
        }
      } catch (e) {}

      listenGlobal(window, "step23:live", function (ev) {
        var payload = ev && ev.detail;
        if (!payload) return;
        var changed = false;
        if (!doc.finalized && Array.isArray(payload.agents)) {
          for (var ai = 0; ai < payload.agents.length; ai++) {
            if (payload.agents[ai] && payload.agents[ai].run_id === doc.run_id && payload.agents[ai].finalized) {
              doc.finalized = true;
              changed = true;
            }
          }
        }
        if (Array.isArray(payload.lastlooks)) {
          for (var i = 0; i < payload.lastlooks.length; i++) {
            var c = payload.lastlooks[i];
            if (!c || c.session_id !== lastlookSid) continue;
            var cPl = findPlugin("lastlook");
            if (cPl) {
              var wasReady = cPl.status === "ready";
              cPl.status = c.status || cPl.status;
              cPl.verdict = c.verdict || cPl.verdict;
              if (c.lastlook_url) cPl.url = c.lastlook_url;
              cPl.source = "own";
              if (c.status === "ready" && !wasReady) {
                setStatusNote("LastLook ready!", false, 4000);
              }
              changed = true;
            }
          }
        }
        if (pluginState && Array.isArray(pluginState.plugins) && Array.isArray(payload.plugins)) {
          for (var pi = 0; pi < payload.plugins.length; pi++) {
            var liveItem = payload.plugins[pi];
            if (!liveItem || !liveItem.plugin_id) continue;
            var targetPl = findPlugin(liveItem.plugin_id);
            if (!targetPl || !liveItem.session_id || liveItem.session_id !== targetPl.session_id) continue;
            if (targetPl.status !== liveItem.status || (liveItem.plugin_url && targetPl.url !== liveItem.plugin_url)) {
              var prevSt = targetPl.status;
              targetPl.status = liveItem.status || targetPl.status;
              targetPl.source = "own";
              if (liveItem.plugin_url) targetPl.url = liveItem.plugin_url;
              if (liveItem.verdict) targetPl.verdict = liveItem.verdict;
              if (liveItem.has_score) {
                targetPl.score = liveItem.score;
                targetPl.has_score = true;
              }
              if (liveItem.status === "failed" && liveItem.summary) {
                targetPl.error_message = liveItem.summary;
              }
              if (liveItem.status === "ready" && prevSt !== "ready") {
                setStatusNote((targetPl.name || targetPl.id) + " ready!", false, 4000);
              }
              changed = true;
            }
          }
        }
        if (changed) {
          renderPluginsUI();
          if (!hasPendingPlugins()) {
            stopPoll();
            refreshPluginState(true);
          }
        }
      });
    }
  };
})();
