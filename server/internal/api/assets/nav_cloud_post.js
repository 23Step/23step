(function () {
  function identifySmartlook(doc) {
    if (typeof window.smartlook !== "function") return;
    var prof = (doc || document).querySelector("[data-profile]");
    if (!prof) return;
    var email = (prof.getAttribute("data-sl-email") || "").trim();
    if (!email) return;
    if (window.__step23SmartlookIdentified === email) return;
    var props = { email: email };
    var name = (prof.getAttribute("data-sl-name") || "").trim();
    if (name) props.name = name;
    window.__step23SmartlookIdentified = email;
    try {
      window.smartlook("identify", email, props);
    } catch (e) {}
  }
  window.__step23IdentifySmartlook = identifySmartlook;
  function syncOrgSwitcherFromDoc(doc) {
    if (!doc || doc === document) return;
    var cur = document.querySelector(".topbar [data-org-switcher]");
    var next = doc.querySelector(".topbar [data-org-switcher]");
    if (!cur || !next || !cur.parentNode) return;
    var clone = document.importNode ? document.importNode(next, true) : next.cloneNode(true);
    cur.parentNode.replaceChild(clone, cur);
  }
  window.__step23CloudOnSwap = function (doc) {
    identifySmartlook(doc);
    syncOrgSwitcherFromDoc(doc);
  };
  identifySmartlook(document);

  var curNav = document.querySelector('.site-nav a[aria-current="page"]');
  if (curNav && curNav.parentElement) {
    var navEl = curNav.parentElement;
    if (navEl.scrollWidth > navEl.clientWidth + 2) {
      var relRight = (curNav.offsetLeft - navEl.offsetLeft) + curNav.offsetWidth;
      if (relRight > navEl.clientWidth) {
        navEl.scrollLeft = relRight - navEl.clientWidth + 8;
      }
    }
  }
  var root = document.querySelector("[data-profile]");
  if (!root || root.getAttribute("data-ready") === "1") return;
  root.setAttribute("data-ready", "1");
  var btn = root.querySelector(".avatar-btn");
  var menu = root.querySelector("[role='menu']");
  if (!btn || !menu) return;
  var avatarImg = btn.querySelector("img");
  var avatarText = btn.querySelector(".avatar-fallback");
  if (avatarImg && avatarText) {
    avatarImg.addEventListener('error', function () {
      avatarImg.hidden = true;
      avatarText.hidden = false;
    });
  }
  function items() {
    return Array.prototype.slice.call(menu.querySelectorAll("[role='menuitem']"));
  }
  function close(focusBtn) {
    if (menu.hidden) return;
    menu.hidden = true;
    btn.setAttribute("aria-expanded", "false");
    if (focusBtn) btn.focus();
  }
  function open() {
    menu.hidden = false;
    btn.setAttribute("aria-expanded", "true");
    var list = items();
    if (list.length) list[0].focus();
  }
  btn.addEventListener("click", function () {
    if (menu.hidden) open();
    else close(false);
  });
  function outside(e) {
    if (!root.contains(e.target)) close(false);
  }
  document.addEventListener("pointerdown", outside);
  document.addEventListener("click", outside);
  document.addEventListener("keydown", function (e) {
    if (menu.hidden) return;
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      close(true);
      return;
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp" && e.key !== "Home" && e.key !== "End") return;
    var list = items();
    if (!list.length) return;
    e.preventDefault();
    e.stopPropagation();
    var i = list.indexOf(document.activeElement);
    if (e.key === "Home") i = 0;
    else if (e.key === "End") i = list.length - 1;
    else if (e.key === "ArrowDown") i = i < 0 ? 0 : (i + 1) % list.length;
    else i = i <= 0 ? list.length - 1 : i - 1;
    list[i].focus();
  });
  root.addEventListener("focusout", function (e) {
    if (!e.relatedTarget) return;
    if (!root.contains(e.relatedTarget)) close(false);
  });
  var logoutForm = menu.querySelector('form[action="/auth/logout"]');
  if (logoutForm) {
    logoutForm.addEventListener("submit", function () {
      window.__step23SmartlookIdentified = "";
      if (typeof window.smartlook === "function") {
        try { window.smartlook("anonymize"); } catch (e) {}
      }
    });
  }
})();

(function () {
  // In-place plugin on/off toggles (Marketplace catalog, modals, /app/plugins starters,
  // and plugin scope/personal switches) with button spinner and zero full-page reloads.
  var inflightPluginToggles = Object.create(null);

  function clearSoftCache() {
    if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
      window.__step23SoftNav.clearCache();
    }
  }

  function hideActivePluginTooltip() {
    var tip = document.getElementById("plugin-btn-tooltip");
    if (tip) tip.hidden = true;
  }

  function clearToggleErrorNear(host) {
    if (!host) return;
    var existing = host.querySelector(":scope > .mp-toggle-error");
    if (existing && existing.parentNode) existing.parentNode.removeChild(existing);
  }

  function showToggleErrorNear(host, msg) {
    if (!host) return;
    clearToggleErrorNear(host);
    var p = document.createElement("p");
    p.className = "mp-toggle-error";
    p.setAttribute("role", "alert");
    p.textContent = msg || "Could not update plugin. Please try again.";
    host.appendChild(p);
  }

  function createHiddenInput(name, value) {
    var inp = document.createElement("input");
    inp.type = "hidden";
    inp.name = name;
    inp.value = value;
    return inp;
  }

  function buildTileToggleNodes(slug, name, openHref, isFree, creditLabel, isEnabled) {
    var nodes = [];
    if (isEnabled) {
      var openA = document.createElement("a");
      openA.className = "btn btn-xs";
      openA.setAttribute("href", openHref || ("/app/marketplace/" + slug));
      var openTip = name + " \u2014 Open in Plugins";
      openA.setAttribute("title", openTip);
      openA.setAttribute("data-plugin-tip", openTip);
      openA.textContent = "Open \u2192";
      nodes.push(openA);

      var offForm = document.createElement("form");
      offForm.setAttribute("method", "POST");
      offForm.setAttribute("action", "/app/marketplace/plugins/" + encodeURIComponent(slug) + "/unsubscribe");
      offForm.setAttribute("data-plugin-toggle-form", slug);
      offForm.setAttribute("data-plugin-toggle-action", "off");
      offForm.appendChild(createHiddenInput("return_to", "marketplace"));
      var offBtn = document.createElement("button");
      offBtn.className = "ghost btn btn-xs mp-danger-ghost";
      offBtn.type = "submit";
      var offTip = "Turn off " + name + " \u2014 Existing reports stay readable";
      offBtn.setAttribute("title", offTip);
      offBtn.setAttribute("data-plugin-tip", offTip);
      offBtn.textContent = "Turn off";
      offForm.appendChild(offBtn);
      nodes.push(offForm);
      return nodes;
    }

    var onForm = document.createElement("form");
    onForm.setAttribute("method", "POST");
    onForm.setAttribute("action", "/app/marketplace/plugins/" + encodeURIComponent(slug) + "/subscribe");
    onForm.setAttribute("data-plugin-toggle-form", slug);
    onForm.setAttribute("data-plugin-toggle-action", "on");
    var onBtn = document.createElement("button");
    onBtn.className = "btn btn-xs";
    onBtn.type = "submit";
    var onTip = isFree
      ? ("Enable " + name + " (Free \u00b7 0 credits)")
      : (creditLabel && creditLabel.indexOf("0 AI credits") === 0
        ? ("Enable " + name + " (" + creditLabel + ")")
        : ("Enable " + name + (creditLabel ? (" \u2014 " + creditLabel + " from your shared monthly pool") : "")));
    onBtn.setAttribute("title", onTip);
    onBtn.setAttribute("data-plugin-tip", onTip);
    onBtn.textContent = isFree ? "Enable free" : "Enable";
    onForm.appendChild(onBtn);
    nodes.push(onForm);
    return nodes;
  }

  function syncCatalogTile(tile, isEnabled, force) {
    if (!tile || tile.getAttribute("data-plugin-can-toggle") !== "1") return;
    var currentlyOn = tile.classList.contains("is-subscribed");
    var hasBusy = !!tile.querySelector('button[aria-busy="true"]');
    var hasExpectedForm = isEnabled
      ? !!tile.querySelector('form[data-plugin-toggle-action="off"]')
      : !!tile.querySelector('form[data-plugin-toggle-action="on"]');
    if (!force && !hasBusy && currentlyOn === isEnabled && hasExpectedForm) return;

    var slug = tile.getAttribute("data-plugin-tile") || "";
    var name = tile.getAttribute("data-plugin-name") || slug;
    var openHref = tile.getAttribute("data-plugin-open-href") || ("/app/marketplace/" + slug);
    var isFree = tile.getAttribute("data-plugin-free") === "1";
    var creditLabel = tile.getAttribute("data-plugin-credit-label") || "";

    tile.classList.toggle("is-subscribed", isEnabled);
    var metaSub = tile.querySelector(".mp-dir-meta-sub");
    if (metaSub) {
      var livePill = metaSub.querySelector(".mp-live-pill");
      if (isEnabled && !livePill) {
        livePill = document.createElement("span");
        livePill.className = "mp-live-pill";
        livePill.textContent = "Enabled";
        metaSub.appendChild(livePill);
      } else if (!isEnabled && livePill && livePill.parentNode) {
        livePill.parentNode.removeChild(livePill);
      }
    }

    var foot = tile.querySelector(".mp-dir-foot");
    if (!foot) return;
    var detailsBtn = foot.querySelector(".mp-details-btn");
    var cur = foot.firstChild;
    while (cur) {
      var nxt = cur.nextSibling;
      if (cur !== detailsBtn) foot.removeChild(cur);
      cur = nxt;
    }
    var newNodes = buildTileToggleNodes(slug, name, openHref, isFree, creditLabel, isEnabled);
    for (var i = 0; i < newNodes.length; i++) {
      if (detailsBtn) foot.insertBefore(newNodes[i], detailsBtn);
      else foot.appendChild(newNodes[i]);
    }
    clearToggleErrorNear(tile);
  }

  function syncCatalogModal(modal, isEnabled, force) {
    if (!modal || modal.getAttribute("data-plugin-can-toggle") !== "1") return;
    var box = modal.querySelector("[data-mp-aside-actions]");
    if (!box) return;
    var hasBusy = !!box.querySelector('button[aria-busy="true"]');
    var hasExpectedForm = isEnabled
      ? !!box.querySelector('form[data-plugin-toggle-action="off"]')
      : !!box.querySelector('form[data-plugin-toggle-action="on"]');
    if (!force && !hasBusy && hasExpectedForm) return;

    var slug = modal.getAttribute("data-plugin-detail") || "";
    var name = modal.getAttribute("data-plugin-name") || slug;
    var openHref = modal.getAttribute("data-plugin-open-href") || ("/app/marketplace/" + slug);
    var isFree = modal.getAttribute("data-plugin-free") === "1";
    var creditLabel = modal.getAttribute("data-plugin-credit-label") || "";
    var hadFocusInside = !!(document.activeElement && box.contains(document.activeElement));

    while (box.firstChild) box.removeChild(box.firstChild);
    if (isEnabled) {
      var openA = document.createElement("a");
      openA.className = "btn btn-sm";
      openA.setAttribute("href", openHref);
      openA.textContent = "Open " + name + " \u2192";
      box.appendChild(openA);

      var pill = document.createElement("span");
      pill.className = "mp-sub-active-pill";
      pill.textContent = isFree ? "\u2713 Free \u00b7 Enabled" : ("\u2713 Enabled \u00b7 " + creditLabel);
      box.appendChild(pill);

      var offForm = document.createElement("form");
      offForm.setAttribute("method", "POST");
      offForm.setAttribute("action", "/app/marketplace/plugins/" + encodeURIComponent(slug) + "/unsubscribe");
      offForm.setAttribute("data-plugin-toggle-form", slug);
      offForm.setAttribute("data-plugin-toggle-action", "off");
      offForm.appendChild(createHiddenInput("return_to", "marketplace"));
      var offBtn = document.createElement("button");
      offBtn.className = "ghost btn btn-xs mp-danger-ghost";
      offBtn.type = "submit";
      offBtn.textContent = "Turn off " + name;
      offForm.appendChild(offBtn);
      box.appendChild(offForm);
      if (hadFocusInside && modal.classList.contains("is-open")) {
        try { openA.focus({preventScroll: true}); } catch (e) {}
      }
    } else {
      var onForm = document.createElement("form");
      onForm.setAttribute("method", "POST");
      onForm.setAttribute("action", "/app/marketplace/plugins/" + encodeURIComponent(slug) + "/subscribe");
      onForm.setAttribute("data-plugin-toggle-form", slug);
      onForm.setAttribute("data-plugin-toggle-action", "on");
      var onBtn = document.createElement("button");
      onBtn.className = "btn btn-sm";
      onBtn.type = "submit";
      onBtn.textContent = isFree ? ("Enable " + name + " (Free)") : ("Enable " + name);
      onForm.appendChild(onBtn);
      box.appendChild(onForm);
      if (hadFocusInside && modal.classList.contains("is-open")) {
        try { onBtn.focus({preventScroll: true}); } catch (e) {}
      }
    }
    clearToggleErrorNear(box.parentNode);
  }

  function syncMarketplaceSummaryUI(activeCount, allAIEnabled) {
    var count = typeof activeCount === "number" ? activeCount : 0;
    var heroActions = document.querySelector("[data-mp-hero-actions]");
    if (heroActions) {
      var openBtn = heroActions.querySelector("[data-mp-open-plugins]");
      if (count > 0) {
        if (!openBtn) {
          openBtn = document.createElement("a");
          openBtn.className = "btn btn-sm";
          openBtn.setAttribute("href", "/app/plugins");
          openBtn.setAttribute("data-mp-open-plugins", "");
          var openTip = "Plugins \u2014 Open your enabled plugin workspaces";
          openBtn.setAttribute("title", openTip);
          openBtn.setAttribute("data-plugin-tip", openTip);
          heroActions.insertBefore(openBtn, heroActions.firstChild);
        }
        openBtn.textContent = "Open Plugins (" + count + " active) \u2192";
      } else if (openBtn && openBtn.parentNode) {
        openBtn.parentNode.removeChild(openBtn);
      }

      var canBilling = heroActions.getAttribute("data-can-billing") === "1";
      var enableAllForm = heroActions.querySelector("[data-mp-enable-all-form]");
      if (allAIEnabled) {
        if (enableAllForm && enableAllForm.parentNode) {
          enableAllForm.parentNode.removeChild(enableAllForm);
        }
      } else if (canBilling) {
        if (!enableAllForm) {
          enableAllForm = document.createElement("form");
          enableAllForm.setAttribute("method", "POST");
          enableAllForm.setAttribute("action", "/app/marketplace/plugins/bundle/subscribe");
          enableAllForm.setAttribute("data-mp-enable-all-form", "");
          enableAllForm.setAttribute("data-plugin-toggle-form", "bundle");
          enableAllForm.setAttribute("data-plugin-toggle-action", "on");
          enableAllForm.appendChild(createHiddenInput("return_to", "marketplace"));
          var allBtn = document.createElement("button");
          allBtn.className = "ghost btn btn-sm";
          allBtn.type = "submit";
          allBtn.setAttribute("data-enable-all-btn", "");
          var allTip = "Enable all AI plugins in one click using your shared monthly credit pool";
          allBtn.setAttribute("title", allTip);
          allBtn.setAttribute("data-plugin-tip", allTip);
          allBtn.textContent = "Enable all AI plugins";
          enableAllForm.appendChild(allBtn);
          var creditsLink = heroActions.querySelector("[data-mp-credits-link]");
          if (creditsLink) heroActions.insertBefore(enableAllForm, creditsLink);
          else heroActions.appendChild(enableAllForm);
        } else {
          var existingBtn = enableAllForm.querySelector("[data-enable-all-btn]");
          if (existingBtn) {
            existingBtn.disabled = false;
            existingBtn.removeAttribute("aria-busy");
          }
        }
      }
      clearToggleErrorNear(heroActions.parentNode);
    }

    var dirTitleGroup = document.querySelector("[data-mp-dir-title-group]");
    if (dirTitleGroup) {
      var activePill = dirTitleGroup.querySelector("[data-mp-active-pill]");
      if (count > 0) {
        if (!activePill) {
          activePill = document.createElement("span");
          activePill.className = "mp-dir-active-pill";
          activePill.setAttribute("data-mp-active-pill", "");
          dirTitleGroup.appendChild(activePill);
        }
        activePill.textContent = count + " enabled";
      } else if (activePill && activePill.parentNode) {
        activePill.parentNode.removeChild(activePill);
      }
    }

    var emptyCard = document.querySelector("[data-mp-plugins-empty]");
    if (emptyCard) {
      var emptyTitle = emptyCard.querySelector("[data-mp-empty-title]");
      if (emptyTitle) {
        emptyTitle.textContent = count > 0
          ? (count === 1 ? "1 plugin enabled" : (count + " plugins enabled"))
          : "No plugins enabled yet";
      }
      var emptyActions = emptyCard.querySelector("[data-mp-empty-actions]");
      if (emptyActions) {
        var openPluginsBtn = emptyActions.querySelector("[data-mp-open-plugins]");
        if (count > 0) {
          if (!openPluginsBtn) {
            openPluginsBtn = document.createElement("a");
            openPluginsBtn.className = "btn btn-sm";
            openPluginsBtn.setAttribute("href", "/app/plugins");
            openPluginsBtn.setAttribute("data-mp-open-plugins", "");
            emptyActions.insertBefore(openPluginsBtn, emptyActions.firstChild);
          }
          openPluginsBtn.textContent = "Open Plugins (" + count + " active) \u2192";
          var browseBtn = emptyActions.querySelector('a[href="/app/marketplace"]');
          if (browseBtn) browseBtn.classList.add("ghost");
        } else {
          if (openPluginsBtn && openPluginsBtn.parentNode) {
            openPluginsBtn.parentNode.removeChild(openPluginsBtn);
          }
          var browseBtn2 = emptyActions.querySelector('a[href="/app/marketplace"]');
          if (browseBtn2) browseBtn2.classList.remove("ghost");
        }
      }
    }
  }

  function handleMarketplaceToggleSubmit(ev, form) {
    var slug = form.getAttribute("data-plugin-toggle-form") || "";
    if (!slug) return false;
    var submitBtn = ev.submitter || form.querySelector('button[type="submit"], button:not([type])');
    ev.preventDefault();
    if (inflightPluginToggles[slug] || (slug !== "bundle" && inflightPluginToggles["bundle"])) {
      return true;
    }
    hideActivePluginTooltip();
    var errorHost = form.closest("[data-plugin-tile]") || form.closest(".mp-detail-aside") || (form.closest("[data-mp-hero-actions]") ? form.closest("[data-mp-hero-actions]").parentNode : form.parentNode);
    clearToggleErrorNear(errorHost);

    inflightPluginToggles[slug] = true;
    if (submitBtn) {
      submitBtn.disabled = true;
      submitBtn.setAttribute("aria-busy", "true");
    }

    var params = new URLSearchParams();
    try {
      var fd = new FormData(form);
      fd.forEach(function (val, key) {
        if (typeof val === "string") params.append(key, val);
      });
    } catch (e) {}

    var endpoint = form.getAttribute("action") || form.action;
    var wantOn = form.getAttribute("data-plugin-toggle-action") === "on";
    fetch(endpoint, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Accept": "application/json",
        "Content-Type": "application/x-www-form-urlencoded; charset=UTF-8"
      },
      body: params.toString()
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        if (!res.ok) {
          if (res.status === 402 && data && data.upgrade_url) {
            delete inflightPluginToggles[slug];
            location.assign(data.upgrade_url);
            return null;
          }
          throw new Error((data && data.error) || ("Request failed (" + res.status + ")"));
        }
        return data || {};
      });
    }).then(function (data) {
      if (!data) return;
      if (data && data.mode === "checkout" && data.url) {
        delete inflightPluginToggles[slug];
        location.assign(data.url);
        return;
      }
      delete inflightPluginToggles[slug];
      clearSoftCache();
      if (window.__step23Live && typeof window.__step23Live.refresh === "function") {
        window.__step23Live.refresh();
      }
      var hasSlugs = Array.isArray(data.enabled_slugs);
      var enabledMap = Object.create(null);
      if (hasSlugs) {
        for (var i = 0; i < data.enabled_slugs.length; i++) {
          enabledMap[String(data.enabled_slugs[i])] = true;
        }
      }
      var resolvedSlug = String(data.slug || slug);
      var tiles = document.querySelectorAll("[data-plugin-tile]");
      for (var t = 0; t < tiles.length; t++) {
        var tSlug = tiles[t].getAttribute("data-plugin-tile") || "";
        if (inflightPluginToggles[tSlug]) continue;
        if (hasSlugs) {
          syncCatalogTile(tiles[t], !!enabledMap[tSlug], tSlug === slug || tSlug === resolvedSlug || slug === "bundle");
        } else if (tSlug === slug || tSlug === resolvedSlug) {
          syncCatalogTile(tiles[t], wantOn, true);
        }
      }
      var modals = document.querySelectorAll("[data-plugin-detail]");
      for (var m = 0; m < modals.length; m++) {
        var mSlug = modals[m].getAttribute("data-plugin-detail") || "";
        if (inflightPluginToggles[mSlug]) continue;
        if (hasSlugs) {
          syncCatalogModal(modals[m], !!enabledMap[mSlug], mSlug === slug || mSlug === resolvedSlug || slug === "bundle");
        } else if (mSlug === slug || mSlug === resolvedSlug) {
          syncCatalogModal(modals[m], wantOn, true);
        }
      }
      if (typeof data.active_plugin_count === "number") {
        syncMarketplaceSummaryUI(data.active_plugin_count, !!data.all_ai_enabled);
      } else if (slug === "bundle" && submitBtn && submitBtn.isConnected) {
        submitBtn.disabled = false;
        submitBtn.removeAttribute("aria-busy");
      }
    }).catch(function (err) {
      delete inflightPluginToggles[slug];
      if (submitBtn && submitBtn.isConnected) {
        submitBtn.disabled = false;
        submitBtn.removeAttribute("aria-busy");
      }
      showToggleErrorNear(errorHost, (err && err.message) || "Could not update plugin. Please try again.");
    });
    return true;
  }

  function updateInheritedBadgeInRow(rowEl, disabled, text) {
    if (!rowEl) return;
    var scopeCopy = rowEl.classList.contains("mp-scope-row")
      ? rowEl.querySelector(":scope > div > p.muted")
      : null;
    if (scopeCopy) {
      if (disabled && text) {
        scopeCopy.textContent = text;
      } else {
        var btn = rowEl.querySelector("button[type='submit']");
        var isTeam = !!rowEl.querySelector('input[name="team_id"]');
        var isOn = btn && btn.textContent && btn.textContent.toLowerCase().indexOf("disable") === 0;
        if (isTeam) {
          scopeCopy.textContent = isOn ? "Active for team members" : "Disabled for this team";
        } else {
          scopeCopy.textContent = isOn ? "Active for squad members" : "Disabled for this squad";
        }
      }
      return;
    }
    var infoDiv = rowEl.querySelector(".subgroup-head > div:first-child");
    if (!infoDiv) return;
    var badges = infoDiv.querySelectorAll(".badge");
    var existing = null;
    for (var i = 0; i < badges.length; i++) {
      var bText = (badges[i].textContent || "").trim();
      if (badges[i].hasAttribute("data-inherited-badge") || bText.indexOf("Paused at ") === 0 || bText.indexOf("Disabled at ") === 0) {
        existing = badges[i];
        break;
      }
    }
    if (disabled) {
      if (!existing) {
        existing = document.createElement("span");
        existing.className = "badge";
        existing.setAttribute("data-inherited-badge", "1");
        infoDiv.appendChild(document.createTextNode(" "));
        infoDiv.appendChild(existing);
      }
      existing.textContent = text || "Paused at org level";
    } else if (existing && existing.parentNode) {
      existing.parentNode.removeChild(existing);
    }
  }

  function syncPluginSettingsScopeUI(actionVal, form, submitBtn, nextOn, data) {
    var enInput = form.querySelector('input[name="enabled"]');
    if (enInput) enInput.value = nextOn ? "0" : "1";

    if (submitBtn) {
      submitBtn.disabled = false;
      submitBtn.removeAttribute("aria-busy");
      if (submitBtn.getAttribute("role") === "switch") {
        submitBtn.classList.toggle("is-on", nextOn);
        submitBtn.setAttribute("aria-checked", nextOn ? "true" : "false");
        var lbl = submitBtn.querySelector(".switch-label");
        if (lbl) {
          if (actionVal === "prsync_member_toggle") {
            lbl.textContent = nextOn ? "Enabled" : "Paused";
          } else if (actionVal === "org_toggle" || actionVal === "plugin_org_toggle") {
            lbl.textContent = nextOn ? "Org Enabled" : "Org Disabled";
          } else if (actionVal === "team_toggle" || actionVal === "plugin_team_toggle") {
            lbl.textContent = nextOn ? "Team Enabled" : "Team Disabled";
          } else if (actionVal === "squad_toggle") {
            lbl.textContent = nextOn ? "Squad Enabled" : "Squad Disabled";
          } else if (actionVal === "plugin_squad_toggle") {
            var curText = (lbl.textContent || "").trim();
            var prefix = curText.replace(/\s*(Enabled|Disabled)$/i, "") || "LastLook";
            lbl.textContent = prefix + (nextOn ? " Enabled" : " Disabled");
          }
        }
      } else {
        if (actionVal === "org_toggle") {
          submitBtn.textContent = nextOn ? "Disable for org" : "Enable for org";
        } else if (actionVal === "team_toggle") {
          submitBtn.textContent = nextOn ? "Disable team" : "Enable team";
        } else if (actionVal === "squad_toggle") {
          submitBtn.textContent = nextOn ? "Disable squad" : "Enable squad";
        }
      }
    }

    if (actionVal === "prsync_member_toggle") {
      var personalBadge = document.querySelector("#prsync-personal .subgroup-head > .badge");
      if (personalBadge) {
        personalBadge.textContent = nextOn ? "On for your sessions" : "Paused for your sessions";
      }
    }

    if (data && typeof data.effective_for_me === "boolean") {
      var verdictPill = document.querySelector("main .lastlook-verdict-pill");
      if (verdictPill) {
        verdictPill.classList.toggle("is-safe", data.effective_for_me);
        verdictPill.classList.toggle("is-warn", !data.effective_for_me);
        verdictPill.textContent = data.effective_for_me
          ? (data.active_label || "Enabled for your account")
          : (data.blocked_reason || "Disabled");
      }
    }

    if (data && typeof data.org_enabled === "boolean" && data.slug) {
      var tabHref = "/app/marketplace/" + data.slug;
      var subbarTabs = document.querySelectorAll(".mp-subbar-tabs a.mp-tab");
      for (var st = 0; st < subbarTabs.length; st++) {
        if (subbarTabs[st].getAttribute("href") !== tabHref) continue;
        var existingBadge = subbarTabs[st].querySelector(".mp-tab-pill, .mp-tab-dot");
        if (!data.org_enabled) {
          var offSpan = document.createElement("span");
          offSpan.className = "mp-tab-pill is-canceling";
          offSpan.textContent = "Off";
          if (existingBadge && existingBadge.parentNode) existingBadge.parentNode.replaceChild(offSpan, existingBadge);
          else subbarTabs[st].appendChild(offSpan);
        } else if (data.free) {
          var freeSpan = document.createElement("span");
          freeSpan.className = "mp-tab-pill";
          freeSpan.textContent = "Free";
          if (existingBadge && existingBadge.parentNode) existingBadge.parentNode.replaceChild(freeSpan, existingBadge);
          else subbarTabs[st].appendChild(freeSpan);
        } else {
          var dotSpan = document.createElement("span");
          dotSpan.className = "mp-tab-dot";
          dotSpan.setAttribute("aria-hidden", "true");
          if (existingBadge && existingBadge.parentNode) existingBadge.parentNode.replaceChild(dotSpan, existingBadge);
          else subbarTabs[st].appendChild(dotSpan);
        }
      }
    }

    if (data && data.teams && typeof data.teams === "object") {
      var teamForms = document.querySelectorAll('form input[name="action"][value="team_toggle"]');
      for (var tf = 0; tf < teamForms.length; tf++) {
        var f = teamForms[tf].form;
        if (!f) continue;
        var tidInp = f.querySelector('input[name="team_id"]');
        var tid = tidInp ? tidInp.value : "";
        if (!tid || !Object.prototype.hasOwnProperty.call(data.teams, tid)) continue;
        var tState = data.teams[tid];
        var tRow = f.closest(".subgroup-card, .mp-scope-row");
        updateInheritedBadgeInRow(tRow, !!tState.inherited_disabled, tState.inherited_disabled ? "Paused at org level" : "");
      }
    }

    if (data && data.squads && typeof data.squads === "object") {
      var squadForms = document.querySelectorAll('form input[name="action"][value="squad_toggle"]');
      for (var sf = 0; sf < squadForms.length; sf++) {
        var f2 = squadForms[sf].form;
        if (!f2) continue;
        var sidInp = f2.querySelector('input[name="squad_id"]');
        var sid = sidInp ? sidInp.value : "";
        if (!sid || !Object.prototype.hasOwnProperty.call(data.squads, sid)) continue;
        var sState = data.squads[sid];
        var sRow = f2.closest(".subgroup-card, .mp-scope-row");
        updateInheritedBadgeInRow(sRow, !!sState.inherited_disabled, sState.inherited_reason || "Paused at org level");
      }
    }
  }

  function matchPluginSettingsToggleAction(form) {
    var actRaw = form.getAttribute("action") || location.pathname;
    var actURL = null;
    try { actURL = new URL(actRaw, location.origin); } catch (e) {}
    if (!actURL || actURL.origin !== location.origin) return "";
    var p = actURL.pathname;
    var actInp = form.querySelector('input[name="action"]');
    var actVal = actInp ? String(actInp.value || "").trim().toLowerCase() : "";
    if (/^\/app\/marketplace\/plugins\/[^/]+\/settings$/.test(p)) {
      if (actVal === "org_toggle" || actVal === "team_toggle" || actVal === "squad_toggle" || actVal === "prsync_member_toggle") {
        return actVal;
      }
    }
    if (p === "/app/settings") {
      if (actVal === "plugin_org_toggle" || actVal === "plugin_team_toggle" || actVal === "plugin_squad_toggle") {
        return actVal;
      }
    }
    return "";
  }

  function handlePluginSettingsToggleSubmit(ev, form, actionVal) {
    var submitBtn = ev.submitter || form.querySelector('button[type="submit"], button:not([type])');
    ev.preventDefault();
    if (submitBtn && submitBtn.getAttribute("aria-busy") === "true") return true;
    hideActivePluginTooltip();
    var errorHost = form.closest(".subgroup-card, .mp-scope-row") || form.parentNode;
    clearToggleErrorNear(errorHost);

    if (submitBtn) {
      submitBtn.disabled = true;
      submitBtn.setAttribute("aria-busy", "true");
    }

    var params = new URLSearchParams();
    try {
      var fd = new FormData(form);
      fd.forEach(function (val, key) {
        if (typeof val === "string") params.append(key, val);
      });
    } catch (e) {}
    var wantedOn = params.get("enabled") === "1" || params.get("enabled") === "true";

    fetch(form.getAttribute("action") || form.action, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Accept": "application/json",
        "Content-Type": "application/x-www-form-urlencoded; charset=UTF-8"
      },
      body: params.toString()
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        if (!res.ok) {
          if (res.status === 402 && data && data.upgrade_url) {
            delete inflightPluginToggles[slug];
            location.assign(data.upgrade_url);
            return null;
          }
          throw new Error((data && data.error) || ("Request failed (" + res.status + ")"));
        }
        return data || {};
      });
    }).then(function (data) {
      var nextOn = wantedOn;
      if (actionVal === "prsync_member_toggle" && typeof data.personal_enabled === "boolean") {
        nextOn = data.personal_enabled;
      } else if (typeof data.enabled === "boolean") {
        nextOn = data.enabled;
      }
      syncPluginSettingsScopeUI(actionVal, form, submitBtn, nextOn, data);
      clearSoftCache();
      if (window.__step23Live && typeof window.__step23Live.refresh === "function") {
        window.__step23Live.refresh();
      }
    }).catch(function (err) {
      if (submitBtn && submitBtn.isConnected) {
        submitBtn.disabled = false;
        submitBtn.removeAttribute("aria-busy");
      }
      showToggleErrorNear(errorHost, (err && err.message) || "Could not update setting. Please try again.");
    });
    return true;
  }

  document.addEventListener("submit", function (ev) {
    if (ev.defaultPrevented) return;
    var form = ev.target;
    if (!form || !form.tagName || form.tagName.toLowerCase() !== "form") return;
    var method = (form.getAttribute("method") || "get").toLowerCase();
    if (method !== "post") return;
    if (form.hasAttribute("data-plugin-toggle-form")) {
      handleMarketplaceToggleSubmit(ev, form);
      return;
    }
    var settingsToggleAction = matchPluginSettingsToggleAction(form);
    if (settingsToggleAction) {
      handlePluginSettingsToggleSubmit(ev, form, settingsToggleAction);
    }
  });

})();

(function () {
  function clearSoftCache() { if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === 'function') window.__step23SoftNav.clearCache(); }
  if (!window.__step23ShareUI) {
    (function () {
      var popEl = null;
      var activeBtn = null;
      var activeCtx = null;
      var visRankMap = {private: 0, squad: 1, team: 2, org: 3, public: 4};
      var discRankMap = {hidden: 0, squad: 1, team: 2, org: 3};
      var visDescMap = {
        private: "Private \u2014 only you can open this link",
        squad: "Squad only \u2014 members of your squads can open",
        team: "Team only \u2014 members of your teams can open",
        org: "Org only \u2014 everyone in your organization can open",
        public: "Public \u2014 anyone with the link can open"
      };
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
      function closePop() {
        if (popEl) popEl.hidden = true;
        if (activeBtn) { activeBtn.setAttribute("aria-expanded", "false"); activeBtn = null; }
        activeCtx = null;
      }
      function clampDisc(v, d) {
        var vr = visRankMap[v] || 0;
        var dr = discRankMap[d] || 0;
        if (dr <= vr) return d || "hidden";
        return vr >= 2 ? "team" : (vr === 1 ? "squad" : "hidden");
      }
      function syncDiscOpts(visVal, discSel) {
        if (!discSel) return;
        var vr = visRankMap[visVal] || 0;
        var opts = discSel.querySelectorAll("option");
        for (var i = 0; i < opts.length; i++) opts[i].disabled = (discRankMap[opts[i].value] || 0) > vr;
        discSel.value = clampDisc(visVal, discSel.value || "hidden");
      }
      function flashNote(el, txt, isErr) {
        if (!el) return;
        el.textContent = txt;
        el.classList.toggle("is-err", !!isErr);
        el.hidden = false;
        clearTimeout(el.__t);
        el.__t = setTimeout(function () { el.hidden = true; }, 1600);
      }
      function syncDomAfterSave(ctx, nextV, nextD) {
        clearSoftCache();
        var visClasses = ["is-vis-private", "is-vis-squad", "is-vis-team", "is-vis-org", "is-vis-public"];
        var chipClasses = ["chip-vis-private", "chip-vis-squad", "chip-vis-team", "chip-vis-org", "chip-vis-public"];
        if (ctx.kind === "session" && ctx.sessionID) {
          var isDetail = !!document.querySelector("[data-session-detail-hero]");
          var shBtns = document.querySelectorAll(".js-share-item");
          for (var sb = 0; sb < shBtns.length; sb++) {
            if (isDetail || shBtns[sb].getAttribute("data-session-id") === ctx.sessionID) {
              shBtns[sb].setAttribute("data-visibility", nextV);
              shBtns[sb].setAttribute("data-discoverability", nextD);
            }
          }
          var sBoxes = document.querySelectorAll("[data-session-access]");
          for (var s = 0; s < sBoxes.length; s++) {
            if (!isDetail && sBoxes[s].getAttribute("data-session-access") !== ctx.sessionID) continue;
            var sv = sBoxes[s].querySelector(".js-session-vis");
            var sd = sBoxes[s].querySelector(".js-session-disc");
            if (sv) { sv.value = nextV; sv.setAttribute("data-prev", nextV); }
            if (sd) { sd.value = nextD; syncDiscOpts(nextV, sd); sd.setAttribute("data-prev", sd.value); }
            var host = sBoxes[s].closest ? sBoxes[s].closest("li.session-card, section.card") : null;
            if (host) {
              var vc = host.querySelector("[data-session-vis-chip]");
              var dc = host.querySelector("[data-session-disc-chip]");
              if (vc) {
                for (var c1 = 0; c1 < chipClasses.length; c1++) vc.classList.remove(chipClasses[c1]);
                vc.classList.add("chip-vis-" + nextV);
                vc.classList.remove("is-mixed");
                vc.textContent = nextV;
              }
              if (dc) { dc.classList.remove("is-mixed"); dc.textContent = nextD; }
            }
          }
        }
        if (ctx.shareID) {
          var rBtns = document.querySelectorAll('.js-share-item[data-share-id="' + ctx.shareID.replace(/"/g, "") + '"]');
          for (var rb = 0; rb < rBtns.length; rb++) {
            rBtns[rb].setAttribute("data-visibility", nextV);
            rBtns[rb].setAttribute("data-discoverability", nextD);
          }
          var rVis = document.querySelectorAll('.js-run-vis[data-share-id="' + ctx.shareID.replace(/"/g, "") + '"]');
          for (var r = 0; r < rVis.length; r++) {
            var rv = rVis[r];
            rv.value = nextV;
            rv.setAttribute("data-prev", nextV);
            for (var vcIdx = 0; vcIdx < visClasses.length; vcIdx++) rv.classList.remove(visClasses[vcIdx]);
            rv.classList.add("is-vis-" + nextV);
            var h = rv.closest ? rv.closest("[data-run-access]") : null;
            var rd = h ? h.querySelector(".js-run-disc") : null;
            if (rd) { rd.value = nextD; syncDiscOpts(nextV, rd); rd.setAttribute("data-prev", rd.value); }
          }
        }
      }
      function positionPop(anchor) {
        if (!popEl || !anchor || !anchor.getBoundingClientRect) return;
        var rect = anchor.getBoundingClientRect();
        var vw = window.innerWidth || document.documentElement.clientWidth || 360;
        var vh = window.innerHeight || document.documentElement.clientHeight || 640;
        var popW = popEl.offsetWidth || Math.min(368, vw - 24);
        var popH = popEl.offsetHeight || 220;
        var left = Math.round(rect.right - popW);
        if (left < 12) left = Math.max(12, Math.round(rect.left));
        if (left + popW > vw - 12) left = Math.max(12, vw - popW - 12);
        var top = Math.round(rect.bottom + 8);
        if (top + popH > vh - 12 && rect.top > popH + 16) top = Math.max(12, Math.round(rect.top - popH - 8));
        popEl.style.left = left + "px";
        popEl.style.top = top + "px";
      }
      function ensurePop() {
        if (popEl && popEl.isConnected) return popEl;
        popEl = document.createElement("div");
        popEl.id = "step23-share-pop";
        popEl.className = "share-pop is-floating";
        popEl.setAttribute("role", "dialog");
        popEl.setAttribute("aria-label", "Share");
        popEl.hidden = true;
        popEl.innerHTML =
          '<div class="share-pop-head">' +
            '<div class="share-pop-title-group">' +
              '<strong class="share-pop-title" data-sp-title>Share</strong>' +
              '<span class="chip chip-compact chip-vis" data-sp-badge>private</span>' +
            '</div>' +
            '<button type="button" class="share-pop-close" data-sp-close aria-label="Close share menu">\u00d7</button>' +
          '</div>' +
          '<p class="share-pop-sub" data-sp-sub hidden></p>' +
          '<div class="share-pop-url-row">' +
            '<input type="text" class="share-pop-input" data-sp-url readonly aria-label="Shareable URL">' +
            '<button type="button" class="btn-xs share-pop-copy-btn" data-sp-copy>Copy URL</button>' +
          '</div>' +
          '<div class="share-pop-actions">' +
            '<button type="button" class="ghost btn-xs" data-sp-md>Copy Markdown</button>' +
            '<button type="button" class="ghost btn-xs" data-sp-native hidden>System Share\u2026</button>' +
          '</div>' +
          '<div class="share-pop-access">' +
            '<div class="share-pop-access-row" data-sp-manage>' +
              '<label class="ctrl-pill ctrl-pill-sm"><span class="ctrl-label">Visibility</span>' +
                '<select data-sp-vis aria-label="Visibility">' +
                  '<option value="private">Private</option>' +
                  '<option value="squad">Squad only</option>' +
                  '<option value="team">Team only</option>' +
                  '<option value="org">Org only</option>' +
                  '<option value="public">Public</option>' +
                '</select>' +
              '</label>' +
              '<label class="ctrl-pill ctrl-pill-sm"><span class="ctrl-label">Listed in</span>' +
                '<select data-sp-disc aria-label="Discoverability">' +
                  '<option value="hidden">Hidden</option>' +
                  '<option value="squad">Squad</option>' +
                  '<option value="team">Team</option>' +
                  '<option value="org">Org</option>' +
                '</select>' +
              '</label>' +
              '<span class="access-save-note" data-sp-status hidden></span>' +
            '</div>' +
            '<p class="share-pop-hint" data-sp-hint></p>' +
          '</div>';
        document.body.appendChild(popEl);
        popEl.querySelector("[data-sp-close]").addEventListener("click", closePop);
        var urlIn = popEl.querySelector("[data-sp-url]");
        var copyBtnEl = popEl.querySelector("[data-sp-copy]");
        var mdBtnEl = popEl.querySelector("[data-sp-md]");
        var natBtnEl = popEl.querySelector("[data-sp-native]");
        var visSel = popEl.querySelector("[data-sp-vis]");
        var discSel = popEl.querySelector("[data-sp-disc]");
        var stNote = popEl.querySelector("[data-sp-status]");
        urlIn.addEventListener("click", function () { urlIn.select(); });
        copyBtnEl.addEventListener("click", function () {
          if (!activeCtx) return;
          copyText(activeCtx.url);
          flashCopied(copyBtnEl, "Copy URL");
        });
        mdBtnEl.addEventListener("click", function () {
          if (!activeCtx) return;
          var lbl = (activeCtx.title || (activeCtx.kind === "session" ? "Session" : "Run")).replace(/[\[\]]/g, "");
          copyText("[" + lbl + "](" + activeCtx.url + ")");
          flashCopied(mdBtnEl, "Copy Markdown");
        });
        natBtnEl.addEventListener("click", function () {
          if (!activeCtx || !navigator.share) return;
          navigator.share({title: activeCtx.title || "23step", url: activeCtx.url}).catch(function () {});
        });
        function patchAccess(payload) {
          if (!activeCtx || !activeCtx.canManage) return;
          var ctxRef = activeCtx;
          var ep = ctxRef.kind === "session"
            ? ("/app/sessions/" + encodeURIComponent(ctxRef.sessionID))
            : ("/s/" + encodeURIComponent(ctxRef.shareID));
          if (!ctxRef.sessionID && ctxRef.kind === "session") return;
          if (!ctxRef.shareID && ctxRef.kind !== "session") return;
          fetch(ep, {
            method: "PATCH",
            headers: {"Content-Type": "application/json", "Accept": "application/json"},
            body: JSON.stringify(payload)
          }).then(function (r) {
            if (!r.ok) throw new Error("status");
            return r.json();
          }).then(function (resp) {
            var savedV = resp.visibility || visSel.value || ctxRef.vis;
            var savedD = resp.discoverability || clampDisc(savedV, discSel.value || ctxRef.disc);
            ctxRef.vis = savedV;
            ctxRef.disc = savedD;
            if (ctxRef.btn) {
              ctxRef.btn.setAttribute("data-visibility", savedV);
              ctxRef.btn.setAttribute("data-discoverability", savedD);
            }
            syncDomAfterSave(ctxRef, savedV, savedD);
            flashNote(stNote, "Saved", false);
            renderPop();
          }).catch(function () {
            flashNote(stNote, "Failed", true);
            renderPop();
          });
        }
        visSel.addEventListener("change", function () { syncDiscOpts(visSel.value, discSel); patchAccess({visibility: visSel.value}); });
        discSel.addEventListener("change", function () { patchAccess({discoverability: discSel.value}); });
        document.addEventListener("pointerdown", function (ev) {
          if (!popEl || popEl.hidden) return;
          if (popEl.contains(ev.target)) return;
          if (activeBtn && activeBtn.contains && activeBtn.contains(ev.target)) return;
          closePop();
        });
        document.addEventListener("keydown", function (ev) {
          if (ev.key === "Escape" && popEl && !popEl.hidden) closePop();
        });
        window.addEventListener("step23:navigated", closePop);
        return popEl;
      }
      function renderPop() {
        if (!popEl || !activeCtx) return;
        var c = activeCtx;
        popEl.querySelector("[data-sp-title]").textContent = c.kind === "session" ? "Share Session" : "Share Run";
        var subEl = popEl.querySelector("[data-sp-sub]");
        subEl.textContent = c.title || "";
        subEl.hidden = !c.title;
        var badgeEl = popEl.querySelector("[data-sp-badge]");
        badgeEl.className = "chip chip-compact chip-vis chip-vis-" + (c.vis || "private");
        badgeEl.textContent = c.vis || "private";
        popEl.querySelector("[data-sp-url]").value = c.url;
        popEl.querySelector("[data-sp-native]").hidden = !(typeof navigator !== "undefined" && typeof navigator.share === "function");
        var manageWrap = popEl.querySelector("[data-sp-manage]");
        var visSel = popEl.querySelector("[data-sp-vis]");
        var discSel = popEl.querySelector("[data-sp-disc]");
        var canPatch = c.canManage && ((c.kind === "session" && !!c.sessionID) || (c.kind !== "session" && !!c.shareID));
        manageWrap.hidden = !canPatch;
        if (canPatch) {
          visSel.value = c.vis || "private";
          discSel.value = clampDisc(c.vis || "private", c.disc || "hidden");
          syncDiscOpts(visSel.value, discSel);
        }
        var hintEl = popEl.querySelector("[data-sp-hint]");
        var curV = c.vis || "private";
        if (canPatch && curV === "private") {
          hintEl.textContent = "Currently private \u2014 only you can open this link. Change Visibility above to share with your squad, team, org, or anyone.";
          hintEl.classList.add("is-private-warn");
        } else {
          hintEl.textContent = visDescMap[curV] || ("Visibility: " + curV);
          hintEl.classList.remove("is-private-warn");
        }
      }
      function openForButton(btn) {
        var pop = ensurePop();
        if (activeBtn === btn && !pop.hidden) { closePop(); return; }
        if (activeBtn) activeBtn.setAttribute("aria-expanded", "false");
        activeBtn = btn;
        btn.setAttribute("aria-expanded", "true");
        activeCtx = {
          btn: btn,
          kind: btn.getAttribute("data-share-kind") || "run",
          url: resolveAbsURL(btn.getAttribute("data-share-url") || ""),
          title: btn.getAttribute("data-share-title") || "",
          shareID: btn.getAttribute("data-share-id") || "",
          sessionID: btn.getAttribute("data-session-id") || "",
          vis: btn.getAttribute("data-visibility") || "private",
          disc: btn.getAttribute("data-discoverability") || "hidden",
          canManage: btn.getAttribute("data-can-manage") === "true"
        };
        pop.hidden = false;
        renderPop();
        positionPop(btn);
      }
      document.addEventListener("click", function (ev) {
        var target = ev.target;
        if (!target || typeof target.closest !== "function") return;
        var copyBtn = target.closest(".js-copy-url");
        if (copyBtn) {
          ev.preventDefault();
          ev.stopPropagation();
          copyText(resolveAbsURL(copyBtn.getAttribute("data-copy-url") || ""));
          flashCopied(copyBtn, copyBtn.getAttribute("data-copy-label") || "Copy URL");
          return;
        }
        var shareBtn = target.closest(".js-share-item");
        if (shareBtn) {
          ev.preventDefault();
          ev.stopPropagation();
          openForButton(shareBtn);
        }
      });
      window.__step23ShareUI = {openForButton: openForButton, close: closePop, copyText: copyText};
    })();
  }

})();

(function () {
  if (typeof document === "undefined" || window.__step23OrgSwitcherReady) return;
  window.__step23OrgSwitcherReady = true;

  function clearSoftCache() {
    if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
      window.__step23SoftNav.clearCache();
    }
  }

  function closeOrgMenu(focusBtn) {
    var root = document.querySelector(".topbar [data-org-switcher]");
    if (!root) return;
    var menu = root.querySelector("[data-org-menu]");
    var btn = root.querySelector(".org-switch-btn");
    if (!menu || menu.hidden) return;
    menu.hidden = true;
    if (btn) {
      btn.setAttribute("aria-expanded", "false");
      if (focusBtn) {
        try { btn.focus(); } catch (e) {}
      }
    }
  }

  function openOrgMenu(root) {
    if (!root) return;
    var menu = root.querySelector("[data-org-menu]");
    var btn = root.querySelector(".org-switch-btn");
    if (!menu || !btn) return;
    var profMenu = document.querySelector("[data-profile] [role='menu']");
    var profBtn = document.querySelector("[data-profile] .avatar-btn");
    if (profMenu && !profMenu.hidden) {
      profMenu.hidden = true;
      if (profBtn) profBtn.setAttribute("aria-expanded", "false");
    }
    menu.hidden = false;
    btn.setAttribute("aria-expanded", "true");
    var firstItem = menu.querySelector("button, a");
    if (firstItem) {
      try { firstItem.focus(); } catch (e) {}
    }
  }

  function openCreateDialog() {
    closeOrgMenu(false);
    var dlg = document.querySelector("[data-org-create-dialog]");
    if (!dlg) return;
    var errEl = dlg.querySelector("[data-org-create-err]");
    if (errEl) {
      errEl.textContent = "";
      errEl.hidden = true;
    }
    var inp = dlg.querySelector("[data-org-create-input]");
    if (inp) inp.value = "";
    if (typeof dlg.showModal === "function") {
      if (!dlg.open) dlg.showModal();
    } else {
      dlg.setAttribute("open", "open");
    }
    if (inp) {
      try { inp.focus(); } catch (e) {}
    }
  }

  function closeCreateDialog() {
    var dlg = document.querySelector("[data-org-create-dialog]");
    if (!dlg) return;
    if (typeof dlg.close === "function" && dlg.open) {
      dlg.close();
    } else {
      dlg.removeAttribute("open");
    }
  }

  document.addEventListener("click", function (ev) {
    var target = ev.target;
    if (!target || typeof target.closest !== "function") return;

    var openCreateBtn = target.closest("[data-org-create-open]");
    if (openCreateBtn) {
      ev.preventDefault();
      ev.stopPropagation();
      openCreateDialog();
      return;
    }

    var cancelCreateBtn = target.closest("[data-org-create-cancel]");
    if (cancelCreateBtn) {
      ev.preventDefault();
      closeCreateDialog();
      return;
    }

    if (target.matches && target.matches("dialog[data-org-create-dialog]")) {
      var r = target.getBoundingClientRect();
      if (ev.clientX < r.left || ev.clientX > r.right || ev.clientY < r.top || ev.clientY > r.bottom) {
        closeCreateDialog();
      }
      return;
    }

    var switchBtn = target.closest("[data-org-switcher] .org-switch-btn");
    if (switchBtn) {
      ev.preventDefault();
      ev.stopPropagation();
      var root = switchBtn.closest("[data-org-switcher]");
      var menu = root ? root.querySelector("[data-org-menu]") : null;
      if (menu && menu.hidden) openOrgMenu(root);
      else closeOrgMenu(false);
      return;
    }

    if (!target.closest("[data-org-switcher]")) {
      closeOrgMenu(false);
    }
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape") {
      var menu = document.querySelector(".topbar [data-org-menu]");
      if (menu && !menu.hidden) {
        ev.preventDefault();
        ev.stopPropagation();
        closeOrgMenu(true);
      }
    }
  });

  var pendingLeaveForm = null;
  function ensureLeaveDialog() {
    var dlg = document.getElementById("org-leave-dialog");
    if (dlg) return dlg;
    dlg = document.createElement("dialog");
    dlg.id = "org-leave-dialog";
    dlg.className = "confirm";
    dlg.setAttribute("aria-labelledby", "org-leave-title");
    dlg.innerHTML =
      '<div class="confirm-head"><div>' +
      '<h2 id="org-leave-title">Leave organization?</h2>' +
      '<p class="muted confirm-sub" id="org-leave-msg"></p>' +
      '</div></div>' +
      '<div class="confirm-actions">' +
      '<button type="button" class="ghost" data-org-leave-cancel>Cancel</button>' +
      '<button type="button" class="bad btn-confirm-del" data-org-leave-accept>Leave organization</button>' +
      '</div>';
    document.body.appendChild(dlg);
    dlg.addEventListener("click", function (ev) {
      if (ev.target !== dlg) return;
      var r = dlg.getBoundingClientRect();
      if (ev.clientX < r.left || ev.clientX > r.right || ev.clientY < r.top || ev.clientY > r.bottom) {
        pendingLeaveForm = null;
        if (typeof dlg.close === "function" && dlg.open) dlg.close();
        else dlg.removeAttribute("open");
      }
    });
    dlg.querySelector("[data-org-leave-cancel]").addEventListener("click", function () {
      pendingLeaveForm = null;
      if (typeof dlg.close === "function" && dlg.open) dlg.close();
      else dlg.removeAttribute("open");
    });
    dlg.querySelector("[data-org-leave-accept]").addEventListener("click", function () {
      var form = pendingLeaveForm;
      pendingLeaveForm = null;
      if (typeof dlg.close === "function" && dlg.open) dlg.close();
      else dlg.removeAttribute("open");
      if (!form) return;
      clearSoftCache();
      form.setAttribute("data-leave-approved", "1");
      if (typeof form.requestSubmit === "function") form.requestSubmit();
      else form.submit();
    });
    return dlg;
  }

  document.addEventListener("submit", function (ev) {
    var form = ev.target;
    if (!form || !form.tagName || form.tagName.toLowerCase() !== "form") return;

    if (form.hasAttribute("data-org-switch-form")) {
      clearSoftCache();
      return;
    }

    if (form.hasAttribute("data-confirm-leave")) {
      if (form.getAttribute("data-leave-approved") === "1") {
        form.removeAttribute("data-leave-approved");
        clearSoftCache();
        return;
      }
      ev.preventDefault();
      var orgName = form.getAttribute("data-confirm-leave") || "this organization";
      var dlg = ensureLeaveDialog();
      pendingLeaveForm = form;
      var msgEl = dlg.querySelector("#org-leave-msg");
      if (msgEl) {
        msgEl.textContent = "Are you sure you want to leave " + orgName + "? You will lose access to its runs, teams, squads, and OAuth sessions, and be switched to your next workspace.";
      }
      if (typeof dlg.showModal === "function") {
        if (!dlg.open) dlg.showModal();
      } else {
        dlg.setAttribute("open", "open");
      }
      var cancelBtn = dlg.querySelector("[data-org-leave-cancel]");
      if (cancelBtn) {
        try { cancelBtn.focus(); } catch (e) {}
      }
      return;
    }

    if (form.hasAttribute("data-org-create-form")) {
      if (!window.fetch) {
        clearSoftCache();
        return;
      }
      ev.preventDefault();
      var submitBtn = form.querySelector('button[type="submit"]');
      var errEl = form.querySelector("[data-org-create-err]");
      if (errEl) {
        errEl.textContent = "";
        errEl.hidden = true;
      }
      if (submitBtn) {
        submitBtn.disabled = true;
        submitBtn.setAttribute("aria-busy", "true");
      }
      var params = new URLSearchParams();
      try {
        var fd = new FormData(form);
        fd.forEach(function (val, key) {
          if (typeof val === "string") params.append(key, val);
        });
      } catch (e) {}
      fetch(form.getAttribute("action") || "/app/orgs", {
        method: "POST",
        credentials: "same-origin",
        headers: {
          "Accept": "application/json",
          "Content-Type": "application/x-www-form-urlencoded; charset=UTF-8"
        },
        body: params.toString()
      }).then(function (res) {
        return res.json().catch(function () { return {}; }).then(function (data) {
          if (!res.ok) {
            throw new Error((data && data.error) || ("Could not create organization (" + res.status + ")"));
          }
          return data || {};
        });
      }).then(function (data) {
        clearSoftCache();
        closeCreateDialog();
        location.assign((data && data.redirect) || "/app/organization");
      }).catch(function (err) {
        if (submitBtn) {
          submitBtn.disabled = false;
          submitBtn.removeAttribute("aria-busy");
        }
        if (errEl) {
          errEl.textContent = (err && err.message) || "Could not create organization.";
          errEl.hidden = false;
        }
      });
    }
  });
})();

(function () {
  if (typeof document === "undefined") return;
  if (window.__step23CodeStampPreviewBound) return;
  window.__step23CodeStampPreviewBound = true;

  function replaceSVG(host, svgStr) {
    if (!host || !svgStr) return;
    try {
      var doc = new DOMParser().parseFromString(svgStr, "image/svg+xml");
      if (doc && doc.documentElement && doc.documentElement.nodeName.toLowerCase() === "svg" && !doc.querySelector("parsererror")) {
        var node = document.importNode(doc.documentElement, true);
        host.textContent = "";
        host.appendChild(node);
      }
    } catch (e) {}
  }

  function pickPrimary(checkedPlugins, preferred, currentPrimary) {
    var i;
    if (preferred) {
      for (i = 0; i < checkedPlugins.length; i++) {
        if (checkedPlugins[i].id === preferred) return preferred;
      }
    }
    if (currentPrimary) {
      for (i = 0; i < checkedPlugins.length; i++) {
        if (checkedPlugins[i].id === currentPrimary) return currentPrimary;
      }
    }
    for (i = 0; i < checkedPlugins.length; i++) {
      if (checkedPlugins[i].active && checkedPlugins[i].id === "lastlook") return "lastlook";
    }
    for (i = 0; i < checkedPlugins.length; i++) {
      if (checkedPlugins[i].active) return checkedPlugins[i].id;
    }
    for (i = 0; i < checkedPlugins.length; i++) {
      if (checkedPlugins[i].id === "lastlook") return "lastlook";
    }
    return checkedPlugins.length ? checkedPlugins[0].id : "";
  }

  function formatInactiveNote(names) {
    if (!names || !names.length) return "";
    if (names.length === 1) {
      return "Preview includes an example for " + names[0] + ". Enable it in Marketplace to run it live on your PRs.";
    }
    return "Preview includes examples for " + names.join(", ") + ". Enable them in Marketplace to run them live on your PRs.";
  }

  function rebuildTabs(tabsEl, checkedPlugins, primaryID, showTabs) {
    if (!tabsEl) return;
    tabsEl.hidden = !showTabs;
    tabsEl.textContent = "";
    if (!showTabs) return;
    var lbl = document.createElement("span");
    lbl.className = "prsync-preview-tabs-label";
    lbl.textContent = "Example highlights:";
    tabsEl.appendChild(lbl);
    for (var i = 0; i < checkedPlugins.length; i++) {
      var p = checkedPlugins[i];
      var btn = document.createElement("button");
      btn.type = "button";
      btn.setAttribute("role", "tab");
      var isActive = p.id === primaryID;
      btn.className = "prsync-preview-tab" + (isActive ? " is-active" : "");
      btn.setAttribute("aria-selected", isActive ? "true" : "false");
      btn.setAttribute("data-codestamp-focus-plugin", p.id);
      btn.textContent = p.name;
      tabsEl.appendChild(btn);
    }
  }

  function fetchPreview(previewEl, pluginsCSV, primaryID, includeHighlights, hidePaths) {
    var seq = (previewEl.__csPreviewSeq || 0) + 1;
    previewEl.__csPreviewSeq = seq;
    var svgHost = previewEl.querySelector("[data-codestamp-svg-host]");
    var compactHost = previewEl.querySelector("[data-codestamp-compact-svg-host]");
    if (svgHost) svgHost.setAttribute("aria-busy", "true");

    var qs = new URLSearchParams();
    qs.set("plugins", pluginsCSV || "");
    if (primaryID) qs.set("primary", primaryID);
    qs.set("highlights", includeHighlights ? "1" : "0");
    qs.set("hide_paths", hidePaths ? "1" : "0");

    fetch("/app/marketplace/codestamp/preview?" + qs.toString(), {
      method: "GET",
      credentials: "same-origin",
      headers: { "Accept": "application/json" }
    }).then(function (res) {
      if (!res.ok) return null;
      return res.json().catch(function () { return null; });
    }).then(function (data) {
      if (!data || !previewEl.isConnected || previewEl.__csPreviewSeq !== seq) return;
      if (data.svg) replaceSVG(svgHost, data.svg);
      if (data.compact_svg) replaceSVG(compactHost, data.compact_svg);
      if (typeof data.primary === "string") {
        previewEl.setAttribute("data-codestamp-primary", data.primary);
      }
    }).catch(function () {}).then(function () {
      if (svgHost && previewEl.__csPreviewSeq === seq) {
        svgHost.removeAttribute("aria-busy");
      }
    });
  }

  document.addEventListener("change", function (ev) {
    var target = ev.target;
    if (!target || !target.closest) return;
    var form = target.closest("form[data-codestamp-config-form]");
    if (!form) return;
    var previewEl = document.querySelector("[data-codestamp-preview]");
    if (!previewEl) return;

    var commitsInp = form.querySelector('input[name="include_commits"]');
    var prsInp = form.querySelector('input[name="include_prs"]');
    var hlInp = form.querySelector('input[name="include_pr_previews"]');
    var hpInp = form.querySelector('input[name="preview_hide_paths"]');
    var includeCommits = commitsInp ? !!commitsInp.checked : true;
    var includePRs = prsInp ? !!prsInp.checked : true;
    var includeHighlights = hlInp ? !!hlInp.checked : true;
    var hidePaths = hpInp ? !!hpInp.checked : false;

    var checkedPlugins = [];
    var inactiveNames = [];
    var pluginInputs = form.querySelectorAll("input[data-codestamp-plugin]");
    for (var i = 0; i < pluginInputs.length; i++) {
      var inp = pluginInputs[i];
      if (!inp.checked) continue;
      var pid = (inp.getAttribute("data-codestamp-plugin") || "").trim();
      var pname = (inp.getAttribute("data-codestamp-plugin-name") || pid).trim();
      var isAct = inp.getAttribute("data-codestamp-plugin-active") === "1";
      if (!pid) continue;
      checkedPlugins.push({ id: pid, name: pname, active: isAct });
      if (!isAct) inactiveNames.push(pname);
    }

    var commitWrap = previewEl.querySelector("[data-codestamp-commit-wrap]");
    if (commitWrap) commitWrap.hidden = !includeCommits;
    var prWrap = previewEl.querySelector("[data-codestamp-pr-wrap]");
    if (prWrap) prWrap.hidden = !includePRs;
    var emptyNote = previewEl.querySelector("[data-codestamp-empty-note]");
    if (emptyNote) emptyNote.hidden = !!(includeCommits || includePRs);

    var preferred = "";
    if (target.hasAttribute("data-codestamp-plugin") && target.checked) {
      preferred = (target.getAttribute("data-codestamp-plugin") || "").trim();
    }
    var primaryID = pickPrimary(checkedPlugins, preferred, (previewEl.getAttribute("data-codestamp-primary") || "").trim());
    var pluginsCSV = checkedPlugins.map(function (p) { return p.id; }).join(",");

    previewEl.setAttribute("data-codestamp-plugins", pluginsCSV);
    previewEl.setAttribute("data-codestamp-primary", primaryID);
    previewEl.setAttribute("data-codestamp-highlights", includeHighlights ? "1" : "0");
    previewEl.setAttribute("data-codestamp-hide-paths", hidePaths ? "1" : "0");

    var tabsEl = previewEl.querySelector("[data-codestamp-preview-tabs]");
    rebuildTabs(tabsEl, checkedPlugins, primaryID, includeHighlights && checkedPlugins.length > 1);

    var inactiveNote = previewEl.querySelector("[data-codestamp-inactive-note]");
    if (inactiveNote) {
      var noteTxt = formatInactiveNote(inactiveNames);
      inactiveNote.textContent = noteTxt;
      inactiveNote.hidden = !noteTxt;
    }

    fetchPreview(previewEl, pluginsCSV, primaryID, includeHighlights, hidePaths);
  });

  document.addEventListener("click", function (ev) {
    var target = ev.target;
    if (!target || !target.closest) return;
    var btn = target.closest("button[data-codestamp-focus-plugin]");
    if (!btn) return;
    var previewEl = btn.closest("[data-codestamp-preview]");
    if (!previewEl) return;

    var pid = (btn.getAttribute("data-codestamp-focus-plugin") || "").trim();
    if (!pid) return;
    previewEl.setAttribute("data-codestamp-primary", pid);

    var allBtns = previewEl.querySelectorAll("button[data-codestamp-focus-plugin]");
    for (var i = 0; i < allBtns.length; i++) {
      var active = (allBtns[i].getAttribute("data-codestamp-focus-plugin") || "").trim() === pid;
      allBtns[i].classList.toggle("is-active", active);
      allBtns[i].setAttribute("aria-selected", active ? "true" : "false");
    }

    var pluginsCSV = (previewEl.getAttribute("data-codestamp-plugins") || "").trim();
    var includeHighlights = previewEl.getAttribute("data-codestamp-highlights") !== "0";
    var hidePaths = previewEl.getAttribute("data-codestamp-hide-paths") === "1";
    fetchPreview(previewEl, pluginsCSV, pid, includeHighlights, hidePaths);
  });
})();
