"use strict";

(() => {
  const bridge = window.step23Desktop;
  if (!bridge) return;

  const titleEl = document.getElementById("upd-prompt-title");
  const curVerEl = document.getElementById("upd-ver-current");
  const nextVerEl = document.getElementById("upd-ver-next");
  const detailEl = document.getElementById("upd-prompt-detail");
  const verifiedPill = document.getElementById("upd-verified-pill");
  const cmdBox = document.getElementById("upd-cmd-box");
  const cmdText = document.getElementById("upd-cmd-text");
  const copyCmdBtn = document.getElementById("btn-copy-cmd");
  const progressRow = document.getElementById("upd-progress-row");
  const progressLabel = document.getElementById("upd-progress-label");
  const errorNote = document.getElementById("upd-error-note");
  const releaseNotesBtn = document.getElementById("btn-release-notes");
  const skipBtn = document.getElementById("btn-skip-version");
  const laterBtn = document.getElementById("btn-later");
  const installBtn = document.getElementById("btn-install-now");

  let latestStatus = null;
  let installing = false;
  let hasCliBinary = false;

  function formatVersionLabel(ver, commit) {
    const v = String(ver || "").trim();
    if (v) return v.startsWith("v") ? v : `v${v}`;
    const c = String(commit || "").trim();
    return c || "latest";
  }

  function formatPackageManagerName(mgr) {
    const key = String(mgr || "").trim().toLowerCase();
    const names = {
      homebrew: "Homebrew",
      apt: "APT",
      rpm: "RPM",
      pacman: "Pacman",
      flatpak: "Flatpak",
    };
    return names[key] || String(mgr || "").trim();
  }

  function releaseNotesUrlFor(u) {
    if (u && typeof u.releaseNotesUrl === "string" && u.releaseNotesUrl) {
      return u.releaseNotesUrl;
    }
    const v = String((u && u.availableVersion) || "").trim().replace(/^v/i, "");
    if (/^\d+\.\d+\.\d+/.test(v)) {
      return `https://github.com/23Step/23step/releases/tag/v${v}`;
    }
    return "https://github.com/23Step/23step/releases/latest";
  }

  function renderStatus(u) {
    if (!u) return;
    latestStatus = u;

    const curLabel = formatVersionLabel(u.currentVersion, u.currentCommit);
    const nextLabel = formatVersionLabel(u.availableVersion, u.availableCommit);
    if (curVerEl) curVerEl.textContent = curLabel;
    if (nextVerEl) nextVerEl.textContent = nextLabel;

    const isManaged = !!(u.managedBy && u.upgradeCommand);
    const isBusy = installing || !!u.cliUpdating || u.state === "downloading" || u.state === "checking";

    if (errorNote) {
      if (u.state === "error" && u.detail) {
        errorNote.textContent = u.detail;
        errorNote.hidden = false;
      } else {
        errorNote.hidden = true;
      }
    }

    if (progressRow) {
      progressRow.hidden = !isBusy;
    }
    if (progressLabel && isBusy) {
      progressLabel.textContent = u.cliUpdating
        ? "Updating 23step CLI and restarting services…"
        : u.state === "checking"
          ? "Checking release manifest…"
          : `Downloading & verifying ${nextLabel}…`;
    }

    const mgrName = formatPackageManagerName(u.managedBy);
    if (verifiedPill) {
      verifiedPill.textContent = isManaged
        ? `Managed by ${mgrName}`
        : u.state === "ready"
          ? "Ready"
          : "New release";
    }

    if (cmdBox && cmdText) {
      if (isManaged) {
        cmdText.textContent = u.upgradeCommand;
        cmdBox.hidden = false;
      } else {
        cmdBox.hidden = true;
      }
    }

    if (titleEl) {
      if (u.state === "ready") {
        titleEl.textContent = `23step ${nextLabel} is ready to install`;
      } else {
        titleEl.textContent = `23step ${nextLabel} is available`;
      }
    }

    if (detailEl) {
      if (isManaged) {
        detailEl.textContent = `Your install is managed by ${mgrName}. Run the command below to upgrade, then restart 23step Overlay.`;
      } else if (u.state === "ready" && /installed on disk/i.test(String(u.detail || ""))) {
        detailEl.textContent = hasCliBinary
          ? `23step ${nextLabel} is installed on disk. Restart now to apply it and update the 23step CLI + local services.`
          : `23step ${nextLabel} is already installed on disk. Restart 23step Overlay to switch to the new release.`;
      } else if (u.state === "ready") {
        detailEl.textContent = hasCliBinary
          ? `23step ${nextLabel} has been verified. Restart now to update both 23step Overlay and the 23step CLI (+ local services), or skip this release.`
          : `23step ${nextLabel} has been downloaded and verified. Restart 23step Overlay now to apply it, or skip this release.`;
      } else {
        detailEl.textContent = hasCliBinary
          ? `A new signed release (${nextLabel}) is available. Download and restart to update both Overlay and the 23step CLI, or skip this release.`
          : `A new signed release (${nextLabel}) is available. Download and restart to upgrade, or skip this release.`;
      }
    }

    if (installBtn) {
      installBtn.disabled = isBusy;
      if (isBusy) {
        installBtn.textContent = "Updating…";
      } else if (isManaged) {
        installBtn.textContent = "Copy Upgrade Command";
      } else if (u.state === "ready") {
        installBtn.textContent = "Restart & Update";
      } else {
        installBtn.textContent = "Update & Restart";
      }
    }
    if (skipBtn) skipBtn.disabled = isBusy;
    if (laterBtn) laterBtn.disabled = isBusy;
  }

  async function copyUpgradeCommand() {
    if (!bridge.copyUpgradeCommand) return;
    const ok = await bridge.copyUpgradeCommand();
    if (ok) {
      if (copyCmdBtn) {
        copyCmdBtn.textContent = "Copied";
        setTimeout(() => {
          copyCmdBtn.textContent = "Copy";
        }, 1600);
      }
      if (installBtn && latestStatus && latestStatus.managedBy) {
        installBtn.textContent = "Copied!";
        setTimeout(() => {
          if (latestStatus && latestStatus.managedBy) {
            installBtn.textContent = "Copy Upgrade Command";
          }
        }, 1600);
      }
    }
  }

  if (copyCmdBtn) {
    copyCmdBtn.addEventListener("click", () => {
      copyUpgradeCommand().catch(() => {});
    });
  }

  if (releaseNotesBtn) {
    releaseNotesBtn.addEventListener("click", () => {
      bridge.openExternal(releaseNotesUrlFor(latestStatus)).catch(() => {});
    });
  }

  if (installBtn) {
    installBtn.addEventListener("click", async () => {
      if (latestStatus && latestStatus.managedBy && latestStatus.upgradeCommand) {
        await copyUpgradeCommand();
        return;
      }
      installing = true;
      renderStatus(latestStatus);
      try {
        const res = await bridge.installUpdateNow();
        if (res && res.status) {
          installing = false;
          renderStatus(res.status);
        }
      } catch (err) {
        installing = false;
        if (errorNote) {
          errorNote.textContent = (err && err.message) || "Failed to install update";
          errorNote.hidden = false;
        }
        renderStatus(latestStatus);
      }
    });
  }

  if (laterBtn) {
    laterBtn.addEventListener("click", () => {
      bridge.deferUpdate().catch(() => {});
    });
  }

  if (skipBtn) {
    skipBtn.addEventListener("click", () => {
      const targetKey = latestStatus
        ? latestStatus.releaseKey || latestStatus.availableVersion || latestStatus.availableCommit || ""
        : "";
      bridge.skipUpdateVersion(targetKey).catch(() => {});
    });
  }

  window.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && !installing) {
      bridge.deferUpdate().catch(() => {});
    }
  });

  if (typeof bridge.onUpdateState === "function") {
    bridge.onUpdateState((snap) => {
      if (snap && !snap.cliUpdating && snap.state !== "downloading" && snap.state !== "checking") {
        installing = false;
      }
      renderStatus(snap);
    });
  }

  if (typeof bridge.getUpdateState === "function") {
    bridge
      .getUpdateState()
      .then((res) => {
        if (res && typeof res.hasCliBinary === "boolean") {
          hasCliBinary = res.hasCliBinary;
        }
        if (res && res.updateStatus) {
          renderStatus(res.updateStatus);
        }
      })
      .catch(() => {});
  }
})();
