(function () {
  if (window.__step23CloudRuns) return;
  function notifySoftNavMutation() {
    if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
      window.__step23SoftNav.clearCache();
    }
  }
  var visRanks = {private: 0, squad: 1, team: 2, org: 3, public: 4};
  var discRanks = {hidden: 0, squad: 1, team: 2, org: 3};
  var visLabels = {private: "Private", squad: "Squad only", team: "Team only", org: "Org only", public: "Public"};
  function clampDiscValue(v, d) {
    var vr = visRanks[v] || 0;
    var dr = discRanks[d] || 0;
    if (dr <= vr) return d;
    if (vr >= 2) return "team";
    if (vr === 1) return "squad";
    return "hidden";
  }
  function syncDiscOptions(visVal, discSel) {
    if (!discSel) return;
    var vr = visRanks[visVal] || 0;
    var opts = discSel.querySelectorAll("option");
    for (var i = 0; i < opts.length; i++) {
      opts[i].disabled = (discRanks[opts[i].value] || 0) > vr;
    }
    discSel.value = clampDiscValue(visVal, discSel.value || "hidden");
  }
  function syncVisSelectClass(sel, visVal) {
    if (!sel || !sel.classList.contains("chip-access-select")) return;
    var classes = ["is-vis-private", "is-vis-squad", "is-vis-team", "is-vis-org", "is-vis-public"];
    for (var i = 0; i < classes.length; i++) sel.classList.remove(classes[i]);
    sel.classList.add("is-vis-" + (visVal || "private"));
  }
  function updateVisChipEl(el, visVal, mixed, prefix) {
    if (!el) return;
    var classes = ["chip-vis-private", "chip-vis-squad", "chip-vis-team", "chip-vis-org", "chip-vis-public"];
    for (var i = 0; i < classes.length; i++) el.classList.remove(classes[i]);
    el.classList.add("chip-vis-" + (visVal || "private"));
    el.classList.toggle("is-mixed", !!mixed);
    el.textContent = (prefix || "") + (visVal || "private") + (mixed ? " · mixed" : "");
  }
  function updateDiscChipEl(el, discVal, mixed) {
    if (!el) return;
    el.classList.toggle("is-mixed", !!mixed);
    el.textContent = (discVal || "hidden") + (mixed ? " · mixed" : "");
  }
  function flashAccessNote(noteEl, text, isErr) {
    if (!noteEl) return;
    noteEl.textContent = text;
    noteEl.classList.toggle("is-err", !!isErr);
    noteEl.hidden = false;
    clearTimeout(noteEl._timer);
    noteEl._timer = setTimeout(function () { noteEl.hidden = true; }, 1600);
  }
  function syncSessionContainerUI(scopeEl, visVal, discVal) {
    if (!scopeEl) return;
    var vChip = scopeEl.querySelector("[data-session-vis-chip]");
    var dChip = scopeEl.querySelector("[data-session-disc-chip]");
    updateVisChipEl(vChip, visVal, false, "");
    updateDiscChipEl(dChip, discVal, false);
    var miniVis = scopeEl.querySelectorAll("[data-mini-run-vis]");
    for (var mv = 0; mv < miniVis.length; mv++) updateVisChipEl(miniVis[mv], visVal, false, "");
    var miniDisc = scopeEl.querySelectorAll("[data-mini-run-disc]");
    for (var md = 0; md < miniDisc.length; md++) {
      miniDisc[md].textContent = discVal || "hidden";
      miniDisc[md].hidden = (discVal || "hidden") === "hidden";
    }
  }
  function syncAllRunsOnPageForSession(sid, visVal, discVal, forceAllOnDetail) {
    var runHolders = document.querySelectorAll("[data-run-access]");
    for (var i = 0; i < runHolders.length; i++) {
      var h = runHolders[i];
      var rv = h.querySelector(".js-run-vis");
      var rd = h.querySelector(".js-run-disc");
      if (!rv) continue;
      var rSid = rv.getAttribute("data-session-id") || "";
      if (!forceAllOnDetail && (!sid || rSid !== sid)) continue;
      rv.value = visVal;
      rv.setAttribute("data-prev", visVal);
      syncVisSelectClass(rv, visVal);
      if (rd) {
        rd.value = discVal;
        syncDiscOptions(visVal, rd);
        rd.setAttribute("data-prev", rd.value);
      }
      var card = h.closest ? h.closest("li.step-card, tr.step-row") : null;
      if (card) {
        updateVisChipEl(card.querySelector("[data-run-vis-chip]"), visVal, false, "");
        updateDiscChipEl(card.querySelector("[data-run-disc-chip]"), discVal, false);
      }
    }
    var sessAccessBoxes = document.querySelectorAll("[data-session-access]");
    for (var s = 0; s < sessAccessBoxes.length; s++) {
      var box = sessAccessBoxes[s];
      var boxSid = box.getAttribute("data-session-access") || "";
      if (!forceAllOnDetail && boxSid !== sid) continue;
      var sv = box.querySelector(".js-session-vis");
      var sd = box.querySelector(".js-session-disc");
      if (sv) { sv.value = visVal; sv.setAttribute("data-prev", visVal); }
      if (sd) { sd.value = discVal; syncDiscOptions(visVal, sd); sd.setAttribute("data-prev", sd.value); }
      var hostCard = box.closest ? box.closest("li.session-card, section.card") : document;
      syncSessionContainerUI(hostCard, visVal, discVal);
    }
  }
  function recomputeDetailPageSessionChips() {
    var detailHero = document.querySelector("[data-session-detail-hero]");
    if (!detailHero) return;
    var runVisEls = document.querySelectorAll("[data-run-access] .js-run-vis");
    if (!runVisEls.length) return;
    var seenV = {}, seenD = {}, vCnt = 0, dCnt = 0;
    var lastV = runVisEls[0].value || "private";
    var lastD = "hidden";
    var pickedFg = false;
    for (var i = 0; i < runVisEls.length; i++) {
      var v = runVisEls[i].value || "private";
      if (!seenV[v]) { seenV[v] = true; vCnt++; }
      var holder = runVisEls[i].closest("[data-run-access]");
      var dEl = holder ? holder.querySelector(".js-run-disc") : null;
      var d = dEl ? (dEl.value || "hidden") : "hidden";
      if (!seenD[d]) { seenD[d] = true; dCnt++; }
      if (i === 0) {
        lastV = v;
        lastD = d;
      }
      var card = runVisEls[i].closest("li.step-card");
      if (!pickedFg && (!card || !card.classList.contains("is-background"))) {
        lastV = v;
        lastD = d;
        pickedFg = true;
      }
    }
    var sv = detailHero.querySelector(".js-session-vis");
    var sd = detailHero.querySelector(".js-session-disc");
    if (sv) { sv.value = lastV; sv.setAttribute("data-prev", lastV); }
    if (sd) { sd.value = lastD; syncDiscOptions(lastV, sd); sd.setAttribute("data-prev", sd.value); }
    updateVisChipEl(detailHero.querySelector("[data-session-vis-chip]"), lastV, vCnt > 1, "");
    updateDiscChipEl(detailHero.querySelector("[data-session-disc-chip]"), lastD, dCnt > 1);
  }
  var floatPop = null, floatMsg = null, floatApply = null, floatSkip = null, activePromptCtx = null;
  function ensureFloatSessPop() {
    if (floatPop) return;
    floatPop = document.createElement("div");
    floatPop.id = "session-vis-pop";
    floatPop.className = "session-vis-pop is-floating";
    floatPop.setAttribute("role", "dialog");
    floatPop.setAttribute("aria-label", "Apply visibility to session");
    floatPop.hidden = true;
    floatPop.innerHTML = '<div class="session-vis-pop-head"><strong class="session-vis-pop-title">Update session visibility?</strong></div><p id="session-vis-pop-msg" class="session-vis-pop-msg"></p><div class="session-vis-pop-actions"><button id="session-vis-skip" class="ghost btn-xs" type="button">This run only</button><button id="session-vis-apply" class="btn-xs" type="button">Apply to session</button></div>';
    document.body.appendChild(floatPop);
    floatMsg = floatPop.querySelector("#session-vis-pop-msg");
    floatApply = floatPop.querySelector("#session-vis-apply");
    floatSkip = floatPop.querySelector("#session-vis-skip");
    floatSkip.addEventListener("click", function () {
      floatPop.hidden = true;
      activePromptCtx = null;
    });
    floatApply.addEventListener("click", function () {
      if (!activePromptCtx) return;
      var ctx = activePromptCtx;
      floatApply.disabled = true;
      floatApply.textContent = "Applying…";
      floatSkip.disabled = true;
      fetch("/s/" + encodeURIComponent(ctx.shareID), {
        method: "PATCH",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify({visibility: ctx.vis, discoverability: ctx.disc, apply_to_session: true})
      }).then(function (r) {
        if (!r.ok) throw new Error("status " + r.status);
        return r.json();
      }).then(function (resp) {
        notifySoftNavMutation();
        var appliedV = resp.visibility || ctx.vis;
        var appliedD = resp.discoverability || ctx.disc;
        var isDetail = !!document.querySelector("[data-session-detail-hero]");
        syncAllRunsOnPageForSession(resp.session_id || ctx.sessionID, appliedV, appliedD, isDetail);
        floatPop.setAttribute("data-applied", "true");
        floatMsg.textContent = 'Applied "' + (visLabels[appliedV] || appliedV) + '" to session.';
        floatApply.textContent = "Applied";
        setTimeout(function () {
          floatPop.hidden = true;
          activePromptCtx = null;
        }, 650);
      }).catch(function () {
        floatApply.disabled = false;
        floatApply.textContent = "Apply to session";
        floatSkip.disabled = false;
      });
    });
    document.addEventListener("pointerdown", function (ev) {
      if (!floatPop || floatPop.hidden) return;
      if (floatPop.contains(ev.target)) return;
      if (activePromptCtx && activePromptCtx.anchor && activePromptCtx.anchor.contains(ev.target)) return;
      floatPop.hidden = true;
      activePromptCtx = null;
    });
    document.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape" && floatPop && !floatPop.hidden) {
        floatPop.hidden = true;
        activePromptCtx = null;
      }
    });
  }
  function openFloatSessPop(anchorEl, ctx) {
    ensureFloatSessPop();
    if (!floatPop.isConnected && document.body) {
      document.body.appendChild(floatPop);
    }
    activePromptCtx = ctx;
    var lbl = visLabels[ctx.vis] || ctx.vis;
    var sName = ctx.sessionTitle ? ('"' + ctx.sessionTitle + '"') : "this session";
    if (ctx.runCount > 1) {
      floatMsg.textContent = 'Apply "' + lbl + '" visibility to all ' + ctx.runCount + ' runs in ' + sName + '?';
    } else {
      floatMsg.textContent = 'Apply "' + lbl + '" visibility to ' + sName + ' as well?';
    }
    floatApply.disabled = false;
    floatApply.textContent = "Apply to session";
    floatSkip.disabled = false;
    floatPop.removeAttribute("data-applied");
    floatPop.hidden = false;
    var rect = anchorEl.getBoundingClientRect();
    var popW = Math.min(312, window.innerWidth - 24);
    var left = Math.max(12, Math.min(rect.left, window.innerWidth - popW - 12));
    var top = rect.bottom + 8;
    if (top + 130 > window.innerHeight && rect.top > 150) {
      top = Math.max(12, rect.top - 128);
    }
    floatPop.style.left = left + "px";
    floatPop.style.top = top + "px";
  }

  var CARD_FULL_DWELL_MS = 950;

  function initCloudRunsPage() {
    if (floatPop) {
      floatPop.hidden = true;
      activePromptCtx = null;
      if (!document.querySelector("[data-run-access]") && floatPop.parentNode) {
        floatPop.parentNode.removeChild(floatPop);
      }
    }
    var sessBoxes = document.querySelectorAll("[data-session-access]");
    for (var sb = 0; sb < sessBoxes.length; sb++) {
      (function (box) {
        if (box.getAttribute("data-runs-bound") === "1") return;
        box.setAttribute("data-runs-bound", "1");
        var sid = box.getAttribute("data-session-access") || "";
        var vSel = box.querySelector(".js-session-vis");
        var dSel = box.querySelector(".js-session-disc");
        var noteEl = box.querySelector("[data-access-status]");
        var isDetailHero = !!(box.closest && box.closest("[data-session-detail-hero]"));
        if (vSel) vSel.setAttribute("data-prev", vSel.value);
        if (dSel) {
          syncDiscOptions(vSel ? vSel.value : "private", dSel);
          dSel.setAttribute("data-prev", dSel.value);
        }
        function sendSessionPatch(bodyObj) {
          fetch("/app/sessions/" + encodeURIComponent(sid), {
            method: "PATCH",
            headers: {"Content-Type": "application/json", "Accept": "application/json"},
            body: JSON.stringify(bodyObj)
          }).then(function (r) {
            if (!r.ok) throw new Error("status " + r.status);
            return r.json();
          }).then(function (resp) {
            notifySoftNavMutation();
            var nextV = resp.visibility || (vSel ? vSel.value : "private");
            var nextD = resp.discoverability || (dSel ? dSel.value : "hidden");
            syncAllRunsOnPageForSession(sid, nextV, nextD, isDetailHero);
            flashAccessNote(noteEl, "Saved", false);
          }).catch(function () {
            if (vSel) vSel.value = vSel.getAttribute("data-prev") || "private";
            if (dSel) {
              dSel.value = dSel.getAttribute("data-prev") || "hidden";
              syncDiscOptions(vSel ? vSel.value : "private", dSel);
            }
            flashAccessNote(noteEl, "Failed", true);
          });
        }
        if (vSel) {
          vSel.addEventListener("change", function () {
            syncDiscOptions(vSel.value, dSel);
            sendSessionPatch({visibility: vSel.value});
          });
        }
        if (dSel) {
          dSel.addEventListener("change", function () {
            sendSessionPatch({discoverability: dSel.value});
          });
        }
      })(sessBoxes[sb]);
    }

    var runBoxes = document.querySelectorAll("[data-run-access]");
    for (var rb = 0; rb < runBoxes.length; rb++) {
      (function (holder) {
        if (holder.getAttribute("data-runs-bound") === "1") return;
        holder.setAttribute("data-runs-bound", "1");
        var vSel = holder.querySelector(".js-run-vis");
        var dSel = holder.querySelector(".js-run-disc");
        if (vSel) {
          vSel.setAttribute("data-prev", vSel.value);
          syncVisSelectClass(vSel, vSel.value);
        }
        if (dSel) {
          syncDiscOptions(vSel ? vSel.value : "private", dSel);
          dSel.setAttribute("data-prev", dSel.value);
        }
        if (vSel) {
          vSel.addEventListener("change", function () {
            var shareID = vSel.getAttribute("data-share-id") || "";
            if (!shareID) return;
            var nextV = vSel.value;
            syncVisSelectClass(vSel, nextV);
            syncDiscOptions(nextV, dSel);
            fetch("/s/" + encodeURIComponent(shareID), {
              method: "PATCH",
              headers: {"Content-Type": "application/json", "Accept": "application/json"},
              body: JSON.stringify({visibility: nextV})
            }).then(function (r) {
              if (!r.ok) throw new Error("status " + r.status);
              return r.json();
            }).then(function (resp) {
              notifySoftNavMutation();
              var savedV = resp.visibility || nextV;
              var savedD = resp.discoverability || (dSel ? dSel.value : "hidden");
              vSel.value = savedV;
              vSel.setAttribute("data-prev", savedV);
              syncVisSelectClass(vSel, savedV);
              if (dSel) {
                dSel.value = savedD;
                syncDiscOptions(savedV, dSel);
                dSel.setAttribute("data-prev", dSel.value);
              }
              var rowOrCard = holder.closest ? holder.closest("li.step-card, tr.step-row") : null;
              if (rowOrCard) {
                updateVisChipEl(rowOrCard.querySelector("[data-run-vis-chip]"), savedV, false, "");
                updateDiscChipEl(rowOrCard.querySelector("[data-run-disc-chip]"), savedD, false);
              }
              recomputeDetailPageSessionChips();
              var sid = vSel.getAttribute("data-session-id") || "";
              if (sid) {
                var sTitle = vSel.getAttribute("data-session-title") || "";
                var runCnt = Number(vSel.getAttribute("data-session-runs") || "0");
                openFloatSessPop(vSel, {
                  anchor: holder,
                  shareID: shareID,
                  sessionID: sid,
                  sessionTitle: sTitle,
                  runCount: runCnt,
                  vis: savedV,
                  disc: savedD
                });
              }
            }).catch(function () {
              var prevV = vSel.getAttribute("data-prev") || "private";
              vSel.value = prevV;
              syncVisSelectClass(vSel, prevV);
              if (dSel) {
                dSel.value = dSel.getAttribute("data-prev") || "hidden";
                syncDiscOptions(prevV, dSel);
              }
            });
          });
        }
        if (dSel) {
          dSel.addEventListener("change", function () {
            var shareID = dSel.getAttribute("data-share-id") || "";
            if (!shareID) return;
            var nextD = dSel.value;
            fetch("/s/" + encodeURIComponent(shareID), {
              method: "PATCH",
              headers: {"Content-Type": "application/json", "Accept": "application/json"},
              body: JSON.stringify({discoverability: nextD})
            }).then(function (r) {
              if (!r.ok) throw new Error("status " + r.status);
              return r.json();
            }).then(function (resp) {
              notifySoftNavMutation();
              var savedD = resp.discoverability || nextD;
              dSel.value = savedD;
              dSel.setAttribute("data-prev", savedD);
              if (activePromptCtx && activePromptCtx.shareID === shareID) {
                activePromptCtx.disc = savedD;
              }
              var rowOrCard = holder.closest ? holder.closest("li.step-card, tr.step-row") : null;
              if (rowOrCard) {
                updateDiscChipEl(rowOrCard.querySelector("[data-run-disc-chip]"), savedD, false);
              }
              recomputeDetailPageSessionChips();
            }).catch(function () {
              dSel.value = dSel.getAttribute("data-prev") || "hidden";
            });
          });
        }
      })(runBoxes[rb]);
    }


  }
  function applyLastLookStateToSlots(sessionID, status, lastlookURL, verdict, noteText, isErr) {
    if (!sessionID) return;
    var slots = document.querySelectorAll("[data-lastlook-box]");
    for (var i = 0; i < slots.length; i++) {
      var box = slots[i];
      if ((box.getAttribute("data-lastlook-box") || "") !== sessionID) continue;
      var href = lastlookURL || ("/app/marketplace/lastlook/" + encodeURIComponent(sessionID));
      var form = box.querySelector(".js-lastlook-request-form");
      var pending = box.querySelector("[data-lastlook-pending]");
      var readyLink = box.querySelector("[data-lastlook-link]");
      var noteEl = box.querySelector("[data-lastlook-note]");

      if (status === "ready") {
        if (form && form.parentNode) form.parentNode.removeChild(form);
        if (pending && pending.parentNode) pending.parentNode.removeChild(pending);
        if (!readyLink) {
          readyLink = document.createElement("a");
          readyLink.className = "btn btn-xs lastlook-brief-btn";
          readyLink.setAttribute("data-lastlook-link", "");
          box.insertBefore(readyLink, noteEl || null);
        }
        var lastlookReadyTip = verdict
          ? ("LastLook (" + verdict + ") \u2014 Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof")
          : "LastLook \u2014 Open pre-merge LastLook review with merge verdict, file-level diff triage, risk findings, and visual proof";
        readyLink.href = href;
        readyLink.textContent = "\u2726 LastLook \u2192";
        readyLink.title = lastlookReadyTip;
        readyLink.setAttribute("data-plugin-tip", lastlookReadyTip);
        if (noteEl && noteText) {
          noteEl.textContent = noteText;
          noteEl.classList.remove("is-err");
          noteEl.hidden = false;
          clearTimeout(noteEl._hideTimer);
          noteEl._hideTimer = setTimeout(function (el) { return function () { el.hidden = true; }; }(noteEl), 3500);
        } else if (noteEl) {
          noteEl.hidden = true;
        }
      } else if (status === "queued" || status === "processing") {
        if (form) form.hidden = true;
        if (!pending && !readyLink) {
          pending = document.createElement("a");
          pending.className = "ghost btn btn-xs lastlook-brief-btn is-pending";
          pending.setAttribute("data-lastlook-pending", "");
          box.insertBefore(pending, noteEl || null);
        }
        if (pending) {
          var lastlookPendTip = "LastLook \u2014 Running pre-merge LastLook analysis (merge verdict, triaged diffs, risk findings, and visual proof); updates live when ready";
          pending.href = href;
          pending.textContent = "\u27f3 Ready soon\u2026";
          pending.title = lastlookPendTip;
          pending.setAttribute("data-plugin-tip", lastlookPendTip);
        }
        if (noteEl && noteText) {
          noteEl.textContent = noteText;
          noteEl.classList.toggle("is-err", !!isErr);
          noteEl.hidden = false;
        }
      } else if (isErr && noteEl && noteText) {
        if (form) {
          form.hidden = false;
          var btn = form.querySelector("button");
          if (btn) btn.disabled = false;
        }
        noteEl.textContent = noteText;
        noteEl.classList.add("is-err");
        noteEl.hidden = false;
      }
    }
  }

  document.addEventListener("submit", function (ev) {
    var form = ev.target;
    if (!form || !form.classList) return;
    if (form.classList.contains("js-testforge-request-form")) {
      if (typeof fetch !== "function") return;
      ev.preventDefault();
      var tfsid = form.getAttribute("data-testforge-session-id") || "";
      var tfrid = form.getAttribute("data-testforge-run-id") || "";
      var tfbtn = form.querySelector("button");
      if (tfbtn) tfbtn.disabled = true;
      var tfhref = tfsid ? ("/app/marketplace/testforge/" + encodeURIComponent(tfsid)) : "/app/marketplace/testforge";
      var tfslots = document.querySelectorAll("[data-testforge-box]");
      for (var tfi = 0; tfi < tfslots.length; tfi++) {
        if ((tfslots[tfi].getAttribute("data-testforge-box") || "") !== tfsid) continue;
        var tff = tfslots[tfi].querySelector(".js-testforge-request-form");
        if (tff) tff.hidden = true;
        var tfp = tfslots[tfi].querySelector("[data-testforge-pending]");
        var tfn = tfslots[tfi].querySelector("[data-testforge-note]");
        if (!tfp) {
          tfp = document.createElement("a");
          tfp.className = "ghost btn btn-xs testforge-brief-btn is-pending";
          tfp.setAttribute("data-testforge-pending", "");
          tfslots[tfi].insertBefore(tfp, tfn || null);
        }
        var tfPendTip = "TestForge \u2014 Synthesizing runnable Playwright & Cypress E2E specs and unit regression tests; updates live when ready";
        tfp.href = tfhref;
        tfp.textContent = "\u27f3 Forging\u2026";
        tfp.title = tfPendTip;
        tfp.setAttribute("data-plugin-tip", tfPendTip);
      }
      fetch("/app/marketplace/testforge/request", {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify({session_id: tfsid, run_id: tfrid})
      }).then(function (r) { return r.json(); }).then(function () {
        notifySoftNavMutation();
      }).catch(function () {});
      return;
    }
    if (form.classList.contains("js-schemawatch-request-form")) {
      if (typeof fetch !== "function") return;
      ev.preventDefault();
      var swsid = form.getAttribute("data-schemawatch-session-id") || "";
      var swrid = form.getAttribute("data-schemawatch-run-id") || "";
      var swbtn = form.querySelector("button");
      if (swbtn) swbtn.disabled = true;
      var swhref = swsid ? ("/app/marketplace/schemawatch/" + encodeURIComponent(swsid)) : "/app/marketplace/schemawatch";
      var swslots = document.querySelectorAll("[data-schemawatch-box]");
      for (var swi = 0; swi < swslots.length; swi++) {
        if ((swslots[swi].getAttribute("data-schemawatch-box") || "") !== swsid) continue;
        var swf = swslots[swi].querySelector(".js-schemawatch-request-form");
        if (swf) swf.hidden = true;
        var swp = swslots[swi].querySelector("[data-schemawatch-pending]");
        var swn = swslots[swi].querySelector("[data-schemawatch-note]");
        if (!swp) {
          swp = document.createElement("a");
          swp.className = "ghost btn btn-xs schemawatch-brief-btn is-pending";
          swp.setAttribute("data-schemawatch-pending", "");
          swslots[swi].insertBefore(swp, swn || null);
        }
        var swPendTip = "SchemaWatch \u2014 Checking API contracts, wire schemas, database migrations, and env/CLI config drift; updates live when ready";
        swp.href = swhref;
        swp.textContent = "\u27f3 Checking\u2026";
        swp.title = swPendTip;
        swp.setAttribute("data-plugin-tip", swPendTip);
      }
      fetch("/app/marketplace/schemawatch/request", {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify({session_id: swsid, run_id: swrid})
      }).then(function (r) { return r.json(); }).then(function () {
        notifySoftNavMutation();
      }).catch(function () {});
      return;
    }
    if (form.classList.contains("js-stride-request-form")) {
      if (typeof fetch !== "function") return;
      ev.preventDefault();
      var ssid = form.getAttribute("data-stride-session-id") || "";
      var srid = form.getAttribute("data-stride-run-id") || "";
      var sbtn = form.querySelector("button");
      if (sbtn) sbtn.disabled = true;
      var shref = ssid ? ("/app/marketplace/stride/" + encodeURIComponent(ssid)) : "/app/marketplace/stride";
      var sslots = document.querySelectorAll("[data-stride-box]");
      for (var si = 0; si < sslots.length; si++) {
        if ((sslots[si].getAttribute("data-stride-box") || "") !== ssid) continue;
        var sf = sslots[si].querySelector(".js-stride-request-form");
        if (sf) sf.hidden = true;
        var sp = sslots[si].querySelector("[data-stride-pending]");
        var sn = sslots[si].querySelector("[data-stride-note]");
        if (!sp) {
          sp = document.createElement("a");
          sp.className = "ghost btn btn-xs stride-brief-btn is-pending";
          sp.setAttribute("data-stride-pending", "");
          sslots[si].insertBefore(sp, sn || null);
        }
        var stPendTip = "Stride \u2014 Auditing execution efficiency, retry loops, file churn, and shorter-path savings; updates live when ready";
        sp.href = shref;
        sp.textContent = "\u27f3 Auditing\u2026";
        sp.title = stPendTip;
        sp.setAttribute("data-plugin-tip", stPendTip);
      }
      fetch("/app/marketplace/stride/request", {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify({session_id: ssid, run_id: srid})
      }).then(function (r) { return r.json(); }).then(function () {
        notifySoftNavMutation();
      }).catch(function () {});
      return;
    }
    if (form.classList.contains("js-debtradar-request-form")) {
      if (typeof fetch !== "function") return;
      ev.preventDefault();
      var dsid = form.getAttribute("data-debtradar-session-id") || "";
      var drid = form.getAttribute("data-debtradar-run-id") || "";
      var dbtn = form.querySelector("button");
      if (dbtn) dbtn.disabled = true;
      var dhref = dsid ? ("/app/marketplace/debtradar/" + encodeURIComponent(dsid)) : "/app/marketplace/debtradar";
      var dslots = document.querySelectorAll("[data-debtradar-box]");
      for (var di = 0; di < dslots.length; di++) {
        if ((dslots[di].getAttribute("data-debtradar-box") || "") !== dsid) continue;
        var df = dslots[di].querySelector(".js-debtradar-request-form");
        if (df) df.hidden = true;
        var dp = dslots[di].querySelector("[data-debtradar-pending]");
        var dn = dslots[di].querySelector("[data-debtradar-note]");
        if (!dp) {
          dp = document.createElement("a");
          dp.className = "ghost btn btn-xs debtradar-brief-btn is-pending";
          dp.setAttribute("data-debtradar-pending", "");
          dslots[di].insertBefore(dp, dn || null);
        }
        var drPendTip = "DebtRadar \u2014 Scanning reasoning traces and diffs for silent workarounds, weakened tests, and pre-merge shortcuts; updates live when ready";
        dp.href = dhref;
        dp.textContent = "\u27f3 Scanning\u2026";
        dp.title = drPendTip;
        dp.setAttribute("data-plugin-tip", drPendTip);
      }
      fetch("/app/marketplace/debtradar/request", {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify({session_id: dsid, run_id: drid})
      }).then(function (r) { return r.json(); }).then(function () {
        notifySoftNavMutation();
      }).catch(function () {});
      return;
    }
    if (form.classList.contains("js-polygraph-request-form")) {
      if (typeof fetch !== "function") return;
      ev.preventDefault();
      var psid = form.getAttribute("data-polygraph-session-id") || "";
      var prid = form.getAttribute("data-polygraph-run-id") || "";
      var pbtn = form.querySelector("button");
      if (pbtn) pbtn.disabled = true;
      var phref = psid ? ("/app/marketplace/polygraph/" + encodeURIComponent(psid)) : "/app/marketplace/polygraph";
      var pslots = document.querySelectorAll("[data-polygraph-box]");
      for (var pi = 0; pi < pslots.length; pi++) {
        if ((pslots[pi].getAttribute("data-polygraph-box") || "") !== psid) continue;
        var pf = pslots[pi].querySelector(".js-polygraph-request-form");
        if (pf) pf.hidden = true;
        var pp = pslots[pi].querySelector("[data-polygraph-pending]");
        var pn = pslots[pi].querySelector("[data-polygraph-note]");
        if (!pp) {
          pp = document.createElement("a");
          pp.className = "ghost btn btn-xs polygraph-brief-btn is-pending";
          pp.setAttribute("data-polygraph-pending", "");
          pslots[pi].insertBefore(pp, pn || null);
        }
        var pgPendTip = "Polygraph \u2014 Running independent anti-sabotage, say-vs-do, and silent tampering audit; updates live when ready";
        pp.href = phref;
        pp.textContent = "\u27f3 Auditing\u2026";
        pp.title = pgPendTip;
        pp.setAttribute("data-plugin-tip", pgPendTip);
      }
      fetch("/app/marketplace/polygraph/request", {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json", "Accept": "application/json"},
        body: JSON.stringify({session_id: psid, run_id: prid})
      }).then(function (r) { return r.json(); }).then(function () {
        notifySoftNavMutation();
      }).catch(function () {});
      return;
    }
    if (!form.classList.contains("js-lastlook-request-form")) return;
    if (typeof fetch !== "function") return;
    ev.preventDefault();
    var sid = form.getAttribute("data-lastlook-session-id") || "";
    var rid = form.getAttribute("data-lastlook-run-id") || "";
    var btn = form.querySelector("button");
    if (btn) btn.disabled = true;
    var targetHref = sid ? ("/app/marketplace/lastlook/" + encodeURIComponent(sid)) : "/app/marketplace/lastlook";
    applyLastLookStateToSlots(sid, "queued", targetHref, "", "Ready soon \u2014 live widget will update", false);
    fetch("/app/marketplace/lastlook/request", {
      method: "POST",
      credentials: "same-origin",
      headers: {"Content-Type": "application/json", "Accept": "application/json"},
      body: JSON.stringify({session_id: sid, run_id: rid})
    }).then(function (r) {
      return r.json().then(function (body) {
        if (!r.ok) throw new Error((body && body.error) || ("status " + r.status));
        return body;
      });
    }).then(function (resp) {
      notifySoftNavMutation();
      var resolvedSid = (resp && resp.session_id) || sid;
      var msg = (resp && resp.message) || "LastLook will be ready soon \u2014 live widget will update";
      applyLastLookStateToSlots(resolvedSid, (resp && resp.status) || "queued", (resp && resp.url) || targetHref, "", msg, false);
      if (window.__step23Live && typeof window.__step23Live.refresh === "function") {
        window.__step23Live.refresh();
      }
    }).catch(function (err) {
      applyLastLookStateToSlots(sid, "failed_req", targetHref, "", (err && err.message) || "LastLook request failed", true);
    });
  });

  window.addEventListener("step23:live", function (ev) {
    var payload = ev && ev.detail;
    if (!payload || !Array.isArray(payload.lastlooks)) return;
    for (var i = 0; i < payload.lastlooks.length; i++) {
      var c = payload.lastlooks[i];
      if (!c || !c.session_id) continue;
      if (c.status === "ready") {
        applyLastLookStateToSlots(c.session_id, "ready", c.lastlook_url, c.verdict || "", "LastLook ready!", false);
      } else if (c.status === "queued" || c.status === "processing") {
        applyLastLookStateToSlots(c.session_id, c.status, c.lastlook_url, "", "", false);
      }
    }
  });

  function initSharedItemShareUI() {
    if (window.__step23ShareUI) return;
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
      try {
        return new URL(raw, location.origin).href;
      } catch (e) {
        return raw;
      }
    }

    function copyText(txt) {
      if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
        return navigator.clipboard.writeText(txt).catch(function () { fallbackCopy(txt); });
      }
      fallbackCopy(txt);
      return Promise.resolve();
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
      if (activeBtn) {
        activeBtn.setAttribute("aria-expanded", "false");
        activeBtn = null;
      }
      activeCtx = null;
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
      if (top + popH > vh - 12 && rect.top > popH + 16) {
        top = Math.max(12, Math.round(rect.top - popH - 8));
      } else if (top + popH > vh - 12) {
        top = Math.max(12, vh - popH - 12);
      }
      popEl.style.left = left + "px";
      popEl.style.top = top + "px";
    }

    function clampDisc(v, d) {
      var vr = visRankMap[v] || 0;
      var dr = discRankMap[d] || 0;
      if (dr <= vr) return d || "hidden";
      return vr >= 2 ? "team" : (vr === 1 ? "squad" : "hidden");
    }

    function syncPageControlsAfterShareSave(ctx, nextV, nextD) {
      notifySoftNavMutation();
      if (ctx.kind === "session" && ctx.sessionID) {
        var isDetail = !!document.querySelector("[data-session-detail-hero]");
        syncAllRunsOnPageForSession(ctx.sessionID, nextV, nextD, isDetail);
        return;
      }
      if (ctx.shareID) {
        var allRunShareBtns = document.querySelectorAll('.js-share-item[data-share-id="' + ctx.shareID.replace(/"/g, "") + '"]');
        for (var i = 0; i < allRunShareBtns.length; i++) {
          allRunShareBtns[i].setAttribute("data-visibility", nextV);
          allRunShareBtns[i].setAttribute("data-discoverability", nextD);
        }
        var runVisSelects = document.querySelectorAll('.js-run-vis[data-share-id="' + ctx.shareID.replace(/"/g, "") + '"]');
        for (var r = 0; r < runVisSelects.length; r++) {
          var rv = runVisSelects[r];
          rv.value = nextV;
          rv.setAttribute("data-prev", nextV);
          syncVisSelectClass(rv, nextV);
          var holder = rv.closest ? rv.closest("[data-run-access]") : null;
          var rd = holder ? holder.querySelector(".js-run-disc") : null;
          if (rd) {
            rd.value = nextD;
            syncDiscOptions(nextV, rd);
            rd.setAttribute("data-prev", rd.value);
          }
          var rowOrCard = rv.closest ? rv.closest("li.step-card, tr.step-row") : null;
          if (rowOrCard) {
            updateVisChipEl(rowOrCard.querySelector("[data-run-vis-chip]"), nextV, false, "");
            updateDiscChipEl(rowOrCard.querySelector("[data-run-disc-chip]"), nextD, false);
          }
        }
        recomputeDetailPageSessionChips();
      }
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

      function patchShareAccess(payload) {
        if (!activeCtx || !activeCtx.canManage) return;
        var ctxRef = activeCtx;
        var endpoint = ctxRef.kind === "session"
          ? ("/app/sessions/" + encodeURIComponent(ctxRef.sessionID))
          : ("/s/" + encodeURIComponent(ctxRef.shareID));
        if (!ctxRef.sessionID && ctxRef.kind === "session") return;
        if (!ctxRef.shareID && ctxRef.kind !== "session") return;
        fetch(endpoint, {
          method: "PATCH",
          headers: {"Content-Type": "application/json", "Accept": "application/json"},
          body: JSON.stringify(payload)
        }).then(function (r) {
          if (!r.ok) throw new Error("status " + r.status);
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
          syncPageControlsAfterShareSave(ctxRef, savedV, savedD);
          flashAccessNote(stNote, "Saved", false);
          renderPop();
        }).catch(function () {
          flashAccessNote(stNote, "Failed", true);
          renderPop();
        });
      }

      visSel.addEventListener("change", function () {
        if (!activeCtx) return;
        syncDiscOptions(visSel.value, discSel);
        patchShareAccess({visibility: visSel.value});
      });
      discSel.addEventListener("change", function () {
        if (!activeCtx) return;
        patchShareAccess({discoverability: discSel.value});
      });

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
      var ttlEl = popEl.querySelector("[data-sp-title]");
      if (ttlEl) ttlEl.textContent = c.kind === "session" ? "Share Session" : "Share Run";
      var subEl = popEl.querySelector("[data-sp-sub]");
      if (subEl) {
        subEl.textContent = c.title || "";
        subEl.hidden = !c.title;
      }
      var badgeEl = popEl.querySelector("[data-sp-badge]");
      if (badgeEl) {
        badgeEl.className = "chip chip-compact chip-vis chip-vis-" + (c.vis || "private");
        badgeEl.textContent = c.vis || "private";
      }
      var urlIn = popEl.querySelector("[data-sp-url]");
      if (urlIn) urlIn.value = c.url;
      var natBtn = popEl.querySelector("[data-sp-native]");
      if (natBtn) natBtn.hidden = !(typeof navigator !== "undefined" && typeof navigator.share === "function");
      var manageWrap = popEl.querySelector("[data-sp-manage]");
      var visSel = popEl.querySelector("[data-sp-vis]");
      var discSel = popEl.querySelector("[data-sp-disc]");
      var canPatch = c.canManage && ((c.kind === "session" && !!c.sessionID) || (c.kind !== "session" && !!c.shareID));
      if (manageWrap) manageWrap.hidden = !canPatch;
      if (canPatch && visSel && discSel) {
        visSel.value = c.vis || "private";
        discSel.value = clampDisc(c.vis || "private", c.disc || "hidden");
        syncDiscOptions(visSel.value, discSel);
      }
      var hintEl = popEl.querySelector("[data-sp-hint]");
      if (hintEl) {
        var curV = c.vis || "private";
        if (canPatch && curV === "private") {
          hintEl.textContent = "Currently private \u2014 only you can open this link. Change Visibility above to share with your squad, team, org, or anyone.";
          hintEl.classList.add("is-private-warn");
        } else {
          hintEl.textContent = visDescMap[curV] || ("Visibility: " + curV);
          hintEl.classList.remove("is-private-warn");
        }
      }
    }

    function openForButton(btn) {
      var pop = ensurePop();
      if (activeBtn === btn && !pop.hidden) {
        closePop();
        return;
      }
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
        var url = resolveAbsURL(copyBtn.getAttribute("data-copy-url") || "");
        copyText(url);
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

    window.__step23ShareUI = {
      openForButton: openForButton,
      close: closePop,
      copyText: copyText
    };
  }

  initSharedItemShareUI();

  window.__step23CloudRuns = { init: initCloudRunsPage };
  if (typeof window.__step23InitRunsPage === "function") {
    initCloudRunsPage();
  }
})();
