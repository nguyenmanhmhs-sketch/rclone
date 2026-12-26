import { getLang, setLang, t, localizeDriveName, applyStaticI18n } from "./i18n.js";

const state = {
  sessionToken: "",
  csrfToken: "",
  pairingId: "",
  pairTimer: null,
  eventSource: null,
  latest: null,
  cfg: null,
  supportedFlags: {},
  selectedAccountId: "",
  selectedPopoverTarget: "",
  lastCompletedOAuthId: "",
  discoveryByAccount: {},
  siteDrives: {},
  loadingSites: {},
  siteDriveErrors: {},
  megaFoldersByRemote: {},
  loadingMegaFolders: {},
  gdriveDiscoveryByAccount: {},
  loadingGDrive: {},
  gdriveReauthAccountId: "",
  lastHomeKey: "",
  lastFeedKey: "",
  lastCloudKey: "",
  lastQueueKey: "",
  avatarUrls: {},
  searchQuery: "",
  showHidden: false,
  showHiddenSharePoint: false,
  hiddenSharePoint: loadHiddenSharePoint(),
  bootId: "",
  lastOpenAt: 0,
  lastOpenId: "",
  attachContext: null,
  letterContext: null,
  renameContext: null,
  folderCtx: null,
  megaReconnectContext: null,
  autoAttaching: {},
};

const STORAGE_KEY = "winmgr_session_v1";
const STORAGE_HIDDEN_SP_KEY = "winmgr_hidden_sp_v1";
const el = (id) => document.getElementById(id);

function loadHiddenSharePoint() {
  try {
    const raw = localStorage.getItem(STORAGE_HIDDEN_SP_KEY);
    const parsed = raw ? JSON.parse(raw) : {};
    return parsed && typeof parsed === "object" ? parsed : {};
  } catch {
    return {};
  }
}

function isSharePointHidden(key) {
  return Boolean(state.hiddenSharePoint && state.hiddenSharePoint[key]);
}

function toggleSharePointHidden(key, label) {
  const next = { ...(state.hiddenSharePoint || {}) };
  const willHide = !next[key];
  if (willHide) {
    next[key] = true;
  } else {
    delete next[key];
  }
  state.hiddenSharePoint = next;
  try {
    localStorage.setItem(STORAGE_HIDDEN_SP_KEY, JSON.stringify(next));
  } catch { /* ignore */ }
  renderCloudExplorer(true);
  toast(t(willHide ? "cloud.spItemHiddenToast" : "cloud.spItemShownToast", { name: label || key }));
}

window.addEventListener("unhandledrejection", (ev) => {
  if (!ev.reason) return;
  if (ev.reason.name === "AbortError") return;
  const msg = ev.reason.message || String(ev.reason);
  // Silent background re-pairing / reconnect handles transient session and loopback drops quietly.
  if (
    msg === t("msg.sessionExpired") ||
    msg === t("msg.backendDisconnected") ||
    msg === "Failed to fetch" ||
    msg.includes("NetworkError")
  ) {
    return;
  }
  toast(msg);
});

function toast(msg, ms = 4200) {
  const box = el("toast");
  box.textContent = msg;
  box.classList.remove("hidden");
  clearTimeout(toast._t);
  toast._t = setTimeout(() => box.classList.add("hidden"), ms);
}

function makeReqId() {
  if (crypto && crypto.randomUUID) return crypto.randomUUID();
  return String(Date.now()) + "-" + Math.random().toString(16).slice(2);
}

function saveSessionLocal() {
  try {
    if (state.sessionToken && state.csrfToken) {
      localStorage.setItem(STORAGE_KEY, JSON.stringify({
        sessionToken: state.sessionToken,
        csrfToken: state.csrfToken,
      }));
    } else {
      localStorage.removeItem(STORAGE_KEY);
    }
  } catch { /* ignore storage errors */ }
}

function loadSessionLocal() {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (!raw) return false;
    const parsed = JSON.parse(raw);
    if (parsed && parsed.sessionToken && parsed.csrfToken) {
      state.sessionToken = parsed.sessionToken;
      state.csrfToken = parsed.csrfToken;
      return true;
    }
  } catch { /* ignore */ }
  return false;
}

window.addEventListener("storage", (ev) => {
  if (ev.key !== STORAGE_KEY || !ev.newValue) return;
  try {
    const parsed = JSON.parse(ev.newValue);
    if (parsed && parsed.sessionToken && parsed.csrfToken && parsed.sessionToken !== state.sessionToken) {
      state.sessionToken = parsed.sessionToken;
      state.csrfToken = parsed.csrfToken;
      if (state.pairTimer) {
        clearInterval(state.pairTimer);
        state.pairTimer = null;
      }
      el("pairing-panel").classList.add("hidden");
      el("app-shell").classList.remove("hidden");
      refreshState().catch(() => {});
    }
  } catch { /* ignore */ }
});

async function apiFetch(path, opts = {}, retriedAfterSync = false) {
  const usedToken = state.sessionToken;
  const headers = new Headers(opts.headers || {});
  if (usedToken) headers.set("X-WinMgr-Session", usedToken);
  if (opts.method && opts.method !== "GET") {
    if (state.csrfToken) headers.set("X-WinMgr-CSRF", state.csrfToken);
    headers.set("X-Idempotency-Key", makeReqId());
    if (opts.body && !headers.has("Content-Type")) {
      headers.set("Content-Type", "application/json");
    }
  }
  let resp;
  try {
    resp = await fetch(path, { credentials: "same-origin", ...opts, headers });
  } catch {
    await new Promise((r) => setTimeout(r, 350));
    try {
      resp = await fetch(path, { credentials: "same-origin", ...opts, headers });
    } catch {
      throw new Error(t("msg.backendDisconnected"));
    }
  }
  if (resp.status === 401) {
    // Another open Cloud Drive window may have refreshed the shared cookie/localStorage token.
    if (!retriedAfterSync && loadSessionLocal() && state.sessionToken && state.sessionToken !== usedToken) {
      return apiFetch(path, opts, true);
    }
    if (state.sessionToken && state.sessionToken !== usedToken) {
      return apiFetch(path, opts, true);
    }
    if (!opts.skipDisconnect) {
      disconnectSession(true);
    }
    throw new Error(t("msg.sessionExpired"));
  }
  if (!resp.ok) {
    const text = await resp.text();
    throw new Error(text.trim() || `HTTP ${resp.status}`);
  }
  return resp;
}

let disconnectPanelTimer = null;

function disconnectSession(autoRestartPairing = false) {
  if (pairingPromise && !state.sessionToken) {
    return;
  }
  state.sessionToken = "";
  state.csrfToken = "";
  saveSessionLocal();
  if (state.eventSource) {
    state.eventSource.close();
    state.eventSource = null;
  }
  if (state.pairTimer) {
    clearInterval(state.pairTimer);
    state.pairTimer = null;
  }
  if (disconnectPanelTimer) {
    clearTimeout(disconnectPanelTimer);
    disconnectPanelTimer = null;
  }
  if (!autoRestartPairing || !state.latest) {
    el("pairing-panel").classList.remove("hidden");
    el("app-shell").classList.add("hidden");
  } else {
    // Wait briefly before flashing pairing UI so <50ms silent re-auth causes zero flicker.
    disconnectPanelTimer = setTimeout(() => {
      disconnectPanelTimer = null;
      if (!state.sessionToken) {
        el("pairing-panel").classList.remove("hidden");
        el("app-shell").classList.add("hidden");
      }
    }, 300);
  }
  if (autoRestartPairing) {
    beginAutoPairing().catch(() => {});
  }
}

let sseRetryTimer = null;
function connectSSE() {
  if (sseRetryTimer) {
    clearTimeout(sseRetryTimer);
    sseRetryTimer = null;
  }
  if (state.eventSource) state.eventSource.close();
  const es = new EventSource("/api/events");
  es.addEventListener("update", () => {
    refreshState().catch(() => {});
  });
  es.onerror = () => {
    if (!state.sessionToken) {
      es.close();
      return;
    }
    const closed = es.readyState === EventSource.CLOSED;
    if (sseRetryTimer) return;
    sseRetryTimer = setTimeout(() => {
      sseRetryTimer = null;
      if (!state.sessionToken) return;
      refreshState()
        .then(() => {
          if (closed && state.sessionToken) connectSSE();
        })
        .catch(() => {
          if (state.sessionToken) connectSSE();
        });
    }, 2500);
  };
  state.eventSource = es;
}

function formatBytes(n) {
  if (!n || n <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let idx = 0;
  let val = n;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val >= 10 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`;
}

function initialsFrom(name, email) {
  const src = (name || email || "M").trim();
  const parts = src.split(/\s+/).filter(Boolean);
  if (parts.length >= 2) return (parts[0][0] + parts[parts.length - 1][0]).toUpperCase();
  return src.slice(0, 2).toUpperCase();
}

function displayMountLabel(m) {
  const raw = m.config.label || m.config.remote;
  return localizeDriveName(raw);
}

function mountShortBadge(m) {
  const dl = (m && m.config && m.config.drive_letter) || "";
  if (dl.startsWith("/")) return "📁";
  return dl;
}

function isLinuxHost() {
  return !!(state.latest && state.latest.os === "linux");
}

function switchLanguage(lang) {
  const normalized = setLang(lang);
  el("lang-select").value = normalized;
  el("cfg-lang").value = normalized;
  state.lastHomeKey = "";
  state.lastFeedKey = "";
  state.lastCloudKey = "";
  state.lastQueueKey = "";
  renderAll();
  if (state.cfg && !el("settings-modal").classList.contains("hidden")) {
    fillMountForm();
  }
}

function pillClassForAccountStatus(st) {
  switch (st) {
    case "up_to_date": return { cls: "green", text: t("acc.upToDate") };
    case "syncing": return { cls: "blue", text: t("acc.syncing") };
    case "needs_auth": return { cls: "red", text: t("acc.needsAuth") };
    case "warning": return { cls: "yellow", text: t("acc.warning") };
    default: return { cls: "gray", text: t("acc.offline") };
  }
}

function badgeForMountState(m) {
  switch (m.state) {
    case "HEALTHY":
      if (m.vfsStats && m.vfsStats.diskCache && (m.vfsStats.diskCache.uploadsInProgress > 0 || m.vfsStats.diskCache.uploadsQueued > 0)) {
        return { cls: "blue", text: t("state.syncing") };
      }
      return { cls: "green", text: t("state.healthy") };
    case "STARTING": return { cls: "blue", text: t("state.starting") };
    case "STOPPING": return { cls: "yellow", text: t("state.stopping") };
    case "STOPPED": return { cls: "gray", text: t("state.stopped") };
    case "NEEDS_AUTH": return { cls: "red", text: t("state.needsAuth") };
    case "DEGRADED":
    case "BACKOFF": return { cls: "yellow", text: t("state.attention") };
    case "FAILED": return { cls: "red", text: t("state.failed") };
    default: return { cls: "gray", text: t("state.waiting") };
  }
}

function explainErrorKind(kind) {
  switch (kind) {
    case "locked": return t("activity.errLocked");
    case "auth": return t("activity.errAuth");
    case "permanent": return t("activity.errPermanent");
    case "transient": return t("activity.errTransient");
    default: return t("activity.errDefault");
  }
}

async function ensureAvatarLoaded(acc) {
  if (!acc || !acc.hasAvatar || state.avatarUrls[acc.id]) return;
  state.avatarUrls[acc.id] = "loading";
  try {
    const resp = await apiFetch(`/api/accounts/${encodeURIComponent(acc.id)}/avatar`);
    const blob = await resp.blob();
    state.avatarUrls[acc.id] = URL.createObjectURL(blob);
    renderAccountChrome();
  } catch {
    state.avatarUrls[acc.id] = "";
  }
}

let refreshInFlight = null;
let refreshQueued = false;

async function refreshState() {
  if (refreshInFlight) {
    refreshQueued = true;
    return refreshInFlight;
  }
  refreshInFlight = (async () => {
    try {
      await fetchAndApplyState();
    } finally {
      refreshInFlight = null;
      if (refreshQueued) {
        refreshQueued = false;
        refreshState().catch(() => {});
      }
    }
  })();
  return refreshInFlight;
}

async function fetchAndApplyState(fetchOpts = {}) {
  const resp = await apiFetch("/api/state", fetchOpts);
  const data = await resp.json();
  if (state.bootId && data.bootId && data.bootId !== state.bootId) {
    window.location.reload();
    return;
  }
  if (data.bootId) state.bootId = data.bootId;
  state.latest = data;
  state.supportedFlags = data.supportedFlags || {};
  const accounts = data.accounts || [];
  const oauth = data.oauth || data.pkce;
  if (oauth && oauth.status === "completed" && oauth.accountId && oauth.id !== state.lastCompletedOAuthId) {
    state.lastCompletedOAuthId = oauth.id;
    state.selectedAccountId = oauth.accountId;
    delete state.discoveryByAccount[oauth.accountId];
    loadAccountDiscovery(oauth.accountId).then(async (discData) => {
      const targetAcc = ((state.latest && state.latest.accounts) || []).find((a) => a.id === oauth.accountId);
      const drives = (discData && discData.myDrives) || [];
      if (targetAcc && (!targetAcc.mountIds || targetAcc.mountIds.length === 0) && drives.length > 0 && !drives[0].mountedDrive) {
        await autoAttachDrive(targetAcc, drives[0], "", "", null, true);
      } else {
        toast(t("oauth.connectedToast", { name: oauth.accountEmail || oauth.accountName || "Microsoft" }));
      }
    }).catch(() => {});
  }
  if (accounts.length > 0 && (!state.selectedAccountId || !accounts.some((a) => a.id === state.selectedAccountId))) {
    state.selectedAccountId = accounts[0].id;
  }
  const megaMounts = (data.mounts || []).filter((m) => (m.config.provider || "").toLowerCase() === "mega");
  const curTarget = state.selectedPopoverTarget || "";
  const validMsTarget = curTarget.startsWith("ms:") && accounts.some((a) => "ms:" + a.id === curTarget);
  const validMegaTarget = curTarget.startsWith("mega:") && megaMounts.some((m) => "mega:" + m.config.id === curTarget);
  if (!validMsTarget && !validMegaTarget) {
    if (accounts.length > 0) {
      state.selectedPopoverTarget = "ms:" + state.selectedAccountId;
    } else if (megaMounts.length > 0) {
      state.selectedPopoverTarget = "mega:" + megaMounts[0].config.id;
    } else {
      state.selectedPopoverTarget = "";
    }
  }
  for (const a of accounts) {
    ensureAvatarLoaded(a);
  }
  renderAll();
}

function renderAll() {
  if (!state.latest) return;
  renderTopStatus();
  renderAccountChrome();
  renderOAuthBanner();
  renderUpdateUI();
  renderHome();
  renderCloudExplorer();
  renderQueue();
  syncAdvancedSelectors();
  renderTrashCloudLinks();
}

function friendlySummaryText(summary) {
  switch (summary && summary.color) {
    case "green": return t("summary.green");
    case "blue": return t("summary.blue", { count: summary.uploading || 0 });
    case "red": return t("summary.red");
    case "yellow": return t("summary.yellow");
    case "gray": return t("summary.gray");
    default: return t("summary.checking");
  }
}

function renderTopStatus() {
  const { summary, mounts } = state.latest;
  el("status-dot").className = `dot ${summary.color || "gray"}`;
  const activeCount = (mounts || []).filter((m) => m.state !== "STOPPED").length;
  el("summary-label").textContent = t("summary.activeCount", {
    text: friendlySummaryText(summary),
    active: activeCount,
    total: (mounts || []).length,
  });

  const qTotal = (summary.uploading || 0) + (summary.queued || 0) + (summary.paused || 0);
  const qBadge = el("queue-badge");
  qBadge.textContent = String(qTotal);
  qBadge.classList.toggle("hidden", qTotal === 0);

  const speeds = (mounts || []).map((m) => (m.coreStats ? m.coreStats.speed : 0)).filter((s) => s > 0);
  const speedText = speeds.length > 0 ? t("activity.speed", { speed: formatBytes(speeds.reduce((a, b) => a + b, 0)) }) : t("activity.idle");
  el("stat-queue").textContent = t("activity.statsLine", {
    speedText,
    up: summary.uploading,
    q: summary.queued,
    paused: summary.paused,
  });
}

function applyAvatarVisual(acc, imgEl, fallbackEl, megaMount = null) {
  if (megaMount) {
    imgEl.classList.add("hidden");
    fallbackEl.classList.remove("hidden");
    fallbackEl.classList.add("mega");
    fallbackEl.textContent = "M";
    return;
  }
  fallbackEl.classList.remove("mega");
  const url = acc && state.avatarUrls[acc.id];
  if (url && url !== "loading") {
    imgEl.src = url;
    imgEl.classList.remove("hidden");
    fallbackEl.classList.add("hidden");
  } else {
    imgEl.classList.add("hidden");
    fallbackEl.classList.remove("hidden");
    fallbackEl.textContent = acc ? initialsFrom(acc.displayName, acc.email) : "?";
  }
}

function getActivePopoverSelection() {
  const accounts = (state.latest && state.latest.accounts) || [];
  const mounts = (state.latest && state.latest.mounts) || [];
  const megaMounts = mounts.filter((m) => (m.config.provider || "").toLowerCase() === "mega");
  const tgt = state.selectedPopoverTarget || "";

  if (tgt.startsWith("mega:")) {
    const mid = tgt.slice(5);
    const m = megaMounts.find((x) => x.config.id === mid);
    if (m) return { kind: "mega", acc: null, mega: m, accounts, megaMounts };
  }
  if (tgt.startsWith("ms:")) {
    const aid = tgt.slice(3);
    const a = accounts.find((x) => x.id === aid);
    if (a) return { kind: "ms", acc: a, mega: null, accounts, megaMounts };
  }
  const activeAcc = accounts.find((a) => a.id === state.selectedAccountId) || accounts[0] || null;
  if (activeAcc) {
    return { kind: "ms", acc: activeAcc, mega: null, accounts, megaMounts };
  }
  if (megaMounts.length > 0) {
    return { kind: "mega", acc: null, mega: megaMounts[0], accounts, megaMounts };
  }
  return { kind: "none", acc: null, mega: null, accounts, megaMounts };
}

function renderAccountChrome() {
  const { kind, acc: activeAcc, mega: activeMega, accounts, megaMounts } = getActivePopoverSelection();

  applyAvatarVisual(activeAcc, el("top-avatar-img"), el("top-avatar-fallback"), activeMega);
  applyAvatarVisual(activeAcc, el("pop-avatar-img"), el("pop-avatar-fallback"), activeMega);

  if (kind === "mega" && activeMega) {
    const mLabel = displayMountLabel(activeMega);
    el("pop-greeting").textContent = t("pop.greetingUser", { name: mLabel });
    el("pop-email").textContent = `${activeMega.config.account_email || "MEGA.nz"} · ${mountShortBadge(activeMega)}`;
    el("btn-popover-disconnect").disabled = false;
    el("btn-popover-disconnect").classList.remove("hidden");
    if (activeMega.quota && activeMega.quota.total > 0) {
      const pct = Math.min(100, Math.max(0, activeMega.quota.percent || Math.round((activeMega.quota.used * 100) / activeMega.quota.total)));
      el("pop-quota-card").classList.remove("hidden");
      el("pop-quota-text").textContent = t("pop.quotaUsed", {
        pct,
        total: formatBytes(activeMega.quota.total),
        used: formatBytes(activeMega.quota.used),
      });
      el("pop-quota-bar").style.width = `${Math.max(2, pct)}%`;
    } else {
      el("pop-quota-card").classList.add("hidden");
    }
  } else if (kind === "ms" && activeAcc) {
    el("pop-greeting").textContent = t("pop.greetingUser", { name: activeAcc.displayName || "User" });
    el("pop-email").textContent = activeAcc.email || t("pop.emailFallback");
    el("btn-popover-disconnect").disabled = false;
    el("btn-popover-disconnect").classList.remove("hidden");
    if (activeAcc.quota && activeAcc.quota.total > 0) {
      el("pop-quota-card").classList.remove("hidden");
      el("pop-quota-text").textContent = t("pop.quotaUsed", {
        pct: activeAcc.quota.percent,
        total: formatBytes(activeAcc.quota.total),
        used: formatBytes(activeAcc.quota.used),
      });
      el("pop-quota-bar").style.width = `${Math.min(100, Math.max(2, activeAcc.quota.percent))}%`;
    } else {
      el("pop-quota-card").classList.add("hidden");
    }
  } else {
    el("pop-greeting").textContent = t("pop.greetingEmpty");
    el("pop-email").textContent = t("pop.emailEmpty");
    el("btn-popover-disconnect").disabled = true;
    el("btn-popover-disconnect").classList.add("hidden");
    el("pop-quota-card").classList.add("hidden");
  }

  const list = el("popover-account-list");
  list.replaceChildren();
  for (const acc of accounts) {
    const row = document.createElement("button");
    row.type = "button";
    const isSel = kind === "ms" && activeAcc && acc.id === activeAcc.id;
    row.className = "pop-acc-item" + (isSel ? " selected" : "");
    const av = document.createElement("span");
    av.className = "avatar-circle small";
    av.textContent = initialsFrom(acc.displayName, acc.email);

    const meta = document.createElement("div");
    meta.className = "pop-acc-meta";
    const strong = document.createElement("strong");
    strong.textContent = acc.displayName || acc.email;
    const sub = document.createElement("span");
    sub.textContent = acc.email || t("acc.drivesCount", { count: (acc.mountIds || []).length });
    meta.append(strong, sub);

    const badge = pillClassForAccountStatus(acc.status);
    const pill = document.createElement("span");
    pill.className = `status-pill ${badge.cls}`;
    pill.textContent = badge.text;

    row.append(av, meta, pill);
    row.onclick = () => {
      state.selectedAccountId = acc.id;
      state.selectedPopoverTarget = "ms:" + acc.id;
      renderAccountChrome();
      renderCloudExplorer(true);
      el("account-popover").classList.add("hidden");
      if (acc.status === "needs_auth") {
        startBrowserOAuth(acc.id, acc.remotes && acc.remotes[0] ? `${acc.remotes[0]}:` : "");
        return;
      }
      switchView("cloud");
      loadAccountDiscovery(acc.id).catch((e) => toast(e.message));
    };
    list.append(row);
  }

  for (const m of megaMounts) {
    const row = document.createElement("button");
    row.type = "button";
    const isSel = kind === "mega" && activeMega && m.config.id === activeMega.config.id;
    row.className = "pop-acc-item" + (isSel ? " selected" : "");
    const av = document.createElement("span");
    av.className = "avatar-circle small mega";
    av.textContent = "M";

    const meta = document.createElement("div");
    meta.className = "pop-acc-meta";
    const strong = document.createElement("strong");
    strong.textContent = displayMountLabel(m);
    const sub = document.createElement("span");
    sub.textContent = `${m.config.account_email || "MEGA.nz"} · ${m.config.drive_letter}`;
    meta.append(strong, sub);

    const st = badgeForMountState(m);
    const pill = document.createElement("span");
    pill.className = `status-pill ${st.cls}`;
    pill.textContent = t("cloud.megaBadge");

    row.append(av, meta, pill);
    row.onclick = () => {
      state.selectedPopoverTarget = "mega:" + m.config.id;
      renderAccountChrome();
      renderCloudExplorer(true);
      el("account-popover").classList.add("hidden");
      switchView("cloud");
    };
    list.append(row);
  }
}

function renderOAuthBanner() {
  const oauth = state.latest && (state.latest.oauth || state.latest.pkce);
  const box = el("oauth-live-banner");
  if (!oauth || oauth.status !== "pending") {
    if (oauth && oauth.status === "error" && oauth.error) {
      box.classList.remove("hidden");
      box.replaceChildren();
      const msg = document.createElement("span");
      msg.textContent = t("oauth.errBanner", { err: oauth.error });
      const isGDriveErr = (oauth.provider || "").toLowerCase() === "gdrive";
      const retryBtn = document.createElement("button");
      retryBtn.type = "button";
      retryBtn.className = "btn small primary";
      retryBtn.textContent = t("oauth.retry");
      retryBtn.onclick = () => {
        if (isGDriveErr) {
          openGDriveModal(oauth.accountId || "", false);
        } else {
          startBrowserOAuth();
        }
      };
      box.append(msg, retryBtn);
      if (isGDriveErr) {
        const customBtn = document.createElement("button");
        customBtn.type = "button";
        customBtn.className = "btn small";
        customBtn.textContent = t("gdrive.useCustomClientBtn");
        customBtn.onclick = () => openGDriveModal(oauth.accountId || "", false, true);
        box.append(customBtn);
      }
      return;
    }
    box.classList.add("hidden");
    return;
  }

  box.classList.remove("hidden");
  box.replaceChildren();
  const txt = document.createElement("span");
  txt.textContent = oauth.browserOpened ? t("oauth.browserOpened") : t("oauth.manualLink");

  const acts = document.createElement("div");
  acts.className = "row-gap";
  let openCtrl;
  if ((oauth.provider || "").toLowerCase() === "gdrive") {
    openCtrl = document.createElement("button");
    openCtrl.type = "button";
    openCtrl.className = "btn small primary";
    openCtrl.textContent = t("oauth.openBrowserNow");
    openCtrl.onclick = async () => {
      try {
        await apiFetch("/api/oauth/login/reopen", { method: "POST", body: "{}" });
      } catch (e) {
        toast(e.message);
      }
    };
  } else {
    openCtrl = document.createElement("a");
    openCtrl.href = oauth.authorizeUrl;
    openCtrl.target = "_blank";
    openCtrl.rel = "noopener noreferrer";
    openCtrl.className = "btn small primary";
    openCtrl.textContent = t("oauth.openBrowserNow");
  }
  const cancelBtn = document.createElement("button");
  cancelBtn.type = "button";
  cancelBtn.className = "btn small";
  cancelBtn.textContent = t("oauth.cancel");
  cancelBtn.onclick = async () => {
    await apiFetch("/api/oauth/login/cancel", { method: "POST", body: "{}" });
    await refreshState();
  };
  acts.append(openCtrl, cancelBtn);
  box.append(txt, acts);
}

function renderHome() {
  const { summary, mounts } = state.latest;
  const heroIcon = el("hero-icon");
  heroIcon.className = `hero-badge ${summary.color || "gray"}`;
  if (summary.color === "green") {
    el("hero-title").textContent = t("home.heroGreenTitle");
    el("hero-sub").textContent = t("home.heroGreenSub");
  } else if (summary.color === "blue") {
    el("hero-title").textContent = t("home.heroBlueTitle");
    el("hero-sub").textContent = t("home.heroBlueSub", { up: summary.uploading, q: summary.queued });
  } else if (summary.color === "red") {
    el("hero-title").textContent = t("home.heroRedTitle");
    el("hero-sub").textContent = t("home.heroRedSub");
  } else if (summary.color === "yellow") {
    el("hero-title").textContent = t("home.heroYellowTitle");
    el("hero-sub").textContent = summary.paused > 0
      ? t("home.heroYellowPaused", { paused: summary.paused })
      : t("home.heroYellowSlow");
  } else {
    el("hero-title").textContent = t("home.heroGrayTitle");
    el("hero-sub").textContent = t("home.heroGraySub");
  }

  const q = state.searchQuery.trim().toLowerCase();
  const accounts = (state.latest && state.latest.accounts) || [];
  const allMounts = mounts || [];
  const authMount = allMounts.find((m) => m.state === "NEEDS_AUTH");
  const hasActiveMount = allMounts.some((m) => m.state !== "STOPPED");
  const btnStopAll = el("btn-stop-all");
  if (btnStopAll) {
    btnStopAll.dataset.mode = hasActiveMount ? "stop" : "start";
    btnStopAll.textContent = hasActiveMount ? t("nav.stopAll") : t("nav.startAll");
    btnStopAll.disabled = allMounts.length === 0;
  }
  const btnBannerStopAll = el("btn-banner-stop-all");
  if (btnBannerStopAll) {
    btnBannerStopAll.classList.toggle("hidden", !hasActiveMount);
  }

  const heroActions = el("hero-actions");
  if (heroActions) {
    heroActions.replaceChildren();
    if (authMount) {
      const hb = document.createElement("button");
      hb.type = "button";
      hb.className = "btn small primary";
      hb.textContent = reauthButtonLabel(authMount);
      hb.onclick = () => reauthMount(authMount);
      heroActions.append(hb);
    }
  }
  const hiddenCount = allMounts.filter((m) => !!m.config.hidden).length;
  const filtered = allMounts.filter((m) => {
    if (!q && m.config.hidden && !state.showHidden) return false;
    if (!q) return true;
    return [m.config.drive_letter, m.config.label, displayMountLabel(m), m.config.remote, m.config.account_email].some(
      (s) => s && s.toLowerCase().includes(q)
    );
  });

  const homeKey = JSON.stringify({
    lang: getLang(),
    q,
    showHidden: state.showHidden,
    hiddenCount,
    acc: accounts.map((a) => [a.id, a.email, a.mountIds, a.quota ? a.quota.used : -1, a.quota ? a.quota.total : -1]),
    ms: filtered.map((m) => [
      m.config.id,
      m.config.drive_letter,
      m.config.label,
      m.config.provider || "",
      !!m.config.hidden,
      m.config.account_email,
      m.state,
      m.needsRestart,
      m.vfsStats && m.vfsStats.diskCache ? m.vfsStats.diskCache.bytesUsed : 0,
      m.vfsStats && m.vfsStats.diskCache ? m.vfsStats.diskCache.uploadsInProgress : 0,
      m.vfsStats && m.vfsStats.diskCache ? m.vfsStats.diskCache.uploadsQueued : 0,
      m.quota ? m.quota.used : -1,
      m.quota ? m.quota.total : -1,
    ]),
  });

  const list = el("home-mounts-list");
  if (homeKey !== state.lastHomeKey) {
    state.lastHomeKey = homeKey;
    list.replaceChildren();
    if (filtered.length === 0) {
      const empty = document.createElement("p");
      empty.className = "muted";
      empty.textContent = q ? t("home.emptySearch") : (hiddenCount > 0 ? t("home.allHidden") : t("home.emptyNone"));
      list.append(empty);
    }

    for (let idx = 0; idx < filtered.length; idx++) {
      const m = filtered[idx];
      const row = document.createElement("div");
      row.className = "drive-row" + (m.state !== "STOPPED" ? " clickable-drive" : "") + (m.config.hidden ? " is-hidden" : "");
      if (m.state !== "STOPPED") {
        row.title = t("home.dblClickHint", { letter: m.config.drive_letter });
        row.onclick = (ev) => {
          if (ev.target.closest("button, a, input, select")) return;
          openDriveFolder(m.config.id);
        };
      }

      const head = document.createElement("div");
      head.className = "drive-row-head";

      const info = document.createElement("div");
      info.className = "drive-info";
      const letter = document.createElement("span");
      letter.className = "drive-letter";
      letter.textContent = mountShortBadge(m);
      const meta = document.createElement("div");
      meta.className = "drive-meta";
      const strong = document.createElement("strong");
      strong.textContent = displayMountLabel(m);
      if (m.config.provider === "mega") {
        const prov = document.createElement("span");
        prov.className = "provider-badge mega";
        prov.textContent = t("cloud.megaBadge");
        strong.append(prov);
      } else if (m.config.provider === "gdrive") {
        const prov = document.createElement("span");
        prov.className = "provider-badge gdrive";
        prov.textContent = t("cloud.gdriveBadge");
        strong.append(prov);
      }
      if (m.config.read_only) {
        const ro = document.createElement("span");
        ro.className = "provider-badge readonly";
        ro.textContent = t("home.readOnlyBadge");
        strong.append(ro);
      }
      const sub = document.createElement("small");
      const usedBytes = m.vfsStats && m.vfsStats.diskCache ? m.vfsStats.diskCache.bytesUsed : 0;
      const linkedAcc = accounts.find((a) => (a.mountIds || []).includes(m.config.id));
      const accEmail = m.config.account_email || (linkedAcc && (linkedAcc.email || linkedAcc.displayName)) || "";
      const accLabel = accEmail ? `${accEmail} · ` : "";
      const cacheText = usedBytes > 0 ? t("home.cacheSize", { size: formatBytes(usedBytes) }) : t("home.readyLocal");
      sub.textContent = `${accLabel}${cacheText}${m.needsRestart ? t("home.needsRestart") : ""}`;
      meta.append(strong, sub);
      info.append(letter, meta);

      const headRight = document.createElement("div");
      headRight.className = "drive-head-right";

      if (!q && filtered.length > 1) {
        const btnUp = document.createElement("button");
        btnUp.type = "button";
        btnUp.className = "btn btn-icon-mini";
        btnUp.textContent = "↑";
        btnUp.title = t("btn.moveUpTitle");
        btnUp.setAttribute("aria-label", t("btn.moveUpTitle"));
        btnUp.disabled = idx === 0;
        btnUp.onclick = () => moveMountOrder(m, "up");

        const btnDown = document.createElement("button");
        btnDown.type = "button";
        btnDown.className = "btn btn-icon-mini";
        btnDown.textContent = "↓";
        btnDown.title = t("btn.moveDownTitle");
        btnDown.setAttribute("aria-label", t("btn.moveDownTitle"));
        btnDown.disabled = idx === filtered.length - 1;
        btnDown.onclick = () => moveMountOrder(m, "down");

        headRight.append(btnUp, btnDown);
      }

      const btnHide = document.createElement("button");
      btnHide.type = "button";
      btnHide.className = "btn btn-icon-mini";
      btnHide.textContent = m.config.hidden ? t("btn.unhideMount") : t("btn.hideMount");
      btnHide.title = m.config.hidden ? t("btn.unhideMountTitle") : t("btn.hideMountTitle");
      btnHide.onclick = () => toggleMountHidden(m);
      headRight.append(btnHide);

      if (m.config.hidden) {
        const hiddenPill = document.createElement("span");
        hiddenPill.className = "status-pill gray";
        hiddenPill.textContent = t("home.hiddenBadge");
        headRight.append(hiddenPill);
      }

      const st = badgeForMountState(m);
      const pill = document.createElement("span");
      pill.className = `status-pill ${st.cls}`;
      pill.textContent = st.text;
      headRight.append(pill);
      head.append(info, headRight);

      const acts = document.createElement("div");
      acts.className = "drive-row-actions";

      const btnOpen = document.createElement("button");
      btnOpen.type = "button";
      btnOpen.className = "btn small";
      btnOpen.textContent = t("btn.openDrive", { letter: mountShortBadge(m) });
      btnOpen.disabled = m.state === "STOPPED";
      btnOpen.onclick = () => openDriveFolder(m.config.id);

      const btnRename = document.createElement("button");
      btnRename.type = "button";
      btnRename.className = "btn small";
      btnRename.title = t("btn.renameMountTitle");
      btnRename.textContent = t("btn.renameMount");
      btnRename.onclick = () => openRenameModal(m);

      const btnToggle = document.createElement("button");
      btnToggle.type = "button";
      btnToggle.className = m.state === "STOPPED" ? "btn small primary" : "btn small";
      btnToggle.textContent = m.state === "STOPPED" ? t("btn.resumeMount") : t("btn.pauseMount");
      btnToggle.onclick = () => toggleMount(m);

      const btnLetter = document.createElement("button");
      btnLetter.type = "button";
      btnLetter.className = "btn small";
      btnLetter.title = t("btn.changeLetterTitle");
      btnLetter.textContent = t("btn.changeLetter");
      btnLetter.onclick = () => openLetterModal(m);
      if (isLinuxHost()) btnLetter.classList.add("hidden");

      const btnRemove = document.createElement("button");
      btnRemove.type = "button";
      btnRemove.className = "btn small danger";
      btnRemove.title = t("btn.removeMountTitle");
      btnRemove.textContent = t("btn.removeMount");
      btnRemove.onclick = () => removeMountWithConfirm(m);

      acts.append(btnOpen, btnRename, btnLetter, btnToggle, btnRemove);
      const isMegaMount = (m.config.provider || "").toLowerCase() === "mega";
      const isGDriveMount = (m.config.provider || "").toLowerCase() === "gdrive";
      if (isMegaMount && (!m.config.remote || String(m.config.remote).trim().endsWith(":"))) {
        const btnSub = document.createElement("button");
        btnSub.type = "button";
        btnSub.className = "btn small";
        btnSub.textContent = t("btn.megaSub");
        btnSub.onclick = () => {
          state.selectedPopoverTarget = "mega:" + m.config.id;
          switchView("cloud");
          renderCloudExplorer(true);
          const remSec = remoteSectionName(m.config.remote);
          if (remSec) loadMegaFolders(remSec).catch(() => {});
        };
        acts.prepend(btnSub);
      }
      if (isGDriveMount && !m.config.root_folder_id) {
        const btnSub = document.createElement("button");
        btnSub.type = "button";
        btnSub.className = "btn small";
        btnSub.textContent = t("btn.megaSub");
        btnSub.onclick = () => openGDriveFolderPicker(m.config.account_id, m.config.drive_id || "", "");
        acts.prepend(btnSub);
      }
      if (m.state === "NEEDS_AUTH" || (isMegaMount && m.state === "FAILED")) {
        const btnReauth = document.createElement("button");
        btnReauth.type = "button";
        btnReauth.className = "btn small primary";
        btnReauth.textContent = reauthButtonLabel(m);
        btnReauth.onclick = () => reauthMount(m);
        acts.prepend(btnReauth);
      }

      const foot = document.createElement("div");
      foot.className = "drive-row-foot";

      const quota = m.quota || (linkedAcc && linkedAcc.quota) || null;
      const quotaWrap = document.createElement("div");
      quotaWrap.className = "drive-quota";
      if (quota && quota.total > 0) {
        const pct = Math.min(100, Math.max(0, quota.percent || Math.round((quota.used * 100) / quota.total)));
        const qLbl = document.createElement("span");
        qLbl.className = "drive-quota-text";
        qLbl.textContent = t("home.quotaUsedPct", {
          used: formatBytes(quota.used),
          total: formatBytes(quota.total),
          pct,
        });
        const barWrap = document.createElement("div");
        barWrap.className = "bar-wrap";
        const barFill = document.createElement("div");
        barFill.className = "bar-fill" + (pct >= 95 ? " danger" : (pct >= 80 ? " warn" : ""));
        barFill.style.width = `${Math.max(2, pct)}%`;
        barWrap.append(barFill);
        quotaWrap.append(qLbl, barWrap);
      } else if (quota && quota.used > 0) {
        const qLbl = document.createElement("span");
        qLbl.className = "drive-quota-text";
        qLbl.textContent = t("home.quotaUsedOnly", { used: formatBytes(quota.used) });
        quotaWrap.append(qLbl);
      }

      foot.append(quotaWrap, acts);
      row.append(head, foot);
      list.append(row);
    }

    if (!q && hiddenCount > 0) {
      const hBar = document.createElement("div");
      hBar.className = "hidden-drives-bar";
      const hBtn = document.createElement("button");
      hBtn.type = "button";
      hBtn.className = "link-btn";
      hBtn.textContent = state.showHidden
        ? t("home.hiddenToggleHide", { count: hiddenCount })
        : t("home.hiddenToggleShow", { count: hiddenCount });
      hBtn.onclick = () => {
        state.showHidden = !state.showHidden;
        renderHome();
      };
      hBar.append(hBtn);
      list.append(hBar);
    }
  }

  // Right notice card
  const unmountedAcc = accounts.find((a) => !a.mountIds || a.mountIds.length === 0);
  const pausedCount = summary.paused || 0;
  const nAct = el("notice-actions");
  nAct.replaceChildren();
  if (authMount) {
    const authProvider = (authMount.config.provider || "").toLowerCase();
    const isMegaAuth = authProvider === "mega";
    const isGDriveAuth = authProvider === "gdrive";
    const titleKey = isMegaAuth ? "home.noticeAuthMegaTitle" : (isGDriveAuth ? "home.noticeAuthGDriveTitle" : "home.noticeAuthTitle");
    const descKey = isMegaAuth ? "home.noticeAuthMegaDesc" : (isGDriveAuth ? "home.noticeAuthGDriveDesc" : "home.noticeAuthDesc");
    const btnKey = isMegaAuth ? "home.noticeAuthMegaBtn" : (isGDriveAuth ? "home.noticeAuthGDriveBtn" : "home.noticeAuthBtn");
    el("notice-title").textContent = t(titleKey);
    el("notice-desc").textContent = t(descKey, {
      letter: authMount.config.drive_letter,
      label: displayMountLabel(authMount),
    });
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn small primary";
    b.textContent = t(btnKey);
    b.onclick = () => reauthMount(authMount);
    nAct.append(b);
  } else if (pausedCount > 0) {
    el("notice-title").textContent = t("home.noticePausedTitle", { count: pausedCount });
    el("notice-desc").textContent = t("home.noticePausedDesc");
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn small primary";
    b.textContent = t("home.noticePausedBtn");
    b.onclick = () => switchView("activity");
    nAct.append(b);
  } else if (unmountedAcc) {
    const accName = unmountedAcc.email || unmountedAcc.displayName || "Microsoft";
    el("notice-title").textContent = t("home.noticeUnmountedTitle");
    el("notice-desc").textContent = t("home.noticeUnmountedDesc", { acc: accName });
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn small primary";
    b.textContent = t("home.noticeUnmountedBtn");
    b.onclick = () => {
      state.selectedAccountId = unmountedAcc.id;
      b.disabled = true;
      b.textContent = t("cloud.attaching");
      loadAccountDiscovery(unmountedAcc.id).then(async (discData) => {
        const drives = (discData && discData.myDrives) || [];
        if (drives.length > 0 && !drives[0].mountedDrive) {
          await autoAttachDrive(unmountedAcc, drives[0], "", "", null, true);
        } else {
          switchView("cloud");
        }
      }).catch((e) => {
        toast(e.message);
        b.disabled = false;
        b.textContent = t("home.noticeUnmountedBtn");
      });
    };
    nAct.append(b);
  } else {
    el("notice-title").textContent = t("home.noticeDefaultTitle");
    el("notice-desc").textContent = t("home.noticeDefaultDesc");
  }

  renderHomeFeed(mounts, q);
}

function formatRelativeTime(tsMs) {
  if (!tsMs || tsMs <= 0) return "";
  const diffSec = Math.max(0, Math.floor((Date.now() - tsMs) / 1000));
  if (diffSec < 60) return t("feed.justNow");
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return t("feed.minsAgo", { m: mins });
  const hrs = Math.floor(mins / 60);
  return t("feed.hoursAgo", { h: hrs });
}

function baseFileName(p) {
  const clean = (p || "").replaceAll("\\", "/");
  const idx = clean.lastIndexOf("/");
  return idx >= 0 ? clean.slice(idx + 1) : clean;
}

function renderHomeFeed(mounts, q) {
  const feedKey = JSON.stringify({
    lang: getLang(),
    q,
    items: (mounts || []).map((m) => [
      m.config.id,
      m.state,
      (m.queue || []).map((x) => [x.id, x.name, x.uploading, x.paused, x.errorKind]),
      (m.recentSynced || []).slice(0, 6).map((x) => [x.name, x.timestamp, x.error]),
    ]),
  });
  if (feedKey === state.lastFeedKey) return;
  state.lastFeedKey = feedKey;

  const box = el("home-feed-list");
  if (!box) return;
  box.replaceChildren();

  const attentionItems = [];
  const recentItems = [];

  for (const m of (mounts || [])) {
    if (m.state === "DEGRADED" || m.state === "FAILED" || m.state === "NEEDS_AUTH" || m.state === "BACKOFF") {
      const label = displayMountLabel(m);
      if (!q || label.toLowerCase().includes(q) || m.config.drive_letter.toLowerCase().includes(q)) {
        attentionItems.push({ kind: "drive-warn", m, cls: m.state === "NEEDS_AUTH" || m.state === "FAILED" ? "red" : "yellow" });
      }
    }
    for (const item of (m.queue || [])) {
      if (q && !item.name.toLowerCase().includes(q)) continue;
      attentionItems.push({ kind: "queue", m, item });
    }
    for (const tr of (m.recentSynced || [])) {
      if (q && !tr.name.toLowerCase().includes(q)) continue;
      if (tr.error) {
        attentionItems.push({ kind: "failed", m, tr });
      } else {
        recentItems.push({ m, tr });
      }
    }
  }

  recentItems.sort((a, b) => (b.tr.timestamp || 0) - (a.tr.timestamp || 0));
  const topRecent = recentItems.slice(0, 6);

  if (attentionItems.length === 0 && topRecent.length === 0) {
    const empty = document.createElement("p");
    empty.className = "muted";
    empty.textContent = t("feed.empty");
    box.append(empty);
    return;
  }

  if (attentionItems.length > 0) {
    const h = document.createElement("div");
    h.className = "feed-subhead";
    h.textContent = t("feed.sectionAttention");
    box.append(h);

    for (const entry of attentionItems.slice(0, 6)) {
      const row = document.createElement("div");
      row.className = "feed-item";
      const ico = document.createElement("span");
      const meta = document.createElement("div");
      meta.className = "feed-meta";
      const title = document.createElement("strong");
      const sub = document.createElement("small");

      if (entry.kind === "drive-warn") {
        ico.className = `feed-ico ${entry.cls}`;
        ico.textContent = "!";
        title.textContent = t("feed.driveWarning", { letter: entry.m.config.drive_letter, label: displayMountLabel(entry.m) });
        sub.textContent = badgeForMountState(entry.m).text;
        meta.append(title, sub);
        row.append(ico, meta);
        if (entry.m.state === "NEEDS_AUTH") {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "btn small primary";
          const ep = (entry.m.config.provider || "").toLowerCase();
          btn.textContent = t(ep === "mega" ? "home.noticeAuthMegaBtn" : (ep === "gdrive" ? "home.noticeAuthGDriveBtn" : "home.noticeAuthBtn"));
          btn.onclick = () => reauthMount(entry.m);
          row.append(btn);
        }
      } else if (entry.kind === "queue") {
        const it = entry.item;
        ico.className = `feed-ico ${it.paused ? "yellow" : "blue"}`;
        ico.textContent = it.paused ? "!" : "↑";
        title.textContent = baseFileName(it.name) || it.name;
        const stText = it.paused ? t("feed.statusPaused") : (it.uploading ? t("feed.statusUploading") : t("feed.statusQueued"));
        sub.textContent = `${entry.m.config.drive_letter} · ${formatBytes(it.size)} · ${stText}`;
        meta.append(title, sub);
        row.append(ico, meta);
        if (it.paused) {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "btn small";
          btn.textContent = t("feed.retryBtn");
          btn.onclick = async () => {
            try {
              await apiFetch(`/api/queue/${encodeURIComponent(entry.m.config.id)}/retry`, {
                method: "POST",
                body: JSON.stringify({ itemId: it.id, processSeq: entry.m.processSeq, force: it.errorKind === "locked" || it.errorKind === "permanent" }),
              });
              toast(t("activity.retriedToast"));
              await refreshState();
            } catch (e) { toast(e.message); }
          };
          row.append(btn);
        }
      } else {
        ico.className = "feed-ico red";
        ico.textContent = "✕";
        title.textContent = baseFileName(entry.tr.name) || entry.tr.name;
        sub.textContent = `${entry.m.config.drive_letter} · ${t("feed.statusFailed")}`;
        meta.append(title, sub);
        row.append(ico, meta);
      }
      box.append(row);
    }
  }

  if (topRecent.length > 0) {
    const h = document.createElement("div");
    h.className = "feed-subhead";
    h.textContent = t("feed.sectionRecent");
    box.append(h);

    for (const { m, tr } of topRecent) {
      const row = document.createElement("div");
      row.className = "feed-item";
      const ico = document.createElement("span");
      ico.className = "feed-ico green";
      ico.textContent = "✓";
      const meta = document.createElement("div");
      meta.className = "feed-meta";
      const title = document.createElement("strong");
      title.textContent = baseFileName(tr.name) || tr.name;
      title.title = tr.name;
      const sub = document.createElement("small");
      const when = formatRelativeTime(tr.timestamp);
      const sz = tr.size > 0 ? `${formatBytes(tr.size)} · ` : "";
      sub.textContent = `${m.config.drive_letter} · ${sz}${t("feed.statusSynced")}${when ? ` · ${when}` : ""}`;
      meta.append(title, sub);
      row.append(ico, meta);
      box.append(row);
    }
  }
}

function renderCloudExplorer(force = false) {
  const accounts = (state.latest && state.latest.accounts) || [];
  const gdriveAccounts = (state.latest && state.latest.gdriveAccounts) || [];
  const mounts = (state.latest && state.latest.mounts) || [];
  const megaMounts = mounts.filter((m) => (m.config.provider || "").toLowerCase() === "mega");
  const q = (state.searchQuery || "").trim().toLowerCase();
  const activeAccId = state.selectedAccountId || (accounts[0] && accounts[0].id) || "";
  const activeTarget = state.selectedPopoverTarget || (activeAccId ? "ms:" + activeAccId : (gdriveAccounts[0] ? "gd:" + gdriveAccounts[0].id : (megaMounts[0] ? "mega:" + megaMounts[0].config.id : "")));
  const disc = activeAccId ? state.discoveryByAccount[activeAccId] : null;

  const cloudKey = JSON.stringify({
    lang: getLang(),
    activeAccId,
    activeTarget,
    q,
    acc: accounts.map((a) => [a.id, a.displayName, a.email, a.status, a.mountIds]),
    gdAcc: gdriveAccounts.map((a) => [a.id, a.displayName, a.email, a.status, a.mountIds, a.mountWarning]),
    gdDiscKeys: Object.keys(state.gdriveDiscoveryByAccount).sort().map((k) => [k, ((state.gdriveDiscoveryByAccount[k] || {}).sharedDrives || []).length]),
    mounts: mounts.map((m) => [m.config.id, m.config.drive_letter, m.config.label, m.config.provider || "", m.state, m.quota ? m.quota.used : -1]),
    discLoaded: Boolean(disc),
    myCount: disc && disc.myDrives ? disc.myDrives.length : 0,
    siteCount: disc && disc.sites ? disc.sites.length : 0,
    resolved: disc && disc.resolvedSite ? disc.resolvedSite.id : "",
    siteDrivesKeys: Object.keys(state.siteDrives).sort().map((k) => [k, (state.siteDrives[k] || []).length]),
    loadingKeys: Object.keys(state.loadingSites).filter((k) => state.loadingSites[k]).sort(),
    errKeys: Object.entries(state.siteDriveErrors).sort(),
    showHiddenSP: state.showHiddenSharePoint,
    hiddenSPKeys: Object.keys(state.hiddenSharePoint || {}).sort(),
  });
  if (!force && cloudKey === state.lastCloudKey) {
    return;
  }
  state.lastCloudKey = cloudKey;

  const sel = el("cloud-account-select");
  sel.replaceChildren();
  for (const acc of accounts) {
    const opt = document.createElement("option");
    opt.value = "ms:" + acc.id;
    opt.textContent = `${acc.displayName || acc.email}${acc.email ? ` (${acc.email})` : ""}`;
    sel.append(opt);
  }
  for (const ga of gdriveAccounts) {
    const opt = document.createElement("option");
    opt.value = "gd:" + ga.id;
    opt.textContent = `[Google Drive] ${ga.displayName || ga.email}${ga.email ? ` (${ga.email})` : ""}`;
    sel.append(opt);
  }
  for (const m of megaMounts) {
    const opt = document.createElement("option");
    opt.value = "mega:" + m.config.id;
    opt.textContent = `[MEGA.nz] ${displayMountLabel(m)} (${m.config.account_email || m.config.drive_letter})`;
    sel.append(opt);
  }
  if (activeTarget) sel.value = activeTarget;

  const hasAny = accounts.length > 0 || gdriveAccounts.length > 0 || megaMounts.length > 0;
  const isMegaSelected = activeTarget.startsWith("mega:") && megaMounts.length > 0;
  const isGDriveSelected = activeTarget.startsWith("gd:") && gdriveAccounts.length > 0;
  el("cloud-account-select").classList.toggle("hidden", !hasAny);
  el("cloud-empty-state").classList.toggle("hidden", hasAny);
  el("cloud-explorer").classList.toggle("hidden", !hasAny || isMegaSelected || isGDriveSelected || accounts.length === 0);
  renderGDriveCloudSection(gdriveAccounts, q, isGDriveSelected ? activeTarget.slice(3) : "", isGDriveSelected);
  renderMegaCloudSection(mounts, q, isMegaSelected ? activeTarget.slice(5) : "", isMegaSelected);
  if (isMegaSelected || isGDriveSelected || accounts.length === 0) return;

  const acc = accounts.find((a) => "ms:" + a.id === sel.value) || accounts[0];
  if (!acc) return;

  const accDisc = state.discoveryByAccount[acc.id];
  const myList = el("cloud-mydrives-list");
  const sitesList = el("cloud-sites-list");

  if (!accDisc) {
    myList.replaceChildren();
    sitesList.replaceChildren();
    const p1 = document.createElement("p");
    p1.className = "muted";
    p1.textContent = t("cloud.loadingList");
    myList.append(p1);
    if (!renderCloudExplorer._loading[acc.id]) {
      renderCloudExplorer._loading[acc.id] = true;
      loadAccountDiscovery(acc.id).finally(() => {
        renderCloudExplorer._loading[acc.id] = false;
      });
    }
    return;
  }

  myList.replaceChildren();
  const myDrives = accDisc.myDrives || [];
  if (myDrives.length === 0) {
    const p = document.createElement("p");
    p.className = "muted";
    p.textContent = t("cloud.noDrives");
    myList.append(p);
  } else {
    for (const d of myDrives) {
      myList.append(buildDriveCatalogRow(acc, d, "OneDrive"));
    }
  }

  sitesList.replaceChildren();
  if (accDisc.resolvedSite) {
    sitesList.append(buildSiteCard(acc, accDisc.resolvedSite, accDisc.resolvedDrives || []));
  }
  const allSites = (accDisc.sites || []).filter((s) => !q || (s.displayName || s.name || "").toLowerCase().includes(q));
  const hiddenSitesCount = allSites.filter((s) => isSharePointHidden(`site:${s.id}`)).length;
  const visibleSites = allSites.filter((s) => q || state.showHiddenSharePoint || !isSharePointHidden(`site:${s.id}`));

  if (visibleSites.length === 0 && !accDisc.resolvedSite) {
    const p = document.createElement("p");
    p.className = "muted";
    p.textContent = hiddenSitesCount > 0 ? t("cloud.spAllHidden", { count: hiddenSitesCount }) : t("cloud.spEmpty");
    sitesList.append(p);
  } else {
    for (const s of visibleSites) {
      sitesList.append(buildSiteCard(acc, s, state.siteDrives[`${acc.id}|${s.id}`] || null));
    }
  }

  if (!q && hiddenSitesCount > 0) {
    const hBar = document.createElement("div");
    hBar.className = "hidden-drives-bar";
    const hBtn = document.createElement("button");
    hBtn.type = "button";
    hBtn.className = "link-btn";
    hBtn.textContent = state.showHiddenSharePoint
      ? t("cloud.spHiddenToggleHide", { count: hiddenSitesCount })
      : t("cloud.spHiddenToggleShow", { count: hiddenSitesCount });
    hBtn.onclick = () => {
      state.showHiddenSharePoint = !state.showHiddenSharePoint;
      renderCloudExplorer(true);
    };
    hBar.append(hBtn);
    sitesList.append(hBar);
  }
}
renderCloudExplorer._loading = {};

function remoteSectionName(remoteStr) {
  const s = String(remoteStr || "").trim();
  const idx = s.indexOf(":");
  return idx >= 0 ? s.slice(0, idx).trim() : s;
}

async function loadMegaFolders(remSection, force = false, silent = !force) {
  if (!remSection) return [];
  if (!force && state.megaFoldersByRemote[remSection]) {
    return state.megaFoldersByRemote[remSection];
  }
  state.loadingMegaFolders[remSection] = true;
  renderCloudExplorer(true);
  try {
    const resp = await apiFetch(`/api/mega/folders?remote=${encodeURIComponent(remSection)}`);
    const data = await resp.json();
    state.megaFoldersByRemote[remSection] = data.folders || [];
    return state.megaFoldersByRemote[remSection];
  } catch (e) {
    if (!silent) toast(e.message);
    return [];
  } finally {
    delete state.loadingMegaFolders[remSection];
    renderCloudExplorer(true);
  }
}

async function attachMegaSubpath(remSection, subpath, triggerBtn = null) {
  const prevText = triggerBtn ? triggerBtn.textContent : "";
  if (triggerBtn) {
    triggerBtn.disabled = true;
    triggerBtn.textContent = t("mega.attachingSub");
  }
  try {
    const resp = await apiFetch("/api/mega/attach-sub", {
      method: "POST",
      body: JSON.stringify({
        remote: remSection,
        subpath: subpath || "",
      }),
    });
    const data = await resp.json();
    delete state.megaFoldersByRemote[remSection];
    await refreshState();
    const m = data.mount;
    toast(t("mega.subAttachedToast", {
      path: subpath || "/",
      letter: (m && m.config && m.config.drive_letter) || "",
    }));
    switchView("home");
  } catch (e) {
    toast(e.message);
  } finally {
    if (triggerBtn) {
      triggerBtn.disabled = false;
      triggerBtn.textContent = prevText;
    }
  }
}

function renderMegaCloudSection(mounts, q, selectedMegaId = "", forceShow = false) {
  const card = el("cloud-mega-card");
  const list = el("cloud-mega-list");
  const subPicker = el("mega-sub-picker");
  const subSel = el("mega-sub-select");
  if (!card || !list) return;
  const megaMounts = (mounts || []).filter((m) => {
    if ((m.config.provider || "").toLowerCase() !== "mega") return false;
    if (!q) return true;
    return [m.config.drive_letter, displayMountLabel(m), m.config.account_email, m.config.remote].some(
      (s) => s && s.toLowerCase().includes(q)
    );
  });
  card.classList.toggle("hidden", megaMounts.length === 0);

  const focusMount = (selectedMegaId && megaMounts.find((m) => m.config.id === selectedMegaId)) || megaMounts[0] || null;
  const remSection = focusMount ? remoteSectionName(focusMount.config.remote) : "";
  const hasRootMounted = megaMounts.some((m) => remoteSectionName(m.config.remote) === remSection && String(m.config.remote || "").trim().endsWith(":"));
  if (subPicker && subSel) {
    subPicker.classList.toggle("hidden", !remSection);
    if (remSection) {
      const cached = state.megaFoldersByRemote[remSection];
      const isLoading = Boolean(state.loadingMegaFolders[remSection]);
      if (!cached && !isLoading) {
        loadMegaFolders(remSection).catch(() => {});
      }
      const prevVal = subSel.value;
      subSel.replaceChildren();
      const rootOpt = document.createElement("option");
      rootOpt.value = "";
      rootOpt.textContent = hasRootMounted ? t("mega.subSelectPrompt") : t("mega.subRootOption");
      subSel.append(rootOpt);
      let firstUnmountedPath = "";
      if (isLoading && !cached) {
        const lOpt = document.createElement("option");
        lOpt.disabled = true;
        lOpt.textContent = t("mega.subLoadingOption");
        subSel.append(lOpt);
      } else if (cached) {
        for (const f of cached) {
          const opt = document.createElement("option");
          opt.value = f.path;
          opt.textContent = `📁 /${f.path}${f.mountedDrive ? t("mega.subMountedSuffix", { letter: f.mountedDrive }) : ""}`;
          subSel.append(opt);
          if (!firstUnmountedPath && !f.mountedDrive) {
            firstUnmountedPath = f.path;
          }
        }
      }
      if (prevVal && [...subSel.options].some((o) => o.value === prevVal)) {
        subSel.value = prevVal;
      } else if (hasRootMounted && firstUnmountedPath) {
        subSel.value = firstUnmountedPath;
      }
      const btnAttachSub = el("btn-mega-attach-sub");
      btnAttachSub.disabled = isLoading && !cached;
      el("btn-mega-sub-reload").onclick = () => loadMegaFolders(remSection, true);
      btnAttachSub.onclick = () => {
        if (hasRootMounted && !subSel.value) {
          toast(t("mega.subNeedSelectToast"));
          return;
        }
        attachMegaSubpath(remSection, subSel.value, btnAttachSub);
      };
      el("btn-mega-browse-sub").onclick = () => openMegaFolderPicker(remSection);
    }
  }

  list.replaceChildren();
  for (const m of megaMounts) {
    const row = document.createElement("div");
    row.className = "lib-row" + (selectedMegaId && m.config.id === selectedMegaId ? " selected" : "");
    if (m.state !== "STOPPED") {
      row.classList.add("clickable-drive");
      row.title = t("home.dblClickHint", { letter: m.config.drive_letter });
      row.ondblclick = (ev) => {
        if (ev.target.closest("button, a, input, select")) return;
        openDriveFolder(m.config.id);
      };
    }

    const left = document.createElement("div");
    left.className = "drive-meta";
    const strong = document.createElement("strong");
    strong.textContent = displayMountLabel(m);
    const prov = document.createElement("span");
    prov.className = "provider-badge mega";
    prov.textContent = t("cloud.megaBadge");
    strong.append(prov);
    const small = document.createElement("small");
    const qText = m.quota && m.quota.total > 0
      ? t("cloud.quotaUsed", { used: formatBytes(m.quota.used), total: formatBytes(m.quota.total) })
      : t("cloud.quotaUnknown");
    small.textContent = `${qText}${m.config.account_email || ""}`;
    left.append(strong, small);

    const right = document.createElement("div");
    right.className = "row-gap";
    const st = badgeForMountState(m);
    const pill = document.createElement("span");
    pill.className = `status-pill ${st.cls}`;
    pill.textContent = `${mountShortBadge(m)} · ${st.text}`;
    const openBtn = document.createElement("button");
    openBtn.type = "button";
    openBtn.className = "btn small";
    openBtn.textContent = t("btn.openDrive", { letter: mountShortBadge(m) });
    openBtn.disabled = m.state === "STOPPED";
    openBtn.onclick = () => openDriveFolder(m.config.id);
    const letterBtn = document.createElement("button");
    letterBtn.type = "button";
    letterBtn.className = "btn small";
    letterBtn.textContent = t("btn.changeLetter");
    letterBtn.onclick = () => openLetterModal(m);
    if (isLinuxHost()) letterBtn.classList.add("hidden");
    const removeBtn = document.createElement("button");
    removeBtn.type = "button";
    removeBtn.className = "btn small danger";
    removeBtn.textContent = t("btn.removeMount");
    removeBtn.onclick = () => removeMountWithConfirm(m);
    if (m.state === "NEEDS_AUTH" || m.state === "FAILED") {
      const reauthBtn = document.createElement("button");
      reauthBtn.type = "button";
      reauthBtn.className = "btn small primary";
      reauthBtn.textContent = t("btn.reauthMega");
      reauthBtn.onclick = () => openMegaModal(m);
      right.append(pill, reauthBtn, openBtn, letterBtn, removeBtn);
    } else {
      right.append(pill, openBtn, letterBtn, removeBtn);
    }

    row.append(left, right);
    list.append(row);
  }
}

function buildDriveCatalogRow(acc, drive, fallbackLabel) {
  const row = document.createElement("div");
  const libHidden = drive.driveType === "documentLibrary" && isSharePointHidden(`lib:${drive.id}`);
  row.className = "lib-row" + (libHidden ? " is-hidden" : "");

  const left = document.createElement("div");
  left.className = "drive-meta";
  const strong = document.createElement("strong");
  const dName = localizeDriveName(drive.name || fallbackLabel);
  strong.textContent = drive.siteName ? `${drive.siteName} — ${dName}` : dName;
  const small = document.createElement("small");
  const qText = drive.quota && drive.quota.total > 0
    ? t("cloud.quotaUsed", { used: formatBytes(drive.quota.used), total: formatBytes(drive.quota.total) })
    : "";
  small.textContent = `${qText}${drive.driveType === "documentLibrary" ? t("cloud.typeSharePoint") : t("cloud.typeOneDrive")}`;
  left.append(strong, small);

  const right = document.createElement("div");
  right.className = "row-gap";
  if (drive.mountedDrive) {
    row.classList.add("clickable-drive");
    row.title = t("home.dblClickHint", { letter: drive.mountedDrive });
    row.ondblclick = (ev) => {
      if (ev.target.closest("button, a, input, select")) return;
      openDriveFolder(drive.mountId);
    };
    const pill = document.createElement("span");
    pill.className = "status-pill green";
    pill.textContent = t("cloud.mountedAt", { letter: drive.mountedDrive });
    const openBtn = document.createElement("button");
    openBtn.type = "button";
    openBtn.className = "btn small";
    openBtn.textContent = t("btn.openDrive", { letter: drive.mountedDrive });
    openBtn.onclick = () => openDriveFolder(drive.mountId);
    const letterBtn = document.createElement("button");
    letterBtn.type = "button";
    letterBtn.className = "btn small";
    letterBtn.textContent = t("btn.changeLetter");
    letterBtn.onclick = () => {
      const m = ((state.latest && state.latest.mounts) || []).find((x) => x.config.id === drive.mountId);
      if (m) openLetterModal(m);
    };
    right.append(pill, openBtn, letterBtn);
  } else {
    const attachBtn = document.createElement("button");
    attachBtn.type = "button";
    attachBtn.className = "btn small primary";
    attachBtn.textContent = t("cloud.attachBtn");
    attachBtn.onclick = () => autoAttachDrive(acc, drive, "", "", attachBtn, false);
    right.append(attachBtn);
  }

  const folderBtn = document.createElement("button");
  folderBtn.type = "button";
  folderBtn.className = "btn small";
  folderBtn.textContent = t("cloud.pickFolder");
  folderBtn.onclick = () => openFolderPicker(acc, drive);
  right.append(folderBtn);

  if (drive.driveType === "documentLibrary" && !drive.mountedDrive) {
    const hideLibBtn = document.createElement("button");
    hideLibBtn.type = "button";
    hideLibBtn.className = "btn small";
    hideLibBtn.textContent = libHidden ? t("cloud.unhideItem") : t("cloud.hideItem");
    hideLibBtn.title = libHidden ? t("cloud.unhideItemTitle") : t("cloud.hideItemTitle");
    hideLibBtn.onclick = () => toggleSharePointHidden(`lib:${drive.id}`, dName);
    right.append(hideLibBtn);
  }

  row.append(left, right);
  return row;
}

function buildSiteCard(acc, site, preloadedDrives) {
  const card = document.createElement("div");
  const siteHidden = isSharePointHidden(`site:${site.id}`);
  card.className = "site-card" + (siteHidden ? " is-hidden" : "");

  const top = document.createElement("div");
  top.className = "row-between wrap";
  const info = document.createElement("div");
  info.className = "drive-meta";
  const title = document.createElement("strong");
  const siteTitle = site.displayName || site.name || "";
  title.textContent = `${site.followed ? "★ " : ""}${siteTitle}`;
  const urlSub = document.createElement("small");
  urlSub.textContent = site.webUrl || site.description || "";
  info.append(title, urlSub);

  const key = `${acc.id}|${site.id}`;
  const isLoading = Boolean(state.loadingSites[key]);
  const loadErr = state.siteDriveErrors[key] || "";

  const btnGroup = document.createElement("div");
  btnGroup.className = "row-gap";

  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "btn small";
  btn.disabled = isLoading;
  btn.textContent = isLoading ? t("cloud.loading") : (preloadedDrives ? t("cloud.collapseLibs") : t("cloud.viewLibs"));

  const hideBtn = document.createElement("button");
  hideBtn.type = "button";
  hideBtn.className = "btn small";
  hideBtn.textContent = siteHidden ? t("cloud.unhideItem") : t("cloud.hideItem");
  hideBtn.title = siteHidden ? t("cloud.unhideItemTitle") : t("cloud.hideItemTitle");
  hideBtn.onclick = () => toggleSharePointHidden(`site:${site.id}`, siteTitle);

  btnGroup.append(btn, hideBtn);
  top.append(info, btnGroup);
  card.append(top);

  if (loadErr) {
    const errP = document.createElement("p");
    errP.className = "muted";
    errP.textContent = t("cloud.libErr", { err: loadErr });
    card.append(errP);
  }

  const libsBox = document.createElement("div");
  libsBox.className = "stack";
  if (preloadedDrives) {
    const hiddenLibCount = preloadedDrives.filter((d) => isSharePointHidden(`lib:${d.id}`)).length;
    const visibleLibs = preloadedDrives.filter((d) => state.showHiddenSharePoint || !isSharePointHidden(`lib:${d.id}`));
    if (visibleLibs.length === 0 && hiddenLibCount === 0) {
      const p = document.createElement("p");
      p.className = "muted";
      p.textContent = t("cloud.noLibs");
      libsBox.append(p);
    } else if (visibleLibs.length === 0) {
      const p = document.createElement("p");
      p.className = "muted";
      p.textContent = t("cloud.spAllHidden", { count: hiddenLibCount });
      libsBox.append(p);
    } else {
      for (const d of visibleLibs) {
        libsBox.append(buildDriveCatalogRow(acc, d, site.displayName));
      }
    }
    if (hiddenLibCount > 0) {
      const lBar = document.createElement("div");
      lBar.className = "hidden-drives-bar";
      const lBtn = document.createElement("button");
      lBtn.type = "button";
      lBtn.className = "link-btn";
      lBtn.textContent = state.showHiddenSharePoint
        ? t("cloud.spHiddenToggleHide", { count: hiddenLibCount })
        : t("cloud.spHiddenToggleShow", { count: hiddenLibCount });
      lBtn.onclick = () => {
        state.showHiddenSharePoint = !state.showHiddenSharePoint;
        renderCloudExplorer(true);
      };
      lBar.append(lBtn);
      libsBox.append(lBar);
    }
    card.append(libsBox);
  }

  btn.onclick = async () => {
    if (state.siteDrives[key]) {
      delete state.siteDrives[key];
      delete state.siteDriveErrors[key];
      renderCloudExplorer(true);
      return;
    }
    state.loadingSites[key] = true;
    delete state.siteDriveErrors[key];
    renderCloudExplorer(true);
    try {
      const resp = await apiFetch(`/api/accounts/${encodeURIComponent(acc.id)}/sites/${encodeURIComponent(site.id)}/drives?siteName=${encodeURIComponent(site.displayName || site.name)}`);
      const data = await resp.json();
      state.siteDrives[key] = data.drives || [];
    } catch (e) {
      state.siteDriveErrors[key] = e.message;
      toast(e.message);
    } finally {
      delete state.loadingSites[key];
      renderCloudExplorer(true);
    }
  };
  return card;
}

function renderQueue() {
  const mounts = (state.latest && state.latest.mounts) || [];
  const qSearch = state.searchQuery.trim().toLowerCase();
  const queueKey = JSON.stringify({
    lang: getLang(),
    qSearch,
    q: mounts.map((m) => [m.config.id, m.processSeq, (m.queue || []).map((x) => [x.id, x.paused, x.uploading, x.tries, x.errorKind])]),
  });
  if (queueKey === state.lastQueueKey) return;
  state.lastQueueKey = queueKey;

  const list = el("queue-list");
  list.replaceChildren();
  let count = 0;

  for (const m of mounts) {
    for (const q of (m.queue || [])) {
      if (qSearch && !q.name.toLowerCase().includes(qSearch)) continue;
      count++;
      const card = document.createElement("div");
      card.className = "card stack";

      const top = document.createElement("div");
      top.className = "row-between";
      const name = document.createElement("strong");
      name.textContent = `[${m.config.drive_letter}] ${q.name}`;
      const retryBtn = document.createElement("button");
      retryBtn.type = "button";
      retryBtn.className = "btn small primary";
      retryBtn.textContent = t("activity.retryOne");
      retryBtn.disabled = Boolean(q.uploading);
      retryBtn.onclick = async () => {
        try {
          await apiFetch(`/api/queue/${encodeURIComponent(m.config.id)}/retry`, {
            method: "POST",
            body: JSON.stringify({ itemId: q.id, processSeq: m.processSeq, force: q.errorKind === "locked" || q.errorKind === "permanent" }),
          });
          toast(t("activity.retriedToast"));
          await refreshState();
        } catch (e) { toast(e.message); }
      };
      top.append(name, retryBtn);

      const meta = document.createElement("p");
      meta.className = "muted";
      const badge = q.paused ? t("activity.badgePaused") : (q.uploading ? t("activity.badgeUploading") : t("activity.badgeQueued"));
      meta.textContent = t("activity.itemMeta", {
        badge,
        size: formatBytes(q.size),
        tries: q.tries,
        reason: explainErrorKind(q.errorKind),
      });
      card.append(top, meta);
      if (q.lastError) {
        const det = document.createElement("details");
        det.className = "details-box";
        const sum = document.createElement("summary");
        sum.textContent = t("activity.techDetails");
        const pre = document.createElement("pre");
        pre.className = "codebox muted";
        pre.style.marginTop = "8px";
        pre.textContent = q.lastError;
        det.append(sum, pre);
        card.append(det);
      }
      list.append(card);
    }
  }

  if (count === 0) {
    const empty = document.createElement("div");
    empty.className = "card muted";
    empty.textContent = t("activity.empty");
    list.append(empty);
  }
}

function renderTrashCloudLinks() {
  const box = el("trash-cloud-list");
  box.replaceChildren();
  const mounts = (state.latest && state.latest.mounts) || [];
  for (const m of mounts) {
    const row = document.createElement("div");
    row.className = "drive-row";
    const head = document.createElement("div");
    head.className = "drive-row-head";
    const lbl = document.createElement("strong");
    lbl.textContent = `[${m.config.drive_letter}] ${displayMountLabel(m)}`;
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "btn small";
    btn.textContent = t("trash.openCloudWeb");
    btn.onclick = async () => {
      try {
        await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/open-web`, { method: "POST", body: "{}" });
      } catch (e) { toast(e.message); }
    };
    head.append(lbl, btn);
    row.append(head);
    box.append(row);
  }
}

async function openDriveFolder(mountId) {
  const now = Date.now();
  if (state.lastOpenId === mountId && now - state.lastOpenAt < 700) {
    return;
  }
  state.lastOpenId = mountId;
  state.lastOpenAt = now;
  try {
    await apiFetch(`/api/mounts/${encodeURIComponent(mountId)}/open`, { method: "POST", body: "{}" });
    el("drive-dropdown").classList.add("hidden");
  } catch (e) { toast(e.message); }
}

async function toggleMount(m) {
  try {
    const enable = m.state === "STOPPED";
    await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/toggle`, {
      method: "POST",
      body: JSON.stringify({ enabled: enable, force: false }),
    });
    await refreshState();
  } catch (e) { toast(e.message); }
}

async function moveMountOrder(m, direction) {
  try {
    await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/move`, {
      method: "POST",
      body: JSON.stringify({ direction, skipHidden: !state.showHidden }),
    });
    await refreshState();
  } catch (e) { toast(e.message); }
}

async function toggleMountHidden(m) {
  try {
    const nextHidden = !m.config.hidden;
    await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/visibility`, {
      method: "POST",
      body: JSON.stringify({ hidden: nextHidden }),
    });
    toast(nextHidden
      ? t("msg.mountHidden", { letter: m.config.drive_letter })
      : t("msg.mountShown", { letter: m.config.drive_letter }));
    await refreshState();
  } catch (e) { toast(e.message); }
}

async function removeMountWithConfirm(m) {
  if (!confirm(t("msg.confirmRemove", { letter: m.config.drive_letter, label: displayMountLabel(m) }))) {
    return;
  }
  try {
    await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/remove`, {
      method: "POST",
      body: JSON.stringify({ force: false, deleteRemote: true, clearCache: true }),
    });
    toast(t("msg.removedDrive", { letter: m.config.drive_letter }));
    state.discoveryByAccount = {};
    state.siteDrives = {};
    await refreshState();
  } catch (e) {
    if (confirm(t("msg.confirmForceRemove", { err: e.message }))) {
      await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/remove`, {
        method: "POST",
        body: JSON.stringify({ force: true, deleteRemote: true, clearCache: true }),
      });
      toast(t("msg.removedDrive", { letter: m.config.drive_letter }));
      state.discoveryByAccount = {};
      await refreshState();
    }
  }
}

function reauthButtonLabel(mount) {
  const provider = ((mount && mount.config && mount.config.provider) || "").toLowerCase();
  if (provider === "mega") return t("btn.reauthMega");
  if (provider === "gdrive") return t("gdrive.reauthBtn");
  return t("btn.reauthDrive");
}

function reauthMount(mount) {
  if (!mount || !mount.config) return;
  const provider = (mount.config.provider || "").toLowerCase();
  if (provider === "mega") {
    openMegaModal(mount);
  } else if (provider === "gdrive") {
    openGDriveModal(mount.config.account_id || "", true);
  } else {
    startBrowserOAuth("", mount.config.remote);
  }
}

async function startBrowserOAuth(accountId = "", remote = "") {
  try {
    const resp = await apiFetch("/api/oauth/login/start", {
      method: "POST",
      body: JSON.stringify({
        mode: "default",
        accountId,
        remote,
      }),
    });
    const ch = await resp.json();
    if (!ch.browserOpened && ch.authorizeUrl) {
      window.open(ch.authorizeUrl, "_blank", "noopener,noreferrer");
    }
    toast(t("oauth.openedToast"));
    await refreshState();
  } catch (e) {
    toast(e.message);
  }
}

async function loadAccountDiscovery(accountId, query = "", siteUrl = "") {
  const params = new URLSearchParams();
  if (query) params.set("q", query);
  if (siteUrl) params.set("siteUrl", siteUrl);
  const qs = params.toString();
  const resp = await apiFetch(`/api/accounts/${encodeURIComponent(accountId)}/discover${qs ? "?" + qs : ""}`);
  const data = await resp.json();
  state.discoveryByAccount[accountId] = data;
  renderCloudExplorer(true);
  return data;
}

function fillDriveLetterSelect(sel, freeList, currentLetter = "", excludeMountId = "", includeAuto = false) {
  if (!sel) return;
  const mounts = (state.latest && state.latest.mounts) || [];
  const mountByLetter = {};
  for (const m of mounts) {
    if (excludeMountId && m.config.id === excludeMountId) continue;
    const dl = (m.config.drive_letter || "").toUpperCase();
    if (dl) mountByLetter[dl] = displayMountLabel(m);
  }
  const freeSet = new Set((freeList || []).map((x) => x.toUpperCase()));
  const curNorm = (currentLetter || "").toUpperCase();
  const prev = sel.value;

  sel.replaceChildren();
  if (includeAuto) {
    const autoOpt = document.createElement("option");
    autoOpt.value = "";
    autoOpt.textContent = t("mega.autoLetter");
    sel.append(autoOpt);
  }
  let defaultPick = "";
  for (let code = "D".charCodeAt(0); code <= "Z".charCodeAt(0); code++) {
    const dl = String.fromCharCode(code) + ":";
    const opt = document.createElement("option");
    opt.value = dl;
    if (curNorm && dl === curNorm) {
      opt.textContent = t("letter.current", { dl });
      defaultPick = dl;
    } else if (mountByLetter[dl]) {
      opt.textContent = t("letter.inUseCloud", { dl, label: mountByLetter[dl] });
      opt.disabled = true;
    } else if (freeSet.has(dl)) {
      opt.textContent = t("letter.free", { dl });
      if (!defaultPick) defaultPick = dl;
    } else {
      opt.textContent = t("letter.inUseWin", { dl });
      opt.disabled = true;
    }
    sel.append(opt);
  }

  if (includeAuto && !curNorm) {
    sel.value = "";
    return;
  }
  const preferred = curNorm || (prev && freeSet.has(prev) ? prev : "") || (freeList && freeList[0]) || defaultPick;
  if (preferred) sel.value = preferred;
}

async function autoAttachDrive(acc, drive, rootFolderID, folderName, triggerBtn = null, switchToHome = true) {
  const lockKey = `${acc.id}|${drive.id}|${rootFolderID || ""}`;
  if (state.autoAttaching[lockKey]) return;
  state.autoAttaching[lockKey] = true;
  const origText = triggerBtn ? triggerBtn.textContent : "";
  if (triggerBtn) {
    triggerBtn.disabled = true;
    triggerBtn.textContent = t("cloud.attaching");
  }
  const dName = localizeDriveName(drive.name || "Cloud Drive");
  const label = folderName || (drive.siteName ? `${drive.siteName} - ${dName}` : dName);
  try {
    const resp = await apiFetch("/api/mounts/attach", {
      method: "POST",
      body: JSON.stringify({
        accountId: acc.id,
        label,
        driveLetter: "",
        driveId: drive.id,
        driveType: drive.driveType,
        rootFolderId: rootFolderID || "",
        webUrl: drive.webUrl || "",
        enabled: true,
      }),
    });
    const out = await resp.json();
    delete state.discoveryByAccount[acc.id];
    state.siteDrives = {};
    state.lastHomeKey = "";
    state.lastCloudKey = "";
    await refreshState();
    if (switchToHome) switchView("home");
    toast(t("msg.autoAttached", { letter: out.mount.config.drive_letter, label }));
  } catch (e) {
    toast(e.message);
  } finally {
    delete state.autoAttaching[lockKey];
    if (triggerBtn) {
      triggerBtn.disabled = false;
      triggerBtn.textContent = origText;
    }
  }
}

async function openAttachModal(acc, drive, rootFolderID, folderName) {
  await autoAttachDrive(acc, drive, rootFolderID, folderName, null, true);
}

async function openLetterModal(m) {
  state.letterContext = m;
  el("letter-modal-desc").textContent = t("letterModal.desc", {
    label: displayMountLabel(m),
    letter: m.config.drive_letter,
  });
  const sel = el("letter-select");
  const cachedLetters = (state.latest && state.latest.availableDrives) || [];
  fillDriveLetterSelect(sel, cachedLetters, m.config.drive_letter, m.config.id);
  el("letter-modal").classList.remove("hidden");

  try {
    const resp = await apiFetch("/api/drives/available");
    const data = await resp.json();
    fillDriveLetterSelect(sel, data.drives || [], m.config.drive_letter, m.config.id);
  } catch (e) {
    toast(e.message);
  }
}

function openRenameModal(m) {
  state.renameContext = m;
  el("rename-modal-desc").textContent = t("renameModal.desc", {
    letter: m.config.drive_letter,
    label: displayMountLabel(m),
  });
  const inp = el("rename-input");
  inp.value = displayMountLabel(m);
  el("rename-modal").classList.remove("hidden");
  setTimeout(() => {
    inp.focus();
    inp.select();
  }, 20);
}

async function openFolderPicker(acc, drive) {
  state.folderCtx = { kind: "onedrive", acc, drive, stack: [{ id: "", name: localizeDriveName(drive.name) || t("folderModal.root") }] };
  el("folder-modal").classList.remove("hidden");
  await refreshFolderPicker();
}

async function openMegaFolderPicker(remSection) {
  state.folderCtx = { kind: "mega", remote: remSection, stack: [{ id: "", name: t("mega.subRootOption") }] };
  el("folder-modal").classList.remove("hidden");
  await refreshFolderPicker();
}

async function refreshFolderPicker() {
  const ctx = state.folderCtx;
  if (!ctx) return;
  const cur = ctx.stack[ctx.stack.length - 1];

  const bc = el("folder-breadcrumb");
  bc.replaceChildren();
  ctx.stack.forEach((step, idx) => {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn small";
    b.textContent = idx === 0 ? `⌂ ${step.name}` : step.name;
    b.onclick = async () => {
      ctx.stack = ctx.stack.slice(0, idx + 1);
      await refreshFolderPicker();
    };
    bc.append(b);
  });

  const list = el("folder-list");
  list.replaceChildren();
  const loading = document.createElement("p");
  loading.className = "muted";
  loading.textContent = t("folderModal.reading");
  list.append(loading);

  try {
    const endpoint = ctx.kind === "mega"
      ? `/api/mega/folders?remote=${encodeURIComponent(ctx.remote)}&path=${encodeURIComponent(cur.id)}`
      : `/api/accounts/${encodeURIComponent(ctx.acc.id)}/drives/${encodeURIComponent(ctx.drive.id)}/folders?parentId=${encodeURIComponent(cur.id)}`;
    const resp = await apiFetch(endpoint);
    const data = await resp.json();
    list.replaceChildren();
    const folders = data.folders || [];
    if (folders.length === 0) {
      const p = document.createElement("p");
      p.className = "muted";
      p.textContent = t("folderModal.empty");
      list.append(p);
      return;
    }
    for (const f of folders) {
      const row = document.createElement("div");
      row.className = "folder-row";
      const left = document.createElement("button");
      left.type = "button";
      left.className = "link-btn";
      left.textContent = ctx.kind === "mega"
        ? `📁 ${f.name}${f.mountedDrive ? t("mega.subMountedSuffix", { letter: f.mountedDrive }) : ""}`
        : `📁 ${f.name} (${f.childCount})`;
      left.onclick = async () => {
        ctx.stack.push({ id: ctx.kind === "mega" ? f.path : f.id, name: f.name });
        await refreshFolderPicker();
      };
      const mountBtn = document.createElement("button");
      mountBtn.type = "button";
      mountBtn.className = "btn small primary";
      mountBtn.textContent = t("folderModal.mountThis");
      mountBtn.onclick = () => {
        el("folder-modal").classList.add("hidden");
        if (ctx.kind === "mega") {
          attachMegaSubpath(ctx.remote, f.path);
        } else {
          autoAttachDrive(ctx.acc, ctx.drive, f.id, f.name, null, true);
        }
      };
      row.append(left, mountBtn);
      list.append(row);
    }
  } catch (e) {
    list.replaceChildren();
    toast(e.message);
  }
}

function syncAdvancedSelectors() {
  const mounts = (state.latest && state.latest.mounts) || [];
  for (const selId of ["cfg-mount", "log-mount"]) {
    const sel = el(selId);
    if (!sel) continue;
    const prev = sel.value;
    sel.replaceChildren();
    for (const m of mounts) {
      const opt = document.createElement("option");
      opt.value = m.config.id;
      opt.textContent = `${m.config.drive_letter} — ${displayMountLabel(m)}`;
      sel.append(opt);
    }
    if (prev && mounts.some((m) => m.config.id === prev)) sel.value = prev;
  }
}

async function loadConfigForm() {
  const resp = await apiFetch("/api/config");
  const data = await resp.json();
  state.cfg = data.config;
  state.supportedFlags = data.supportedFlags || {};
  fillMountForm();
}

function fillMountForm() {
  el("cfg-lang").value = getLang();
  const notifyEl = el("cfg-tray-notify");
  if (notifyEl && state.cfg && state.cfg.manager) {
    notifyEl.value = state.cfg.manager.tray_notifications || "critical";
  }
  if (!state.cfg || !state.cfg.mounts.length) return;
  const id = el("cfg-mount").value || state.cfg.mounts[0].id;
  const mc = state.cfg.mounts.find((x) => x.id === id);
  if (!mc) return;

  el("cfg-label").value = mc.label || "";
  const cachedLetters = (state.latest && state.latest.availableDrives) || [];
  fillDriveLetterSelect(el("cfg-drive-letter"), cachedLetters, mc.drive_letter, mc.id);

  const sizeSel = el("cfg-cache-size");
  Array.from(sizeSel.options).forEach((o) => {
    if (o.dataset.customOption === "1") o.remove();
  });
  const curSize = mc.cache_max_size || "20G";
  if (!Array.from(sizeSel.options).some((o) => o.value === curSize)) {
    const customOpt = document.createElement("option");
    customOpt.value = curSize;
    customOpt.dataset.customOption = "1";
    customOpt.textContent = t("settings.cacheCustom", { size: curSize });
    sizeSel.append(customOpt);
  }
  sizeSel.value = curSize;
  el("cfg-enabled").checked = Boolean(mc.enabled);
  el("cfg-recycle").checked = Boolean(mc.recycle_bin);
  el("cfg-recycle").disabled = !state.supportedFlags["--vfs-recycle-bin"];
  const letterRow = el("cfg-drive-letter").closest("label");
  if (letterRow) letterRow.classList.toggle("hidden", isLinuxHost());
}

function readMountFormIntoConfig() {
  const copy = structuredClone(state.cfg);
  const notifyEl = el("cfg-tray-notify");
  if (notifyEl) {
    copy.manager = {
      ...(copy.manager || {}),
      tray_notifications: notifyEl.value || "critical",
    };
  }
  const id = el("cfg-mount").value;
  const mc = copy.mounts.find((x) => x.id === id);
  if (!mc) return copy;
  const lbl = el("cfg-label").value.trim();
  if (lbl) mc.label = lbl;
  mc.cache_max_size = el("cfg-cache-size").value;
  mc.enabled = el("cfg-enabled").checked;
  mc.recycle_bin = el("cfg-recycle").checked;
  mc.hard_delete = false;
  return copy;
}

function switchView(name) {
  document.querySelectorAll(".nav-item").forEach((b) => b.classList.toggle("active", b.dataset.view === name));
  document.querySelectorAll(".view").forEach((v) => v.classList.toggle("active", v.id === `view-${name}`));
  if (name === "cloud" && state.selectedAccountId && !state.discoveryByAccount[state.selectedAccountId]) {
    loadAccountDiscovery(state.selectedAccountId).catch((e) => toast(e.message));
  }
}

async function claimPairingOnce() {
  const resp = await fetch("/api/session/claim", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ pairingId: state.pairingId }),
  });
  if (!resp.ok) {
    return { ok: false, status: resp.status, text: await resp.text() };
  }
  const data = await resp.json();
  state.sessionToken = data.sessionToken;
  state.csrfToken = data.csrfToken;
  saveSessionLocal();
  if (disconnectPanelTimer) {
    clearTimeout(disconnectPanelTimer);
    disconnectPanelTimer = null;
  }
  if (state.pairTimer) {
    clearInterval(state.pairTimer);
    state.pairTimer = null;
  }
  el("pairing-panel").classList.add("hidden");
  el("app-shell").classList.remove("hidden");
  connectSSE();
  await refreshState();
  return { ok: true };
}

let pairingPromise = null;

async function beginAutoPairing() {
  if (pairingPromise) return pairingPromise;
  pairingPromise = (async () => {
    try {
      if (state.pairTimer) {
        clearInterval(state.pairTimer);
        state.pairTimer = null;
      }
      el("pair-heading").textContent = t("pair.opening");
      el("pair-status").textContent = t("pair.connectingBg");
      el("pair-retry-row").classList.add("hidden");

      const resp = await fetch("/api/session/start", { method: "POST" });
      if (!resp.ok) {
        el("pair-retry-row").classList.remove("hidden");
        throw new Error(await resp.text());
      }
      const data = await resp.json();
      if (state.bootId && data.bootId && data.bootId !== state.bootId) {
        window.location.reload();
        return;
      }
      if (data.bootId) state.bootId = data.bootId;
      state.pairingId = data.pairingId;
      el("pair-code").textContent = data.code;

      const immediate = await claimPairingOnce();
      if (immediate.ok) return;

      el("pair-retry-row").classList.remove("hidden");
      el("btn-pair-claim").disabled = false;
      let attempts = 0;
      state.pairTimer = setInterval(async () => {
        attempts++;
        if (attempts > 30) {
          clearInterval(state.pairTimer);
          state.pairTimer = null;
          el("pair-status").textContent = t("pair.retryHint");
          return;
        }
        try {
          const r = await claimPairingOnce();
          if (!r.ok && r.status === 410) {
            clearInterval(state.pairTimer);
            state.pairTimer = null;
          }
        } catch { /* wait next poll */ }
      }, 500);
    } finally {
      pairingPromise = null;
    }
  })();
  return pairingPromise;
}

async function bootstrapAuth() {
  if (loadSessionLocal()) {
    try {
      await fetchAndApplyState({ skipDisconnect: true });
      el("pairing-panel").classList.add("hidden");
      el("app-shell").classList.remove("hidden");
      connectSSE();
      return;
    } catch {
      state.sessionToken = "";
      state.csrfToken = "";
      saveSessionLocal();
    }
  }
  await beginAutoPairing();
}

/* EVENT WIRING */
applyStaticI18n();
el("lang-select").value = getLang();
el("cfg-lang").value = getLang();
el("lang-select").onchange = (e) => switchLanguage(e.target.value);
el("cfg-lang").onchange = (e) => switchLanguage(e.target.value);

document.querySelectorAll(".nav-item").forEach((btn) => {
  btn.onclick = () => switchView(btn.dataset.view);
});

document.querySelectorAll(".subtab").forEach((btn) => {
  btn.onclick = () => {
    document.querySelectorAll(".subtab").forEach((b) => b.classList.toggle("active", b === btn));
    document.querySelectorAll(".subpanel").forEach((p) => p.classList.toggle("active", p.id === `subtab-${btn.dataset.subtab}`));
    if (btn.dataset.subtab === "mountcfg" && state.sessionToken) loadConfigForm().catch(() => {});
  };
});

el("global-search").oninput = (e) => {
  state.searchQuery = e.target.value;
  renderHome();
  renderCloudExplorer();
  renderQueue();
};

el("btn-theme").onclick = () => {
  const cur = document.documentElement.getAttribute("data-theme");
  document.documentElement.setAttribute("data-theme", cur === "dark" ? "light" : "dark");
};

el("btn-avatar").onclick = (e) => {
  e.stopPropagation();
  el("account-popover").classList.toggle("hidden");
};
el("btn-popover-close").onclick = () => el("account-popover").classList.add("hidden");
document.addEventListener("click", (e) => {
  const pop = el("account-popover");
  if (!pop.classList.contains("hidden") && !pop.contains(e.target) && e.target !== el("btn-avatar")) {
    pop.classList.add("hidden");
  }
});

el("btn-popover-add-account").onclick = () => {
  el("account-popover").classList.add("hidden");
  switchView("cloud");
  startBrowserOAuth();
};
el("btn-popover-add-mega").onclick = () => {
  el("account-popover").classList.add("hidden");
  openMegaModal();
};
el("btn-cloud-add-account").onclick = () => startBrowserOAuth();
el("btn-empty-oauth").onclick = () => startBrowserOAuth();
el("btn-feed-all").onclick = () => switchView("activity");
el("btn-open-wintrash").onclick = async () => {
  try { await apiFetch("/api/trash/open", { method: "POST", body: JSON.stringify({ target: "windows" }) }); } catch (e) { toast(e.message); }
};
el("btn-pop-manage-web").onclick = async () => {
  const { kind, acc, mega } = getActivePopoverSelection();
  const mounts = (state.latest && state.latest.mounts) || [];
  let targetId = "";
  if (kind === "mega" && mega) {
    targetId = mega.config.id;
  } else if (kind === "ms" && acc) {
    targetId = (acc.mountIds && acc.mountIds[0]) || "";
  }
  if (!targetId && mounts.length > 0) {
    targetId = mounts[0].config.id;
  }
  if (!targetId) {
    toast(t("msg.noMountedDrive"));
    return;
  }
  try { await apiFetch(`/api/mounts/${encodeURIComponent(targetId)}/open-web`, { method: "POST", body: "{}" }); } catch (e) { toast(e.message); }
};

el("btn-popover-disconnect").onclick = async () => {
  const { kind, acc, mega } = getActivePopoverSelection();
  if (kind === "mega" && mega) {
    el("account-popover").classList.add("hidden");
    await removeMountWithConfirm(mega);
    return;
  }
  if (!acc) return;
  if (!confirm(t("msg.confirmDisconnect", { acc: acc.email || acc.displayName }))) {
    return;
  }
  el("account-popover").classList.add("hidden");
  try {
    await apiFetch(`/api/accounts/${encodeURIComponent(acc.id)}/disconnect`, { method: "POST", body: JSON.stringify({ force: false }) });
    delete state.discoveryByAccount[acc.id];
    toast(t("msg.disconnected"));
    await refreshState();
  } catch (e) { toast(e.message); }
};

el("btn-refresh-all").onclick = async () => {
  try {
    await apiFetch("/api/accounts?sync=1");
    const mounts = (state.latest && state.latest.mounts) || [];
    for (const m of mounts) {
      if (m.state !== "STOPPED") {
        await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/refresh`, { method: "POST", body: JSON.stringify({ dir: "", recursive: false }) }).catch(() => {});
      }
    }
    state.discoveryByAccount = {};
    await refreshState();
    toast(t("msg.refreshedAll"));
  } catch (e) { toast(e.message); }
};

el("btn-open-drive-menu").onclick = (e) => {
  e.stopPropagation();
  const mounts = ((state.latest && state.latest.mounts) || []).filter((m) => m.state !== "STOPPED");
  if (mounts.length === 0) {
    toast(t("msg.noActiveDrive"));
    return;
  }
  if (mounts.length === 1) {
    openDriveFolder(mounts[0].config.id);
    return;
  }
  const dd = el("drive-dropdown");
  dd.replaceChildren();
  for (const m of mounts) {
    const b = document.createElement("button");
    b.type = "button";
    b.textContent = `📁 ${m.config.drive_letter}\\ — ${displayMountLabel(m)}`;
    b.onclick = () => openDriveFolder(m.config.id);
    dd.append(b);
  }
  dd.classList.toggle("hidden");
};
document.addEventListener("click", (e) => {
  const dd = el("drive-dropdown");
  if (!dd.classList.contains("hidden") && !dd.contains(e.target) && e.target !== el("btn-open-drive-menu")) {
    dd.classList.add("hidden");
  }
});

el("cloud-account-select").onchange = (e) => {
  const val = e.target.value || "";
  state.selectedPopoverTarget = val;
  if (val.startsWith("ms:")) {
    state.selectedAccountId = val.slice(3);
  }
  renderAccountChrome();
  renderCloudExplorer(true);
  if (val.startsWith("ms:")) {
    loadAccountDiscovery(state.selectedAccountId).catch((err) => toast(err.message));
  }
};
el("btn-cloud-reload").onclick = () => {
  if (!state.selectedAccountId) return;
  delete state.discoveryByAccount[state.selectedAccountId];
  state.siteDrives = {};
  loadAccountDiscovery(state.selectedAccountId, el("sp-search-input").value.trim()).catch((e) => toast(e.message));
};
el("btn-sp-search").onclick = () => {
  if (!state.selectedAccountId) return;
  loadAccountDiscovery(state.selectedAccountId, el("sp-search-input").value.trim()).catch((e) => toast(e.message));
};
el("btn-sp-resolve-url").onclick = () => {
  if (!state.selectedAccountId) return;
  const u = el("sp-url-input").value.trim();
  if (!u) return;
  loadAccountDiscovery(state.selectedAccountId, "", u).catch((e) => toast(e.message));
};

el("btn-attach-close").onclick = () => el("attach-modal").classList.add("hidden");
el("btn-attach-cancel").onclick = () => el("attach-modal").classList.add("hidden");
el("btn-attach-confirm").onclick = () => el("attach-modal").classList.add("hidden");

el("btn-letter-close").onclick = () => el("letter-modal").classList.add("hidden");
el("btn-letter-cancel").onclick = () => el("letter-modal").classList.add("hidden");
el("btn-letter-confirm").onclick = async () => {
  const m = state.letterContext;
  if (!m) return;
  const newLetter = el("letter-select").value;
  if (!newLetter || newLetter === m.config.drive_letter) {
    el("letter-modal").classList.add("hidden");
    return;
  }
  const btn = el("btn-letter-confirm");
  btn.disabled = true;
  btn.textContent = t("letterModal.applying");
  try {
    await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/change-letter`, {
      method: "POST",
      body: JSON.stringify({ driveLetter: newLetter, force: false }),
    });
    el("letter-modal").classList.add("hidden");
    await refreshState();
    toast(t("letterModal.changedToast", { letter: newLetter }));
  } catch (e) {
    if (confirm(t("letterModal.confirmForce", { err: e.message }))) {
      try {
        await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/change-letter`, {
          method: "POST",
          body: JSON.stringify({ driveLetter: newLetter, force: true }),
        });
        el("letter-modal").classList.add("hidden");
        await refreshState();
        toast(t("letterModal.changedToast", { letter: newLetter }));
      } catch (e2) { toast(e2.message); }
    }
  } finally {
    btn.disabled = false;
    btn.textContent = t("letterModal.apply");
  }
};

async function submitRenameModal() {
  const m = state.renameContext;
  if (!m) return;
  const newLabel = el("rename-input").value.trim();
  if (!newLabel) {
    toast(t("renameModal.emptyErr"));
    return;
  }
  const btn = el("btn-rename-confirm");
  btn.disabled = true;
  btn.textContent = t("renameModal.saving");
  try {
    await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/rename`, {
      method: "POST",
      body: JSON.stringify({ label: newLabel }),
    });
    el("rename-modal").classList.add("hidden");
    await refreshState();
    toast(t("renameModal.savedToast", { label: newLabel }));
  } catch (e) {
    toast(e.message);
  } finally {
    btn.disabled = false;
    btn.textContent = t("renameModal.save");
  }
}
el("btn-rename-close").onclick = () => el("rename-modal").classList.add("hidden");
el("btn-rename-cancel").onclick = () => el("rename-modal").classList.add("hidden");
el("btn-rename-confirm").onclick = submitRenameModal;
el("rename-input").onkeydown = (ev) => {
  if (ev.key === "Enter") {
    ev.preventDefault();
    submitRenameModal();
  } else if (ev.key === "Escape") {
    el("rename-modal").classList.add("hidden");
  }
};

el("btn-folder-close").onclick = () => el("folder-modal").classList.add("hidden");
el("btn-folder-cancel").onclick = () => el("folder-modal").classList.add("hidden");
el("btn-folder-mount-cur").onclick = () => {
  const ctx = state.folderCtx;
  if (!ctx) return;
  const cur = ctx.stack[ctx.stack.length - 1];
  el("folder-modal").classList.add("hidden");
  if (ctx.kind === "mega") {
    attachMegaSubpath(ctx.remote, cur.id);
  } else {
    autoAttachDrive(ctx.acc, ctx.drive, cur.id, ctx.stack.length > 1 ? cur.name : "", null, true);
  }
};

function renderUpdateUI() {
  const upd = (state.latest && state.latest.update) || state.updateStatus || null;
  if (!upd) return;
  state.updateStatus = upd;

  el("upd-cur-badge").textContent = upd.currentVersion || "v1.0.0";
  el("btn-open-settings").classList.toggle("has-update", !!upd.hasUpdate);

  const banner = el("home-update-banner");
  const showBanner = !!upd.hasUpdate && upd.status !== "applied";
  banner.classList.toggle("hidden", !showBanner);
  if (showBanner) {
    el("upd-banner-title").textContent = t("upd.availableBannerTitle", { ver: upd.latestVersion || "" });
    el("upd-banner-sub").textContent = t("upd.availableBannerSub");
    el("btn-banner-update").disabled = upd.status === "downloading" || upd.status === "verifying" || upd.status === "applying";
  }

  const progWrap = el("upd-progress-wrap");
  const progBar = el("upd-progress-bar");
  const notesEl = el("upd-notes");
  const btnApply = el("btn-upd-apply");
  const btnCheck = el("btn-upd-check");

  btnCheck.disabled = upd.status === "checking" || upd.status === "downloading" || upd.status === "verifying" || upd.status === "applying";
  btnApply.classList.toggle("hidden", !upd.hasUpdate);
  btnApply.disabled = upd.status === "downloading" || upd.status === "verifying" || upd.status === "applying" || upd.status === "applied";

  const showProg = upd.status === "downloading" || upd.status === "verifying" || upd.status === "applying";
  progWrap.classList.toggle("hidden", !showProg);
  if (showProg) {
    progBar.style.width = `${Math.max(4, Math.min(100, upd.progress || 0))}%`;
  }

  if (upd.notes && upd.hasUpdate) {
    notesEl.textContent = upd.notes;
    notesEl.classList.remove("hidden");
  } else {
    notesEl.classList.add("hidden");
  }

  const stEl = el("upd-status-text");
  switch (upd.status) {
    case "checking":
      stEl.textContent = t("upd.checking");
      break;
    case "downloading":
      stEl.textContent = t("upd.downloading", { pct: upd.progress || 0 });
      break;
    case "verifying":
      stEl.textContent = t("upd.verifying");
      break;
    case "applying":
    case "applied":
      stEl.textContent = t("upd.applying");
      break;
    case "available":
      stEl.textContent = t("upd.availableSettings", {
        ver: upd.latestVersion || "",
        size: upd.assetSize > 0 ? formatBytes(upd.assetSize) : "",
      });
      break;
    case "error":
      stEl.textContent = upd.error || "Error";
      break;
    case "upto_date":
      stEl.textContent = t("upd.upToDate", { ver: upd.currentVersion || "" });
      break;
    default:
      stEl.textContent = t("upd.upToDate", { ver: upd.currentVersion || "" });
      break;
  }
}

async function checkUpdatesNow(force = true, quiet = false) {
  try {
    const resp = await apiFetch(`/api/update/check${force ? "?force=1" : ""}`);
    const data = await resp.json();
    state.updateStatus = data;
    if (state.latest) state.latest.update = data;
    renderUpdateUI();
    if (!quiet) {
      if (data.hasUpdate) {
        toast(t("upd.availableBannerTitle", { ver: data.latestVersion || "" }));
      } else if (data.error) {
        toast(data.error);
      } else {
        toast(t("upd.upToDateToast", { ver: data.currentVersion || "" }));
      }
    }
  } catch (e) {
    if (!quiet) toast(e.message);
  }
}

async function applyUpdateNow() {
  try {
    const resp = await apiFetch("/api/update/apply", { method: "POST", body: "{}" });
    const data = await resp.json();
    state.updateStatus = data;
    if (state.latest) state.latest.update = data;
    renderUpdateUI();
    toast(t("upd.appliedToast"));
  } catch (e) { toast(e.message); }
}

function openSettingsModal() {
  el("settings-modal").classList.remove("hidden");
  renderUpdateUI();
  if (state.sessionToken) loadConfigForm().catch(() => {});
}
el("btn-upd-check").onclick = () => checkUpdatesNow(true, false);
el("btn-upd-apply").onclick = () => applyUpdateNow();
el("btn-banner-update").onclick = () => applyUpdateNow();
el("btn-banner-details").onclick = openSettingsModal;
el("btn-open-settings").onclick = openSettingsModal;
el("btn-settings-close").onclick = () => el("settings-modal").classList.add("hidden");

async function openMegaModal(maybeMount = null) {
  const reconnectMount = maybeMount && maybeMount.config ? maybeMount : null;
  state.megaReconnectContext = reconnectMount;
  el("mega-password").value = "";
  el("mega-2fa").value = "";

  const titleEl = el("mega-modal-title");
  const descEl = document.querySelector("#mega-modal > .modal-card > p.muted");
  const letterWrap = el("mega-letter").closest("label");
  const autoWrap = el("mega-autostart").closest("label");
  const subpathWrap = el("mega-subpath") ? el("mega-subpath").closest("label") : null;
  const confirmBtn = el("btn-mega-confirm");

  if (reconnectMount) {
    const short = mountShortBadge(reconnectMount);
    titleEl.textContent = t("mega.reauthTitle", { letter: short });
    if (descEl) descEl.textContent = t("mega.reauthDesc", { letter: short });
    confirmBtn.textContent = t("mega.reauthBtn");
    el("mega-email").value = reconnectMount.config.account_email || "";
    el("mega-label").value = reconnectMount.config.label || "";
    if (letterWrap) letterWrap.classList.add("hidden");
    if (autoWrap) autoWrap.classList.add("hidden");
    if (subpathWrap) subpathWrap.classList.add("hidden");
    el("mega-modal").classList.remove("hidden");
    setTimeout(() => el("mega-password").focus(), 20);
    return;
  }

  titleEl.textContent = t("mega.modalTitle");
  if (descEl) descEl.textContent = t("mega.modalDesc");
  confirmBtn.textContent = t("mega.connectBtn");
  if (letterWrap) letterWrap.classList.toggle("hidden", isLinuxHost());
  if (autoWrap) autoWrap.classList.remove("hidden");
  if (subpathWrap) {
    subpathWrap.classList.remove("hidden");
    el("mega-subpath").value = "";
    const refreshMegaSubpathDatalist = () => {
      const dl = el("mega-subpath-list");
      if (!dl) return;
      dl.replaceChildren();
      const seen = new Set();
      for (const items of Object.values(state.megaFoldersByRemote || {})) {
        for (const f of items || []) {
          if (seen.has(f.path)) continue;
          seen.add(f.path);
          const opt = document.createElement("option");
          opt.value = f.path;
          dl.append(opt);
        }
      }
    };
    const megaRemotes = new Set(
      ((state.latest && state.latest.mounts) || [])
        .filter((m) => (m.config.provider || "").toLowerCase() === "mega")
        .map((m) => remoteSectionName(m.config.remote))
        .filter(Boolean)
    );
    for (const remSec of megaRemotes) {
      if (!state.megaFoldersByRemote[remSec] && !state.loadingMegaFolders[remSec]) {
        loadMegaFolders(remSec).then(refreshMegaSubpathDatalist).catch(() => {});
      }
    }
    refreshMegaSubpathDatalist();
  }
  el("mega-modal").classList.remove("hidden");
  try {
    const resp = await apiFetch("/api/drives/available");
    const data = await resp.json();
    fillDriveLetterSelect(el("mega-letter"), data.drives || [], "", "", true);
  } catch {
    fillDriveLetterSelect(el("mega-letter"), [], "", "", true);
  }
  setTimeout(() => el("mega-email").focus(), 20);
}

function closeMegaModal() {
  state.megaReconnectContext = null;
  el("mega-password").value = "";
  el("mega-2fa").value = "";
  el("mega-modal").classList.add("hidden");
}

async function submitMegaModal() {
  const reconnectMount = state.megaReconnectContext;
  const email = el("mega-email").value.trim();
  const password = el("mega-password").value;
  if (!email || !email.includes("@")) {
    toast(t("mega.missingEmail"));
    el("mega-email").focus();
    return;
  }
  if (!password) {
    toast(t("mega.missingPassword"));
    el("mega-password").focus();
    return;
  }
  const btn = el("btn-mega-confirm");
  btn.disabled = true;
  btn.textContent = t("mega.connecting");
  try {
    const endpoint = reconnectMount ? "/api/mega/reconnect" : "/api/mega/connect";
    const payload = reconnectMount
      ? {
          mountId: reconnectMount.config.id,
          email,
          password,
          twoFa: el("mega-2fa").value.trim(),
          label: el("mega-label").value.trim(),
          useHttps: el("mega-https").checked,
        }
      : {
          email,
          password,
          twoFa: el("mega-2fa").value.trim(),
          subpath: el("mega-subpath") ? el("mega-subpath").value.trim() : "",
          label: el("mega-label").value.trim(),
          driveLetter: isLinuxHost() ? "" : el("mega-letter").value,
          useHttps: el("mega-https").checked,
          enabled: el("mega-autostart").checked,
        };
    const resp = await apiFetch(endpoint, {
      method: "POST",
      body: JSON.stringify(payload),
    });
    const data = await resp.json();
    el("mega-email").value = "";
    el("mega-label").value = "";
    closeMegaModal();
    await refreshState();
    switchView("home");
    const m = data.mount;
    toast(
      reconnectMount
        ? t("mega.reauthDoneToast", { letter: mountShortBadge(reconnectMount) })
        : t("mega.connectedToast", {
            letter: (m && m.config && m.config.drive_letter) || "",
            label: (m && m.config && m.config.label) || email,
          })
    );
  } catch (e) {
    toast(e.message);
  } finally {
    btn.disabled = false;
    btn.textContent = state.megaReconnectContext ? t("mega.reauthBtn") : t("mega.connectBtn");
  }
}

el("btn-cloud-add-mega").onclick = openMegaModal;
el("btn-empty-mega").onclick = openMegaModal;
if (el("btn-popover-add-gdrive")) {
  el("btn-popover-add-gdrive").onclick = () => {
    el("account-popover").classList.add("hidden");
    openGDriveModal("", false);
  };
}
if (el("btn-cloud-add-gdrive")) el("btn-cloud-add-gdrive").onclick = () => openGDriveModal("", false);
if (el("btn-cloud-gdrive-another")) el("btn-cloud-gdrive-another").onclick = () => openGDriveModal("", false);
if (el("btn-empty-gdrive")) el("btn-empty-gdrive").onclick = () => openGDriveModal("", false);
if (el("btn-gdrive-close")) el("btn-gdrive-close").onclick = closeGDriveModal;
if (el("btn-gdrive-cancel")) el("btn-gdrive-cancel").onclick = closeGDriveModal;
if (el("btn-gdrive-confirm")) el("btn-gdrive-confirm").onclick = submitGDriveModal;

async function startGoogleDriveOAuth(accountId = "", forceConsent = false) {
  try {
    const resp = await apiFetch("/api/oauth/login/start", {
      method: "POST",
      body: JSON.stringify({
        provider: "gdrive",
        accountId: accountId || "",
        forceConsent: Boolean(forceConsent),
      }),
    });
    const ch = await resp.json();
    if (ch && ch.browserOpened) {
      toast(t("oauth.openedToast"));
    }
    await refreshState();
  } catch (e) {
    toast(e.message);
  }
}

function openGDriveModal(accountId = "", forceConsent = false, showAdvanced = false) {
  const hasDefault = Boolean(state.latest && state.latest.gdriveHasDefaultClient);
  if (hasDefault && !showAdvanced) {
    startGoogleDriveOAuth(accountId, forceConsent);
    return;
  }
  state.gdriveReauthAccountId = accountId || "";
  const titleEl = el("gdrive-modal-title");
  const descEl = el("gdrive-modal-desc");
  if (titleEl) titleEl.textContent = accountId ? t("gdrive.modalReauthTitle") : t("gdrive.modalTitle");
  if (descEl) descEl.textContent = accountId ? t("gdrive.modalReauthDesc") : t("gdrive.modalDesc");
  const details = el("gdrive-byo-details");
  if (details) details.open = !hasDefault || Boolean(showAdvanced);
  const fc = el("gdrive-force-consent");
  if (fc) fc.checked = Boolean(forceConsent);
  const cid = el("gdrive-client-id");
  const csec = el("gdrive-client-secret");
  if (cid) cid.value = "";
  if (csec) csec.value = "";
  el("gdrive-modal").classList.remove("hidden");
}

function closeGDriveModal() {
  state.gdriveReauthAccountId = "";
  const csec = el("gdrive-client-secret");
  if (csec) csec.value = "";
  el("gdrive-modal").classList.add("hidden");
}

async function submitGDriveModal() {
  const hasDefault = Boolean(state.latest && state.latest.gdriveHasDefaultClient);
  const clientId = (el("gdrive-client-id").value || "").trim();
  const clientSecret = (el("gdrive-client-secret").value || "").trim();
  const forceConsent = Boolean(el("gdrive-force-consent").checked);
  if (!hasDefault && (!clientId || !clientSecret)) {
    toast(t("gdrive.missingCreds"));
    return;
  }
  const btn = el("btn-gdrive-confirm");
  btn.disabled = true;
  try {
    const resp = await apiFetch("/api/oauth/login/start", {
      method: "POST",
      body: JSON.stringify({
        provider: "gdrive",
        accountId: state.gdriveReauthAccountId || "",
        clientId,
        clientSecret,
        forceConsent,
      }),
    });
    const ch = await resp.json();
    el("gdrive-client-secret").value = "";
    closeGDriveModal();
    if (ch && ch.browserOpened) {
      toast(t("oauth.openedToast"));
    }
    await refreshState();
  } catch (e) {
    toast(e.message);
  } finally {
    btn.disabled = false;
  }
}

async function loadGDriveDiscovery(accountId) {
  state.loadingGDrive[accountId] = true;
  try {
    const resp = await apiFetch(`/api/gdrive/discover?accountId=${encodeURIComponent(accountId)}`);
    state.gdriveDiscoveryByAccount[accountId] = await resp.json();
    renderCloudExplorer(true);
  } catch (e) {
    toast(e.message);
  } finally {
    state.loadingGDrive[accountId] = false;
  }
}

async function attachGDriveTarget(accountId, driveId = "", rootFolderId = "", label = "") {
  try {
    const resp = await apiFetch("/api/gdrive/attach", {
      method: "POST",
      body: JSON.stringify({ accountId, driveId, rootFolderId, label }),
    });
    const data = await resp.json();
    const dl = (data.mount && data.mount.config && data.mount.config.drive_letter) || "";
    toast(t("gdrive.attachedToast", { letter: dl }));
    await loadGDriveDiscovery(accountId);
    await refreshState();
  } catch (e) {
    toast(e.message);
  }
}

async function disconnectGDriveAccount(acc) {
  if (!window.confirm(t("gdrive.disconnectConfirm", { email: acc.email || acc.displayName || acc.id }))) {
    return;
  }
  try {
    await apiFetch("/api/gdrive/disconnect", {
      method: "POST",
      body: JSON.stringify({ accountId: acc.id, force: false }),
    });
    delete state.gdriveDiscoveryByAccount[acc.id];
    toast(t("gdrive.disconnectedToast", { email: acc.email || acc.displayName || acc.id }));
    await refreshState();
    renderCloudExplorer(true);
  } catch (e) {
    toast(e.message);
  }
}

async function openGDriveFolderPicker(accountId, driveId = "", parentId = "", trail = []) {
  const modal = el("folder-modal");
  const list = el("folder-list");
  const crumb = el("folder-breadcrumb");
  const mySeq = (state.gdriveFolderReqSeq = (state.gdriveFolderReqSeq || 0) + 1);
  const isStale = () => mySeq !== state.gdriveFolderReqSeq || modal.classList.contains("hidden");
  const seenIds = new Set();
  let totalShown = 0;

  el("folder-modal-title").textContent = t("gdrive.subPickerTitle");
  modal.classList.remove("hidden");
  crumb.replaceChildren();
  const rootBtn = document.createElement("button");
  rootBtn.type = "button";
  rootBtn.className = "btn small";
  rootBtn.textContent = driveId ? t("gdrive.sharedDrivesTitle") : t("gdrive.myDriveTitle");
  rootBtn.onclick = () => openGDriveFolderPicker(accountId, driveId, "", []);
  crumb.append(rootBtn);
  trail.forEach((step, idx) => {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn small";
    b.textContent = step.name;
    b.onclick = () => openGDriveFolderPicker(accountId, driveId, step.id, trail.slice(0, idx + 1));
    crumb.append(b);
  });

  const mountCurBtn = el("btn-folder-mount-cur");
  mountCurBtn.onclick = async () => {
    state.gdriveFolderReqSeq = (state.gdriveFolderReqSeq || 0) + 1;
    modal.classList.add("hidden");
    await attachGDriveTarget(accountId, driveId, parentId, trail.length ? `Google Drive — ${trail[trail.length - 1].name}` : "");
  };

  list.replaceChildren();
  const loading = document.createElement("p");
  loading.className = "muted";
  loading.textContent = t("gdrive.loading");
  list.append(loading);

  const appendMoreButton = (nextToken, retry = false) => {
    const moreBtn = document.createElement("button");
    moreBtn.type = "button";
    moreBtn.className = "btn small";
    moreBtn.textContent = retry ? t("gdrive.loadMoreRetry") : t("gdrive.loadMore");
    moreBtn.onclick = () => {
      moreBtn.remove();
      renderPage(nextToken, true).catch((e) => {
        if (isStale()) return;
        toast(e.message);
        appendMoreButton(nextToken, true);
      });
    };
    list.append(moreBtn);
  };

  const renderPage = async (pageToken = "", append = false) => {
    const qs = new URLSearchParams({ accountId });
    if (driveId) qs.set("driveId", driveId);
    if (parentId) qs.set("parentId", parentId);
    if (pageToken) qs.set("pageToken", pageToken);
    const resp = await apiFetch(`/api/gdrive/folders?${qs.toString()}`);
    const page = await resp.json();
    if (isStale()) return;
    if (!append) list.replaceChildren();

    const items = page.items || [];
    if (page.incompleteSearch) {
      const warn = document.createElement("p");
      warn.className = "muted";
      warn.textContent = t("gdrive.incompleteSearchWarn");
      list.append(warn);
    }

    for (const f of items) {
      if (!f || !f.id || seenIds.has(f.id)) continue;
      seenIds.add(f.id);
      totalShown++;
      const row = document.createElement("div");
      row.className = "site-card row-between wrap";
      const name = document.createElement("strong");
      name.textContent = f.name;
      const acts = document.createElement("div");
      acts.className = "row-gap";
      const openBtn = document.createElement("button");
      openBtn.type = "button";
      openBtn.className = "btn small";
      openBtn.textContent = t("cloud.pickFolder");
      openBtn.onclick = () => openGDriveFolderPicker(accountId, driveId, f.id, [...trail, { id: f.id, name: f.name }]);
      const mountBtn = document.createElement("button");
      mountBtn.type = "button";
      mountBtn.className = "btn small primary";
      mountBtn.textContent = f.mountedDrive ? t("gdrive.mountedAt", { letter: f.mountedDrive }) : t("gdrive.attachBtn");
      mountBtn.disabled = Boolean(f.mountedDrive);
      mountBtn.onclick = async () => {
        state.gdriveFolderReqSeq = (state.gdriveFolderReqSeq || 0) + 1;
        modal.classList.add("hidden");
        await attachGDriveTarget(accountId, driveId, f.id, `Google Drive — ${f.name}`);
      };
      acts.append(openBtn, mountBtn);
      row.append(name, acts);
      list.append(row);
    }

    if (page.nextPageToken) {
      if (totalShown === 0) {
        const p = document.createElement("p");
        p.className = "muted";
        p.textContent = t("gdrive.emptyPageHasMore");
        list.append(p);
      }
      appendMoreButton(page.nextPageToken, false);
    } else if (totalShown === 0) {
      const p = document.createElement("p");
      p.className = "muted";
      p.textContent = t("gdrive.folderEmpty");
      list.append(p);
    }
  };
  renderPage().catch((e) => {
    if (isStale()) return;
    list.replaceChildren();
    toast(e.message);
  });
}

function renderGDriveCloudSection(gdriveAccounts, q, selectedId = "", forceShow = false) {
  const card = el("cloud-gdrive-card");
  const list = el("cloud-gdrive-list");
  if (!card || !list) return;
  if (gdriveAccounts.length === 0) {
    card.classList.add("hidden");
    return;
  }
  card.classList.remove("hidden");
  list.replaceChildren();
  const visible = selectedId && forceShow ? gdriveAccounts.filter((a) => a.id === selectedId) : gdriveAccounts;
  for (const acc of visible) {
    if (q && !`${acc.displayName || ""} ${acc.email || ""}`.toLowerCase().includes(q)) {
      continue;
    }
    const wrap = document.createElement("div");
    wrap.className = "site-card stack";
    const head = document.createElement("div");
    head.className = "row-between wrap";
    const meta = document.createElement("div");
    const strong = document.createElement("strong");
    strong.textContent = acc.displayName || acc.email || acc.id;
    const badge = document.createElement("span");
    badge.className = "provider-badge gdrive";
    badge.textContent = t("cloud.gdriveBadge");
    strong.append(badge);
    const sub = document.createElement("small");
    sub.className = "muted";
    sub.style.display = "block";
    sub.textContent = acc.email || "";
    meta.append(strong, sub);

    const acts = document.createElement("div");
    acts.className = "row-gap wrap";
    const btnReload = document.createElement("button");
    btnReload.type = "button";
    btnReload.className = "btn small";
    btnReload.textContent = t("gdrive.reloadBtn");
    btnReload.onclick = () => loadGDriveDiscovery(acc.id);
    const btnReauth = document.createElement("button");
    btnReauth.type = "button";
    btnReauth.className = acc.status === "needs_auth" ? "btn small primary" : "btn small";
    btnReauth.textContent = t("gdrive.reauthBtn");
    btnReauth.onclick = () => openGDriveModal(acc.id, true);
    const btnDisc = document.createElement("button");
    btnDisc.type = "button";
    btnDisc.className = "btn small danger";
    btnDisc.textContent = t("gdrive.disconnectBtn");
    btnDisc.onclick = () => disconnectGDriveAccount(acc);
    acts.append(btnReload, btnReauth, btnDisc);
    head.append(meta, acts);
    wrap.append(head);

    if (acc.mountWarning) {
      const warn = document.createElement("p");
      warn.className = "muted";
      warn.textContent = acc.mountWarning;
      wrap.append(warn);
    }

    const disc = state.gdriveDiscoveryByAccount[acc.id];
    if (!disc) {
      const p = document.createElement("p");
      p.className = "muted";
      p.textContent = t("gdrive.loading");
      wrap.append(p);
      if (!state.loadingGDrive[acc.id]) {
        loadGDriveDiscovery(acc.id);
      }
    } else {
      const myRow = document.createElement("div");
      myRow.className = "row-between wrap";
      const myLbl = document.createElement("span");
      myLbl.textContent = t("gdrive.myDriveTitle") + (acc.quota && acc.quota.total > 0 ? ` — ${formatBytes(acc.quota.used)} / ${formatBytes(acc.quota.total)}` : "");
      const myActs = document.createElement("div");
      myActs.className = "row-gap";
      const btnMySub = document.createElement("button");
      btnMySub.type = "button";
      btnMySub.className = "btn small";
      btnMySub.textContent = t("cloud.pickFolder");
      btnMySub.onclick = () => openGDriveFolderPicker(acc.id, "", "");
      const btnMyMount = document.createElement("button");
      btnMyMount.type = "button";
      btnMyMount.className = "btn small primary";
      btnMyMount.textContent = disc.myDriveMounted ? t("gdrive.mountedAt", { letter: disc.myDriveMounted }) : t("gdrive.attachBtn");
      btnMyMount.disabled = Boolean(disc.myDriveMounted);
      btnMyMount.onclick = () => attachGDriveTarget(acc.id, "", "", "");
      myActs.append(btnMySub, btnMyMount);
      myRow.append(myLbl, myActs);
      wrap.append(myRow);

      const sdTitle = document.createElement("small");
      sdTitle.className = "muted";
      sdTitle.textContent = t("gdrive.sharedDrivesTitle");
      wrap.append(sdTitle);
      if (disc.sharedDrivesError) {
        const errP = document.createElement("p");
        errP.className = "muted";
        errP.textContent = disc.sharedDrivesError;
        wrap.append(errP);
      } else if (!disc.sharedDrives || disc.sharedDrives.length === 0) {
        const emptyP = document.createElement("p");
        emptyP.className = "muted";
        emptyP.textContent = t("gdrive.noSharedDrives");
        wrap.append(emptyP);
      } else {
        for (const sd of disc.sharedDrives) {
          const sdRow = document.createElement("div");
          sdRow.className = "row-between wrap";
          const sdName = document.createElement("span");
          sdName.textContent = sd.name;
          const sdActs = document.createElement("div");
          sdActs.className = "row-gap";
          const bSub = document.createElement("button");
          bSub.type = "button";
          bSub.className = "btn small";
          bSub.textContent = t("cloud.pickFolder");
          bSub.onclick = () => openGDriveFolderPicker(acc.id, sd.id, "");
          const bMount = document.createElement("button");
          bMount.type = "button";
          bMount.className = "btn small";
          bMount.textContent = sd.mountedDrive ? t("gdrive.mountedAt", { letter: sd.mountedDrive }) : t("gdrive.attachBtn");
          bMount.disabled = Boolean(sd.mountedDrive);
          bMount.onclick = () => attachGDriveTarget(acc.id, sd.id, "", `Google Drive — ${sd.name}`);
          sdActs.append(bSub, bMount);
          sdRow.append(sdName, sdActs);
          wrap.append(sdRow);
        }
      }
    }
    list.append(wrap);
  }
}
el("btn-cloud-mega-another").onclick = openMegaModal;
el("btn-mega-close").onclick = closeMegaModal;
el("btn-mega-cancel").onclick = closeMegaModal;
el("btn-mega-confirm").onclick = submitMegaModal;
for (const inpId of ["mega-email", "mega-password", "mega-2fa", "mega-label"]) {
  el(inpId).onkeydown = (ev) => {
    if (ev.key === "Enter") {
      ev.preventDefault();
      submitMegaModal();
    } else if (ev.key === "Escape") {
      closeMegaModal();
    }
  };
}

function openFeedbackModal() {
  el("feedback-modal").classList.remove("hidden");
  setTimeout(() => el("feedback-title").focus(), 20);
}

function closeFeedbackModal() {
  el("feedback-modal").classList.add("hidden");
}

async function composeFeedbackPayload() {
  const title = el("feedback-title").value.trim();
  const description = el("feedback-desc").value.trim();
  if (!title) {
    toast(t("feedback.missingTitle"));
    el("feedback-title").focus();
    throw new Error("");
  }
  if (!description) {
    toast(t("feedback.missingDesc"));
    el("feedback-desc").focus();
    throw new Error("");
  }
  const resp = await apiFetch("/api/feedback/compose", {
    method: "POST",
    body: JSON.stringify({
      topic: el("feedback-topic").value,
      severity: el("feedback-severity").value,
      title,
      description,
      language: getLang(),
      includeSystemInfo: el("feedback-sysinfo").checked,
    }),
  });
  return resp.json();
}

async function submitFeedbackChannel(mode) {
  const btns = [
    el("btn-feedback-copy"),
    el("btn-feedback-github"),
    el("btn-feedback-mailto"),
    el("btn-feedback-gmail"),
  ];
  btns.forEach((b) => { b.disabled = true; });
  try {
    const composed = await composeFeedbackPayload();
    if (mode === "copy") {
      const fullText = `To: ${composed.recipient}\nSubject: ${composed.subject}\n\n${composed.body}`;
      if (navigator.clipboard && navigator.clipboard.writeText) {
        await navigator.clipboard.writeText(fullText);
      } else {
        const ta = document.createElement("textarea");
        ta.value = fullText;
        document.body.append(ta);
        ta.select();
        document.execCommand("copy");
        ta.remove();
      }
      toast(t("feedback.copiedToast"));
      return;
    }
    if (mode === "mailto") {
      window.location.href = composed.mailtoUrl;
      closeFeedbackModal();
      toast(t("feedback.openedToast"));
      return;
    }
    const targetUrl = mode === "github" ? composed.githubIssueUrl : composed.gmailUrl;
    try {
      await apiFetch("/api/feedback/open", {
        method: "POST",
        body: JSON.stringify({ url: targetUrl }),
      });
    } catch {
      window.open(targetUrl, "_blank", "noopener,noreferrer");
    }
    closeFeedbackModal();
    toast(t("feedback.openedToast"));
  } catch (e) {
    if (e && e.message) toast(e.message);
  } finally {
    btns.forEach((b) => { b.disabled = false; });
  }
}

el("btn-open-feedback").onclick = openFeedbackModal;
el("btn-settings-feedback").onclick = () => {
  el("settings-modal").classList.add("hidden");
  openFeedbackModal();
};
el("btn-feedback-close").onclick = closeFeedbackModal;
el("btn-feedback-cancel").onclick = closeFeedbackModal;
el("btn-feedback-copy").onclick = () => submitFeedbackChannel("copy");
el("btn-feedback-github").onclick = () => submitFeedbackChannel("github");
el("btn-feedback-mailto").onclick = () => submitFeedbackChannel("mailto");
el("btn-feedback-gmail").onclick = () => submitFeedbackChannel("gmail");

el("btn-pair-start").onclick = () => beginAutoPairing().catch((e) => toast(e.message));
el("btn-pair-claim").onclick = async () => {
  try {
    const r = await claimPairingOnce();
    if (!r.ok) el("pair-status").textContent = r.text;
  } catch (e) { el("pair-status").textContent = e.message; }
};

async function disconnectAllMounts() {
  const btn = el("btn-stop-all");
  const bBtn = el("btn-banner-stop-all");
  if (btn) btn.disabled = true;
  if (bBtn) bBtn.disabled = true;
  toast(t("msg.stoppingAll"));
  try {
    await apiFetch("/api/mounts/stop-all", { method: "POST", body: JSON.stringify({ force: false }) });
    toast(t("msg.stoppedAll"));
  } catch (e) {
    toast(t("msg.stopAllBusy", { err: e.message }));
  } finally {
    if (btn) btn.disabled = false;
    if (bBtn) bBtn.disabled = false;
    await refreshState().catch(() => {});
  }
}

async function reconnectAllMounts() {
  const btn = el("btn-stop-all");
  if (btn) btn.disabled = true;
  toast(t("msg.startingAll"));
  try {
    const resp = await apiFetch("/api/mounts/start-all", { method: "POST", body: "{}" });
    const data = await resp.json();
    toast(t("msg.startedAll", { count: data.started || 0 }));
  } catch (e) {
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
    await refreshState().catch(() => {});
  }
}

if (el("btn-stop-all")) {
  el("btn-stop-all").onclick = () => {
    const mode = el("btn-stop-all").dataset.mode || "stop";
    if (mode === "start") {
      reconnectAllMounts();
    } else {
      disconnectAllMounts();
    }
  };
}
if (el("btn-banner-stop-all")) {
  el("btn-banner-stop-all").onclick = disconnectAllMounts;
}

el("btn-quit").onclick = async () => {
  try {
    await apiFetch("/api/app/quit", { method: "POST", body: JSON.stringify({ force: false }) });
    toast(t("msg.quitting"));
  } catch (e) { toast(e.message); }
};

el("btn-retry-all").onclick = async () => {
  const mounts = (state.latest && state.latest.mounts) || [];
  for (const m of mounts) {
    try {
      const resp = await apiFetch(`/api/queue/${encodeURIComponent(m.config.id)}/retry-all`, {
        method: "POST",
        body: JSON.stringify({ processSeq: m.processSeq }),
      });
      const r = await resp.json();
      toast(t("activity.retryAllToast", { letter: m.config.drive_letter, retried: r.retried, skipped: r.skipped }));
    } catch (e) { toast(e.message); }
  }
  await refreshState();
};

el("cfg-mount").onchange = fillMountForm;
el("btn-cfg-save").onclick = async () => {
  try {
    const id = el("cfg-mount").value;
    const prevMC = (state.cfg && state.cfg.mounts.find((x) => x.id === id)) || null;
    const prevLetter = prevMC ? prevMC.drive_letter : "";
    const wantedLetter = el("cfg-drive-letter").value;

    const updated = readMountFormIntoConfig();
    const resp = await apiFetch("/api/config", {
      method: "PUT",
      body: JSON.stringify({ expectedVersion: state.cfg.version, config: updated, dryRun: false }),
    });
    const data = await resp.json();
    state.cfg = data.config;

    if (wantedLetter && prevLetter && wantedLetter !== prevLetter) {
      await apiFetch(`/api/mounts/${encodeURIComponent(id)}/change-letter`, {
        method: "POST",
        body: JSON.stringify({ driveLetter: wantedLetter, force: false }),
      });
      await loadConfigForm();
    }
    await refreshState();
    toast(t("settings.savedToast"));
  } catch (e) { toast(e.message); }
};
el("btn-bench-refresh").onclick = async () => {
  try {
    const id = el("cfg-mount").value;
    await apiFetch(`/api/mounts/${encodeURIComponent(id)}/refresh`, {
      method: "POST",
      body: JSON.stringify({ dir: "", recursive: false }),
    });
    toast(t("settings.refreshedToast"));
  } catch (e) { toast(e.message); }
};
el("btn-log-load").onclick = async () => {
  try {
    const params = new URLSearchParams({
      mountId: el("log-mount").value,
      level: el("log-level").value,
      q: el("log-query").value.trim(),
    });
    const resp = await apiFetch(`/api/logs?${params.toString()}`);
    const data = await resp.json();
    el("log-lines").textContent = (data.lines || []).join("\n") || t("settings.logEmpty");
  } catch (e) { toast(e.message); }
};
el("btn-log-zip").onclick = async () => {
  try {
    const resp = await apiFetch("/api/logs/export", { method: "POST", body: "{}" });
    const blob = await resp.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "cloud-drive-support.zip";
    a.click();
    URL.revokeObjectURL(url);
  } catch (e) { toast(e.message); }
};

window.addEventListener("beforeunload", () => {
  if (state.eventSource) state.eventSource.close();
  if (state.pairTimer) clearInterval(state.pairTimer);
});

bootstrapAuth()
  .then(() => {
    setTimeout(() => {
      if (state.sessionToken) checkUpdatesNow(false, true).catch(() => {});
    }, 4500);
  })
  .catch((e) => {
    el("pair-status").textContent = e.message;
  });
