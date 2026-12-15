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
  discoveryByAccount: {},
  siteDrives: {},
  avatarUrls: {},
  searchQuery: "",
  attachContext: null,
  folderCtx: null,
};

const STORAGE_KEY = "winmgr_session_v1";
const el = (id) => document.getElementById(id);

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

async function apiFetch(path, opts = {}) {
  const headers = new Headers(opts.headers || {});
  if (state.sessionToken) headers.set("X-WinMgr-Session", state.sessionToken);
  if (opts.method && opts.method !== "GET") {
    if (state.csrfToken) headers.set("X-WinMgr-CSRF", state.csrfToken);
    headers.set("X-Idempotency-Key", makeReqId());
    if (opts.body && !headers.has("Content-Type")) {
      headers.set("Content-Type", "application/json");
    }
  }
  const resp = await fetch(path, { credentials: "same-origin", ...opts, headers });
  if (resp.status === 401) {
    disconnectSession(true);
    throw new Error("Phiên điều khiển đã hết hạn. Vui lòng xác nhận trên System Tray.");
  }
  if (!resp.ok) {
    const text = await resp.text();
    throw new Error(text.trim() || `HTTP ${resp.status}`);
  }
  return resp;
}

function disconnectSession(autoRestartPairing = false) {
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
  el("pairing-panel").classList.remove("hidden");
  el("app-shell").classList.add("hidden");
  if (autoRestartPairing) {
    beginAutoPairing().catch(() => {});
  }
}

function connectSSE() {
  if (state.eventSource) state.eventSource.close();
  const es = new EventSource("/api/events");
  es.addEventListener("update", () => {
    refreshState().catch(() => {});
  });
  es.onerror = () => {
    if (!state.sessionToken) es.close();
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

function pillClassForAccountStatus(st) {
  switch (st) {
    case "up_to_date": return { cls: "green", text: "Đã cập nhật" };
    case "syncing": return { cls: "blue", text: "Đang đồng bộ" };
    case "needs_auth": return { cls: "red", text: "Cần đăng nhập lại" };
    case "warning": return { cls: "yellow", text: "Cần chú ý" };
    default: return { cls: "gray", text: "Chưa kết nối" };
  }
}

function badgeForMountState(m) {
  switch (m.state) {
    case "HEALTHY":
      if (m.vfsStats && m.vfsStats.diskCache && (m.vfsStats.diskCache.uploadsInProgress > 0 || m.vfsStats.diskCache.uploadsQueued > 0)) {
        return { cls: "blue", text: "Đang đồng bộ" };
      }
      return { cls: "green", text: "Đang hoạt động" };
    case "STARTING": return { cls: "blue", text: "Đang khởi động..." };
    case "STOPPING": return { cls: "yellow", text: "Đang tạm tháo..." };
    case "STOPPED": return { cls: "gray", text: "Đã tạm tháo" };
    case "NEEDS_AUTH": return { cls: "red", text: "Hết hạn đăng nhập" };
    case "DEGRADED":
    case "BACKOFF": return { cls: "yellow", text: "Cần chú ý" };
    case "FAILED": return { cls: "red", text: "Lỗi gắn ổ" };
    default: return { cls: "gray", text: m.state || "Chờ" };
  }
}

function explainErrorKind(kind) {
  switch (kind) {
    case "locked": return "Tệp đang được người khác mở (423). Hãy đóng tệp rồi bấm Thử lại.";
    case "auth": return "Phiên Microsoft hết hạn (401/403). Cần đăng nhập lại trên trình duyệt.";
    case "permanent": return "Tên tệp/đường dẫn vượt giới hạn hoặc trùng tên.";
    case "transient": return "Mạng hoặc SharePoint tạm gián đoạn.";
    default: return "Lỗi đồng bộ.";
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

async function refreshState() {
  const resp = await apiFetch("/api/state");
  const data = await resp.json();
  state.latest = data;
  state.supportedFlags = data.supportedFlags || {};
  const accounts = data.accounts || [];
  if (accounts.length > 0 && (!state.selectedAccountId || !accounts.some((a) => a.id === state.selectedAccountId))) {
    state.selectedAccountId = accounts[0].id;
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
  renderHome();
  renderCloudExplorer();
  renderQueue();
  syncAdvancedSelectors();
  renderTrashCloudLinks();
}

function renderTopStatus() {
  const { summary, mounts } = state.latest;
  el("status-dot").className = `dot ${summary.color || "gray"}`;
  const activeCount = (mounts || []).filter((m) => m.state !== "STOPPED").length;
  el("summary-label").textContent = summary.uploading > 0
    ? `Đang tải lên ${summary.uploading} tệp...`
    : `${summary.label} · ${activeCount}/${(mounts || []).length} ổ đang bật`;

  const qTotal = (summary.uploading || 0) + (summary.queued || 0) + (summary.paused || 0);
  const qBadge = el("queue-badge");
  qBadge.textContent = String(qTotal);
  qBadge.classList.toggle("hidden", qTotal === 0);

  const speeds = (mounts || []).map((m) => (m.coreStats ? m.coreStats.speed : 0)).filter((s) => s > 0);
  const speedText = speeds.length > 0 ? `Tốc độ: ${formatBytes(speeds.reduce((a, b) => a + b, 0))}/s` : "Tốc độ: Nhàn rỗi";
  el("stat-queue").textContent = `${speedText} · Đang đẩy: ${summary.uploading} · Chờ: ${summary.queued} · Tạm dừng: ${summary.paused}`;
}

function applyAvatarVisual(acc, imgEl, fallbackEl) {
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

function renderAccountChrome() {
  const accounts = (state.latest && state.latest.accounts) || [];
  const activeAcc = accounts.find((a) => a.id === state.selectedAccountId) || accounts[0] || null;

  applyAvatarVisual(activeAcc, el("top-avatar-img"), el("top-avatar-fallback"));
  applyAvatarVisual(activeAcc, el("pop-avatar-img"), el("pop-avatar-fallback"));

  if (activeAcc) {
    el("pop-greeting").textContent = `Xin chào, ${activeAcc.displayName || "bạn"}!`;
    el("pop-email").textContent = activeAcc.email || "Tài khoản Microsoft";
    el("btn-popover-disconnect").disabled = false;
    if (activeAcc.quota && activeAcc.quota.total > 0) {
      el("pop-quota-card").classList.remove("hidden");
      el("pop-quota-text").textContent = `☁ Đã dùng ${activeAcc.quota.percent}% của ${formatBytes(activeAcc.quota.total)} (${formatBytes(activeAcc.quota.used)})`;
      el("pop-quota-bar").style.width = `${Math.min(100, Math.max(2, activeAcc.quota.percent))}%`;
    } else {
      el("pop-quota-card").classList.add("hidden");
    }
  } else {
    el("pop-greeting").textContent = "Chưa đăng nhập tài khoản";
    el("pop-email").textContent = "Bấm + Thêm tài khoản để mở trình duyệt đăng nhập Microsoft";
    el("btn-popover-disconnect").disabled = true;
    el("pop-quota-card").classList.add("hidden");
  }

  const list = el("popover-account-list");
  list.replaceChildren();
  for (const acc of accounts) {
    const row = document.createElement("button");
    row.type = "button";
    row.className = "pop-acc-item" + (activeAcc && acc.id === activeAcc.id ? " selected" : "");
    const av = document.createElement("span");
    av.className = "avatar-circle small";
    av.textContent = initialsFrom(acc.displayName, acc.email);

    const meta = document.createElement("div");
    meta.className = "pop-acc-meta";
    const strong = document.createElement("strong");
    strong.textContent = acc.displayName || acc.email;
    const sub = document.createElement("span");
    sub.textContent = acc.email || `${(acc.mountIds || []).length} ổ đĩa`;
    meta.append(strong, sub);

    const badge = pillClassForAccountStatus(acc.status);
    const pill = document.createElement("span");
    pill.className = `status-pill ${badge.cls}`;
    pill.textContent = badge.text;

    row.append(av, meta, pill);
    row.onclick = () => {
      state.selectedAccountId = acc.id;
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
}

function renderOAuthBanner() {
  const oauth = state.latest && (state.latest.oauth || state.latest.pkce);
  const box = el("oauth-live-banner");
  if (!oauth || oauth.status !== "pending") {
    if (oauth && oauth.status === "error" && oauth.error) {
      box.classList.remove("hidden");
      box.replaceChildren();
      const msg = document.createElement("span");
      msg.textContent = `Đăng nhập Microsoft chưa xong: ${oauth.error}`;
      const retryBtn = document.createElement("button");
      retryBtn.type = "button";
      retryBtn.className = "btn small primary";
      retryBtn.textContent = "Thử lại";
      retryBtn.onclick = () => startBrowserOAuth();
      box.append(msg, retryBtn);
      return;
    }
    box.classList.add("hidden");
    return;
  }

  box.classList.remove("hidden");
  box.replaceChildren();
  const txt = document.createElement("span");
  txt.textContent = oauth.browserOpened
    ? "Trình duyệt đã tự mở! Hãy chọn tài khoản Microsoft của bạn và bấm Chấp nhận để hoàn tất..."
    : "Vui lòng bấm liên kết bên cạnh để mở trình duyệt đăng nhập Microsoft:";

  const acts = document.createElement("div");
  acts.className = "row-gap";
  const a = document.createElement("a");
  a.href = oauth.authorizeUrl;
  a.target = "_blank";
  a.rel = "noopener noreferrer";
  a.className = "btn small primary";
  a.textContent = "Mở trình duyệt ngay";
  const cancelBtn = document.createElement("button");
  cancelBtn.type = "button";
  cancelBtn.className = "btn small";
  cancelBtn.textContent = "Hủy";
  cancelBtn.onclick = async () => {
    await apiFetch("/api/oauth/login/cancel", { method: "POST", body: "{}" });
    await refreshState();
  };
  acts.append(a, cancelBtn);
  box.append(txt, acts);
}

function renderHome() {
  const { summary, mounts } = state.latest;
  const heroIcon = el("hero-icon");
  heroIcon.className = `hero-badge ${summary.color || "gray"}`;
  if (summary.color === "green") {
    el("hero-title").textContent = "Đã cập nhật";
    el("hero-sub").textContent = "Tất cả ổ đĩa đang chạy mượt mà và sẵn sàng làm việc.";
  } else if (summary.color === "blue") {
    el("hero-title").textContent = "Đang đồng bộ";
    el("hero-sub").textContent = `Đang tải lên ${summary.uploading} tệp, chờ ${summary.queued} tệp.`;
  } else if (summary.color === "red") {
    el("hero-title").textContent = "Cần đăng nhập lại Microsoft";
    el("hero-sub").textContent = summary.reason || "Một ổ đĩa cần xác thực lại trên trình duyệt.";
  } else if (summary.color === "yellow") {
    el("hero-title").textContent = "Cần bạn chú ý";
    el("hero-sub").textContent = summary.reason || "Có tệp đang tạm dừng đồng bộ.";
  } else {
    el("hero-title").textContent = "Các ổ đĩa đang tạm tháo";
    el("hero-sub").textContent = "Bấm Bật ổ hoặc gắn thêm OneDrive / SharePoint mới.";
  }

  const q = state.searchQuery.trim().toLowerCase();
  const list = el("home-mounts-list");
  list.replaceChildren();
  const filtered = (mounts || []).filter((m) => {
    if (!q) return true;
    return [m.config.drive_letter, m.config.label, m.config.remote, m.config.account_email].some(
      (s) => s && s.toLowerCase().includes(q)
    );
  });

  if (filtered.length === 0) {
    const empty = document.createElement("p");
    empty.className = "muted";
    empty.textContent = q ? "Không tìm thấy ổ đĩa khớp từ khóa." : "Chưa có ổ đĩa nào được gắn. Bấm 'Gắn thêm ổ OneDrive / SharePoint' để bắt đầu.";
    list.append(empty);
  }

  for (const m of filtered) {
    const row = document.createElement("div");
    row.className = "drive-row";

    const info = document.createElement("div");
    info.className = "drive-info";
    const letter = document.createElement("span");
    letter.className = "drive-letter";
    letter.textContent = m.config.drive_letter;
    const meta = document.createElement("div");
    meta.className = "drive-meta";
    const strong = document.createElement("strong");
    strong.textContent = m.config.label || m.config.remote;
    const sub = document.createElement("small");
    const usedBytes = m.vfsStats && m.vfsStats.diskCache ? m.vfsStats.diskCache.bytesUsed : 0;
    const accLabel = m.config.account_email ? `${m.config.account_email} · ` : "";
    sub.textContent = `${accLabel}Cache ${formatBytes(usedBytes)}${m.needsRestart ? " · Cần khởi động lại ổ" : ""}`;
    meta.append(strong, sub);
    info.append(letter, meta);

    const acts = document.createElement("div");
    acts.className = "row-gap";

    const st = badgeForMountState(m);
    const pill = document.createElement("span");
    pill.className = `status-pill ${st.cls}`;
    pill.textContent = st.text;

    const btnOpen = document.createElement("button");
    btnOpen.type = "button";
    btnOpen.className = "btn small";
    btnOpen.textContent = `Mở ${m.config.drive_letter}`;
    btnOpen.disabled = m.state === "STOPPED";
    btnOpen.onclick = () => openDriveFolder(m.config.id);

    const btnToggle = document.createElement("button");
    btnToggle.type = "button";
    btnToggle.className = m.state === "STOPPED" ? "btn small primary" : "btn small";
    btnToggle.textContent = m.state === "STOPPED" ? "Bật ổ" : "Tạm tháo";
    btnToggle.onclick = () => toggleMount(m);

    const btnRemove = document.createElement("button");
    btnRemove.type = "button";
    btnRemove.className = "btn small danger";
    btnRemove.title = "Gỡ ổ khỏi máy (giữ nguyên dữ liệu trên mây)";
    btnRemove.textContent = "Gỡ";
    btnRemove.onclick = () => removeMountWithConfirm(m);

    acts.append(pill, btnOpen, btnToggle, btnRemove);
    row.append(info, acts);
    list.append(row);
  }

  // Right notice card
  const authMount = (mounts || []).find((m) => m.state === "NEEDS_AUTH");
  const pausedCount = summary.paused || 0;
  const nAct = el("notice-actions");
  nAct.replaceChildren();
  if (authMount) {
    el("notice-title").textContent = "Cần đăng nhập lại Microsoft";
    el("notice-desc").textContent = `Ổ ${authMount.config.drive_letter} (${authMount.config.label}) bị hết hạn phiên đăng nhập.`;
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn small primary";
    b.textContent = "Đăng nhập lại trên trình duyệt";
    b.onclick = () => startBrowserOAuth("", authMount.config.remote);
    nAct.append(b);
  } else if (pausedCount > 0) {
    el("notice-title").textContent = `Có ${pausedCount} tệp đang tạm dừng`;
    el("notice-desc").textContent = "Nhấn để xem nguyên nhân tiếng Việt và thử tải lên lại.";
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn small primary";
    b.textContent = "Mở danh sách Hoạt động";
    b.onclick = () => switchView("activity");
    nAct.append(b);
  } else {
    el("notice-title").textContent = "Bạn đã cập nhật xong!";
    el("notice-desc").textContent = "Mọi thay đổi trên X:, Y:... đều lưu tự động lên OneDrive & SharePoint.";
  }
}

function renderCloudExplorer() {
  const accounts = (state.latest && state.latest.accounts) || [];
  const sel = el("cloud-account-select");
  sel.replaceChildren();
  for (const acc of accounts) {
    const opt = document.createElement("option");
    opt.value = acc.id;
    opt.textContent = `${acc.displayName || acc.email}${acc.email ? ` (${acc.email})` : ""}`;
    sel.append(opt);
  }
  if (state.selectedAccountId) sel.value = state.selectedAccountId;

  const hasAccounts = accounts.length > 0;
  el("cloud-empty-state").classList.toggle("hidden", hasAccounts);
  el("cloud-explorer").classList.toggle("hidden", !hasAccounts);
  if (!hasAccounts) return;

  const acc = accounts.find((a) => a.id === sel.value) || accounts[0];
  if (!acc) return;

  const disc = state.discoveryByAccount[acc.id];
  const myList = el("cloud-mydrives-list");
  const sitesList = el("cloud-sites-list");

  if (!disc) {
    myList.replaceChildren();
    sitesList.replaceChildren();
    const p1 = document.createElement("p");
    p1.className = "muted";
    p1.textContent = "Đang tải danh sách OneDrive & SharePoint từ Microsoft...";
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
  const myDrives = disc.myDrives || [];
  if (myDrives.length === 0) {
    const p = document.createElement("p");
    p.className = "muted";
    p.textContent = "Không tìm thấy OneDrive nào trên tài khoản này.";
    myList.append(p);
  } else {
    for (const d of myDrives) {
      myList.append(buildDriveCatalogRow(acc, d, "OneDrive"));
    }
  }

  sitesList.replaceChildren();
  if (disc.resolvedSite) {
    sitesList.append(buildSiteCard(acc, disc.resolvedSite, disc.resolvedDrives || []));
  }
  const q = (state.searchQuery || "").trim().toLowerCase();
  const sites = (disc.sites || []).filter((s) => !q || (s.displayName || s.name || "").toLowerCase().includes(q));
  if (sites.length === 0 && !disc.resolvedSite) {
    const p = document.createElement("p");
    p.className = "muted";
    p.textContent = "Chưa thấy trang SharePoint nào trong mục tìm kiếm. Hãy dán link trang SharePoint vào ô phía trên để gắn trực tiếp.";
    sitesList.append(p);
  } else {
    for (const s of sites) {
      sitesList.append(buildSiteCard(acc, s, state.siteDrives[`${acc.id}|${s.id}`] || null));
    }
  }
}
renderCloudExplorer._loading = {};

function buildDriveCatalogRow(acc, drive, fallbackLabel) {
  const row = document.createElement("div");
  row.className = "lib-row";

  const left = document.createElement("div");
  left.className = "drive-meta";
  const strong = document.createElement("strong");
  strong.textContent = drive.siteName ? `${drive.siteName} — ${drive.name}` : (drive.name || fallbackLabel);
  const small = document.createElement("small");
  const qText = drive.quota && drive.quota.total > 0 ? `Đã dùng ${formatBytes(drive.quota.used)} / ${formatBytes(drive.quota.total)} · ` : "";
  small.textContent = `${qText}${drive.driveType === "documentLibrary" ? "Thư viện SharePoint" : "OneDrive"}`;
  left.append(strong, small);

  const right = document.createElement("div");
  right.className = "row-gap";
  if (drive.mountedDrive) {
    const pill = document.createElement("span");
    pill.className = "status-pill green";
    pill.textContent = `Đang gắn ở ${drive.mountedDrive}`;
    const openBtn = document.createElement("button");
    openBtn.type = "button";
    openBtn.className = "btn small";
    openBtn.textContent = `Mở ${drive.mountedDrive}`;
    openBtn.onclick = () => openDriveFolder(drive.mountId);
    right.append(pill, openBtn);
  } else {
    const attachBtn = document.createElement("button");
    attachBtn.type = "button";
    attachBtn.className = "btn small primary";
    attachBtn.textContent = "+ Gắn làm ổ đĩa";
    attachBtn.onclick = () => openAttachModal(acc, drive, "", "");
    right.append(attachBtn);
  }

  const folderBtn = document.createElement("button");
  folderBtn.type = "button";
  folderBtn.className = "btn small";
  folderBtn.textContent = "Chọn thư mục con";
  folderBtn.onclick = () => openFolderPicker(acc, drive);
  right.append(folderBtn);

  row.append(left, right);
  return row;
}

function buildSiteCard(acc, site, preloadedDrives) {
  const card = document.createElement("div");
  card.className = "site-card";

  const top = document.createElement("div");
  top.className = "row-between wrap";
  const info = document.createElement("div");
  info.className = "drive-meta";
  const title = document.createElement("strong");
  title.textContent = `${site.followed ? "★ " : ""}${site.displayName || site.name}`;
  const urlSub = document.createElement("small");
  urlSub.textContent = site.webUrl || site.description || "";
  info.append(title, urlSub);

  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "btn small";
  btn.textContent = preloadedDrives ? "Thu gọn" : "Xem thư viện tài liệu";
  top.append(info, btn);
  card.append(top);

  const libsBox = document.createElement("div");
  libsBox.className = "stack";
  if (preloadedDrives) {
    if (preloadedDrives.length === 0) {
      const p = document.createElement("p");
      p.className = "muted";
      p.textContent = "Trang SharePoint này không có thư viện tài liệu khả dụng.";
      libsBox.append(p);
    } else {
      for (const d of preloadedDrives) {
        libsBox.append(buildDriveCatalogRow(acc, d, site.displayName));
      }
    }
    card.append(libsBox);
  }

  btn.onclick = async () => {
    const key = `${acc.id}|${site.id}`;
    if (state.siteDrives[key]) {
      delete state.siteDrives[key];
      renderCloudExplorer();
      return;
    }
    btn.disabled = true;
    btn.textContent = "Đang tải...";
    try {
      const resp = await apiFetch(`/api/accounts/${encodeURIComponent(acc.id)}/sites/${encodeURIComponent(site.id)}/drives?siteName=${encodeURIComponent(site.displayName || site.name)}`);
      const data = await resp.json();
      state.siteDrives[key] = data.drives || [];
      renderCloudExplorer();
    } catch (e) {
      toast(e.message);
      btn.disabled = false;
      btn.textContent = "Xem thư viện tài liệu";
    }
  };
  return card;
}

function renderQueue() {
  const list = el("queue-list");
  list.replaceChildren();
  const mounts = (state.latest && state.latest.mounts) || [];
  const qSearch = state.searchQuery.trim().toLowerCase();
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
      retryBtn.textContent = "Đẩy lại ngay";
      retryBtn.disabled = Boolean(q.uploading);
      retryBtn.onclick = async () => {
        try {
          await apiFetch(`/api/queue/${encodeURIComponent(m.config.id)}/retry`, {
            method: "POST",
            body: JSON.stringify({ itemId: q.id, processSeq: m.processSeq, force: q.errorKind === "locked" || q.errorKind === "permanent" }),
          });
          toast("Đã xếp lịch tải lên lại.");
          await refreshState();
        } catch (e) { toast(e.message); }
      };
      top.append(name, retryBtn);

      const meta = document.createElement("p");
      meta.className = "muted";
      const badge = q.paused ? "TẠM DỪNG" : (q.uploading ? "ĐANG ĐẨY" : "ĐANG CHỜ");
      meta.textContent = `${badge} · ${formatBytes(q.size)} · Lần thử: ${q.tries} · ${explainErrorKind(q.errorKind)}`;
      card.append(top, meta);
      if (q.lastError) {
        const pre = document.createElement("pre");
        pre.className = "codebox muted";
        pre.textContent = q.lastError;
        card.append(pre);
      }
      list.append(card);
    }
  }

  if (count === 0) {
    const empty = document.createElement("div");
    empty.className = "card muted";
    empty.textContent = "Không có tệp nào đang chờ hoặc bị lỗi đồng bộ.";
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
    const lbl = document.createElement("strong");
    lbl.textContent = `[${m.config.drive_letter}] ${m.config.label || m.config.remote}`;
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "btn small";
    btn.textContent = "Mở trên web đám mây";
    btn.onclick = async () => {
      try {
        await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/open-web`, { method: "POST", body: "{}" });
      } catch (e) { toast(e.message); }
    };
    row.append(lbl, btn);
    box.append(row);
  }
}

async function openDriveFolder(mountId) {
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

async function removeMountWithConfirm(m) {
  if (!confirm(`Gỡ ổ ${m.config.drive_letter} (${m.config.label}) khỏi máy này?\n\nDữ liệu trên OneDrive / SharePoint vẫn giữ nguyên an toàn.`)) {
    return;
  }
  try {
    await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/remove`, {
      method: "POST",
      body: JSON.stringify({ force: false, deleteRemote: true, clearCache: true }),
    });
    toast(`Đã gỡ ổ ${m.config.drive_letter}`);
    state.discoveryByAccount = {};
    state.siteDrives = {};
    await refreshState();
  } catch (e) {
    if (confirm(`${e.message}\n\nBạn có muốn ép gỡ ổ này ngay không?`)) {
      await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/remove`, {
        method: "POST",
        body: JSON.stringify({ force: true, deleteRemote: true, clearCache: true }),
      });
      toast(`Đã gỡ ổ ${m.config.drive_letter}`);
      state.discoveryByAccount = {};
      await refreshState();
    }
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
    toast("Đã mở trình duyệt đăng nhập Microsoft...");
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
  renderCloudExplorer();
}

async function openAttachModal(acc, drive, rootFolderID, folderName) {
  state.attachContext = { acc, drive, rootFolderID };
  const sourceBase = drive.siteName ? `${drive.siteName} — ${drive.name}` : drive.name;
  el("attach-source-desc").textContent = folderName
    ? `Nguồn: ${sourceBase} / ${folderName} (${acc.email || acc.displayName})`
    : `Nguồn: ${sourceBase} (${acc.email || acc.displayName})`;
  el("attach-label").value = folderName || (drive.siteName ? `${drive.siteName} - ${drive.name}` : drive.name);
  el("attach-autostart").checked = true;

  const sel = el("attach-letter");
  sel.replaceChildren();
  try {
    const resp = await apiFetch("/api/drives/available");
    const data = await resp.json();
    const list = data.drives || [];
    for (const dl of list) {
      const opt = document.createElement("option");
      opt.value = dl;
      opt.textContent = dl;
      sel.append(opt);
    }
  } catch (e) {
    toast(e.message);
  }
  el("attach-modal").classList.remove("hidden");
}

async function openFolderPicker(acc, drive) {
  state.folderCtx = { acc, drive, stack: [{ id: "", name: drive.name || "Thư mục gốc" }] };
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
  loading.textContent = "Đang đọc thư mục...";
  list.append(loading);

  try {
    const resp = await apiFetch(`/api/accounts/${encodeURIComponent(ctx.acc.id)}/drives/${encodeURIComponent(ctx.drive.id)}/folders?parentId=${encodeURIComponent(cur.id)}`);
    const data = await resp.json();
    list.replaceChildren();
    const folders = data.folders || [];
    if (folders.length === 0) {
      const p = document.createElement("p");
      p.className = "muted";
      p.textContent = "Không có thư mục con nào bên trong.";
      list.append(p);
      return;
    }
    for (const f of folders) {
      const row = document.createElement("div");
      row.className = "folder-row";
      const left = document.createElement("button");
      left.type = "button";
      left.className = "link-btn";
      left.textContent = `📁 ${f.name} (${f.childCount})`;
      left.onclick = async () => {
        ctx.stack.push({ id: f.id, name: f.name });
        await refreshFolderPicker();
      };
      const mountBtn = document.createElement("button");
      mountBtn.type = "button";
      mountBtn.className = "btn small primary";
      mountBtn.textContent = "Gắn thư mục này";
      mountBtn.onclick = () => {
        el("folder-modal").classList.add("hidden");
        openAttachModal(ctx.acc, ctx.drive, f.id, f.name);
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
  for (const selId of ["oauth-mount", "cfg-mount", "log-mount"]) {
    const sel = el(selId);
    const prev = sel.value;
    sel.replaceChildren();
    for (const m of mounts) {
      const opt = document.createElement("option");
      opt.value = m.config.id;
      opt.textContent = `${m.config.drive_letter} — ${m.config.label || m.config.remote}`;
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
  el("cfg-version").textContent = `v${state.cfg.version}`;
  fillMountForm();
}

function fillMountForm() {
  if (!state.cfg || !state.cfg.mounts.length) return;
  const id = el("cfg-mount").value || state.cfg.mounts[0].id;
  const mc = state.cfg.mounts.find((x) => x.id === id);
  if (!mc) return;
  el("cfg-cache-size").value = mc.cache_max_size || "";
  el("cfg-cache-age").value = mc.cache_max_age || "";
  el("cfg-write-back").value = mc.write_back || "";
  el("cfg-max-tries").value = String(mc.write_back_max_tries || 0);
  el("cfg-tps").value = String(mc.tpslimit || 0);
  el("cfg-tps-burst").value = String(mc.tpslimit_burst || 0);
  el("cfg-enabled").checked = Boolean(mc.enabled);
  el("cfg-recycle").checked = Boolean(mc.recycle_bin);
  el("cfg-recycle").disabled = !state.supportedFlags["--vfs-recycle-bin"];
  el("cfg-bom").checked = Boolean(mc.log_utf8_bom);
  el("cfg-bom").disabled = !state.supportedFlags["--log-file-utf8-bom"];
}

function readMountFormIntoConfig() {
  const copy = structuredClone(state.cfg);
  const id = el("cfg-mount").value;
  const mc = copy.mounts.find((x) => x.id === id);
  if (!mc) return copy;
  mc.cache_max_size = el("cfg-cache-size").value.trim();
  mc.cache_max_age = el("cfg-cache-age").value.trim();
  mc.write_back = el("cfg-write-back").value.trim();
  mc.write_back_max_tries = Number(el("cfg-max-tries").value || 0);
  mc.tpslimit = Number(el("cfg-tps").value || 0);
  mc.tpslimit_burst = Number(el("cfg-tps-burst").value || 0);
  mc.enabled = el("cfg-enabled").checked;
  mc.recycle_bin = el("cfg-recycle").checked;
  mc.log_utf8_bom = el("cfg-bom").checked;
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

async function beginAutoPairing() {
  if (state.pairTimer) clearInterval(state.pairTimer);
  const resp = await fetch("/api/session/start", { method: "POST" });
  if (!resp.ok) throw new Error(await resp.text());
  const data = await resp.json();
  state.pairingId = data.pairingId;
  el("pair-code").textContent = data.code;
  el("btn-pair-claim").disabled = false;
  el("pair-status").textContent = "Đã bật hộp thoại xác nhận ở System Tray — hãy bấm Yes để vào ngay.";

  let attempts = 0;
  state.pairTimer = setInterval(async () => {
    attempts++;
    if (attempts > 55) {
      clearInterval(state.pairTimer);
      state.pairTimer = null;
      el("pair-status").textContent = "Mã xác nhận đã hết hạn 30 giây. Bấm 'Gửi lại yêu cầu ghép phiên' để lấy mã mới.";
      return;
    }
    try {
      const r = await claimPairingOnce();
      if (!r.ok && r.status === 410) {
        clearInterval(state.pairTimer);
        state.pairTimer = null;
      }
    } catch { /* wait next poll */ }
  }, 600);
}

async function bootstrapAuth() {
  if (loadSessionLocal()) {
    try {
      await refreshState();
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
el("btn-cloud-add-account").onclick = () => startBrowserOAuth();
el("btn-empty-oauth").onclick = () => startBrowserOAuth();
el("btn-quick-add-acc").onclick = () => {
  switchView("cloud");
  startBrowserOAuth();
};
el("btn-quick-attach").onclick = () => switchView("cloud");
el("btn-quick-wintrash").onclick = async () => {
  try { await apiFetch("/api/trash/open", { method: "POST", body: JSON.stringify({ target: "windows" }) }); } catch (e) { toast(e.message); }
};
el("btn-open-wintrash").onclick = el("btn-quick-wintrash").onclick;
el("btn-quick-web").onclick = async () => {
  const mounts = (state.latest && state.latest.mounts) || [];
  if (mounts.length === 0) {
    toast("Chưa có ổ đĩa nào được gắn.");
    return;
  }
  try { await apiFetch(`/api/mounts/${encodeURIComponent(mounts[0].config.id)}/open-web`, { method: "POST", body: "{}" }); } catch (e) { toast(e.message); }
};
el("btn-pop-manage-web").onclick = el("btn-quick-web").onclick;

el("btn-popover-disconnect").onclick = async () => {
  const accounts = (state.latest && state.latest.accounts) || [];
  const acc = accounts.find((a) => a.id === state.selectedAccountId) || accounts[0];
  if (!acc) return;
  if (!confirm(`Ngắt kết nối tài khoản ${acc.email || acc.displayName}?\n\nCác ổ đĩa gắn từ tài khoản này sẽ được tháo khỏi máy (dữ liệu trên cloud vẫn giữ nguyên).`)) {
    return;
  }
  el("account-popover").classList.add("hidden");
  try {
    await apiFetch(`/api/accounts/${encodeURIComponent(acc.id)}/disconnect`, { method: "POST", body: JSON.stringify({ force: false }) });
    delete state.discoveryByAccount[acc.id];
    toast("Đã ngắt kết nối tài khoản.");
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
    toast("Đã làm mới trạng thái ổ đĩa & tài khoản.");
  } catch (e) { toast(e.message); }
};

el("btn-open-drive-menu").onclick = (e) => {
  e.stopPropagation();
  const mounts = ((state.latest && state.latest.mounts) || []).filter((m) => m.state !== "STOPPED");
  if (mounts.length === 0) {
    toast("Chưa có ổ đĩa nào đang bật.");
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
    b.textContent = `📁 ${m.config.drive_letter}\\ — ${m.config.label || m.config.remote}`;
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
  state.selectedAccountId = e.target.value;
  renderAccountChrome();
  renderCloudExplorer();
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
el("btn-attach-confirm").onclick = async () => {
  const ctx = state.attachContext;
  if (!ctx) return;
  const btn = el("btn-attach-confirm");
  btn.disabled = true;
  btn.textContent = "Đang gắn ổ...";
  try {
    const resp = await apiFetch("/api/mounts/attach", {
      method: "POST",
      body: JSON.stringify({
        accountId: ctx.acc.id,
        label: el("attach-label").value.trim(),
        driveLetter: el("attach-letter").value,
        driveId: ctx.drive.id,
        driveType: ctx.drive.driveType,
        rootFolderId: ctx.rootFolderID || "",
        webUrl: ctx.drive.webUrl || "",
        enabled: el("attach-autostart").checked,
      }),
    });
    const out = await resp.json();
    el("attach-modal").classList.add("hidden");
    delete state.discoveryByAccount[ctx.acc.id];
    state.siteDrives = {};
    await refreshState();
    switchView("home");
    toast(`Đã gắn ổ ${out.mount.config.drive_letter}\\ thành công!`);
  } catch (e) {
    toast(e.message);
  } finally {
    btn.disabled = false;
    btn.textContent = "Gắn ổ đĩa ngay";
  }
};

el("btn-folder-close").onclick = () => el("folder-modal").classList.add("hidden");
el("btn-folder-cancel").onclick = () => el("folder-modal").classList.add("hidden");
el("btn-folder-mount-cur").onclick = () => {
  const ctx = state.folderCtx;
  if (!ctx) return;
  const cur = ctx.stack[ctx.stack.length - 1];
  el("folder-modal").classList.add("hidden");
  openAttachModal(ctx.acc, ctx.drive, cur.id, ctx.stack.length > 1 ? cur.name : "");
};

function openSettingsModal() {
  el("settings-modal").classList.remove("hidden");
  if (state.sessionToken) loadConfigForm().catch(() => {});
}
el("btn-open-settings").onclick = openSettingsModal;
el("btn-quick-settings").onclick = openSettingsModal;
el("btn-settings-close").onclick = () => el("settings-modal").classList.add("hidden");

el("btn-pair-start").onclick = () => beginAutoPairing().catch((e) => toast(e.message));
el("btn-pair-claim").onclick = async () => {
  try {
    const r = await claimPairingOnce();
    if (!r.ok) el("pair-status").textContent = r.text;
  } catch (e) { el("pair-status").textContent = e.message; }
};

el("btn-quit").onclick = async () => {
  try {
    await apiFetch("/api/app/quit", { method: "POST", body: JSON.stringify({ force: false }) });
    toast("Đang thoát êm toàn bộ ổ đĩa...");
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
      toast(`${m.config.drive_letter}: thử lại ${r.retried}, bỏ qua ${r.skipped}`);
    } catch (e) { toast(e.message); }
  }
  await refreshState();
};

el("btn-pkce-start").onclick = async () => {
  try {
    const resp = await apiFetch("/api/oauth/login/start", {
      method: "POST",
      body: JSON.stringify({
        mode: "pkce",
        remote: el("oauth-mount").value,
        clientId: el("oauth-client-id").value.trim(),
        minimalScopes: el("oauth-minimal").checked,
      }),
    });
    const data = await resp.json();
    const box = el("pkce-result");
    box.replaceChildren();
    const a = document.createElement("a");
    a.href = data.authorizeUrl;
    a.target = "_blank";
    a.rel = "noopener noreferrer";
    a.textContent = "Mở trang đăng nhập Microsoft (PKCE S256)";
    box.append(a);
  } catch (e) { toast(e.message); }
};

el("cfg-mount").onchange = fillMountForm;
el("btn-cfg-dryrun").onclick = async () => {
  try {
    const updated = readMountFormIntoConfig();
    const resp = await apiFetch("/api/config", {
      method: "PUT",
      body: JSON.stringify({ expectedVersion: state.cfg.version, config: updated, dryRun: true }),
    });
    const data = await resp.json();
    el("cfg-preview").textContent = JSON.stringify(data.args, null, 2);
  } catch (e) { toast(e.message); }
};
el("btn-cfg-save").onclick = async () => {
  try {
    const updated = readMountFormIntoConfig();
    const resp = await apiFetch("/api/config", {
      method: "PUT",
      body: JSON.stringify({ expectedVersion: state.cfg.version, config: updated, dryRun: false }),
    });
    const data = await resp.json();
    state.cfg = data.config;
    el("cfg-version").textContent = `v${state.cfg.version}`;
    toast("Đã lưu cấu hình an toàn.");
  } catch (e) { toast(e.message); }
};
el("btn-bench-refresh").onclick = async () => {
  try {
    const id = el("cfg-mount").value;
    const resp = await apiFetch(`/api/mounts/${encodeURIComponent(id)}/bench-delta`, { method: "POST", body: "{}" });
    const data = await resp.json();
    el("cfg-preview").textContent = `Bench vfs/refresh (${data.mountId}, delta=${data.deltaFlag}): ${data.elapsedMs} ms | Dirs: ${data.beforeDirs}->${data.afterDirs}, Files: ${data.beforeFiles}->${data.afterFiles}`;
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
    el("log-lines").textContent = (data.lines || []).join("\n") || "(Không có dòng khớp)";
  } catch (e) { toast(e.message); }
};
el("btn-log-zip").onclick = async () => {
  try {
    const resp = await apiFetch("/api/logs/export", { method: "POST", body: "{}" });
    const blob = await resp.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "rclone-winmgr-diagnostics.zip";
    a.click();
    URL.revokeObjectURL(url);
  } catch (e) { toast(e.message); }
};

window.addEventListener("beforeunload", () => {
  if (state.eventSource) state.eventSource.close();
  if (state.pairTimer) clearInterval(state.pairTimer);
});

bootstrapAuth().catch((e) => {
  el("pair-status").textContent = e.message;
});
