const state = {
  sessionToken: "",
  csrfToken: "",
  pairingId: "",
  eventSource: null,
  latest: null,
  cfg: null,
  supportedFlags: {},
};

const el = (id) => document.getElementById(id);

function toast(msg) {
  const box = el("toast");
  box.textContent = msg;
  box.classList.remove("hidden");
  setTimeout(() => box.classList.add("hidden"), 4000);
}

function makeReqId() {
  if (crypto && crypto.randomUUID) return crypto.randomUUID();
  return String(Date.now()) + "-" + Math.random().toString(16).slice(2);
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
  const resp = await fetch(path, {
    credentials: "same-origin",
    ...opts,
    headers,
  });
  if (resp.status === 401) {
    disconnectSession();
    throw new Error("Phiên điều khiển đã hết hạn. Vui lòng ghép lại từ Tray.");
  }
  if (!resp.ok) {
    const text = await resp.text();
    throw new Error(text.trim() || `HTTP ${resp.status}`);
  }
  return resp;
}

function disconnectSession() {
  state.sessionToken = "";
  state.csrfToken = "";
  if (state.eventSource) {
    state.eventSource.close();
    state.eventSource = null;
  }
  el("pairing-panel").classList.remove("hidden");
  el("app-main").classList.add("hidden");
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

async function refreshState() {
  const resp = await apiFetch("/api/state");
  const data = await resp.json();
  state.latest = data;
  state.supportedFlags = data.supportedFlags || {};
  renderAll();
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
  return `${val.toFixed(1)} ${units[idx]}`;
}

function explainErrorKind(kind) {
  switch (kind) {
    case "locked": return "Tệp đang bị khóa (423). Kiểm tra người đang mở rồi thử lại.";
    case "auth": return "Lỗi xác thực (401/403). Mở tab OAuth để đăng nhập lại.";
    case "permanent": return "Lỗi tên/đường dẫn/xung đột (400/409). Mở thư mục để kiểm tra.";
    case "transient": return "Lỗi mạng hoặc dịch vụ tạm thời (429/5xx).";
    default: return "Chưa phân loại lỗi.";
  }
}

function renderAll() {
  if (!state.latest) return;
  const { summary, mounts } = state.latest;
  el("status-dot").className = `dot ${summary.color || "gray"}`;
  el("summary-label").textContent = summary.reason ? `${summary.label} — ${summary.reason}` : summary.label;
  el("stat-queue").textContent = `Đang đẩy: ${summary.uploading} · Chờ: ${summary.queued} · Tạm dừng: ${summary.paused}`;
  el("queue-badge").textContent = String((summary.uploading || 0) + (summary.queued || 0) + (summary.paused || 0));

  const speeds = (mounts || []).map((m) => (m.coreStats ? m.coreStats.speed : 0)).filter((s) => s > 0);
  el("stat-speed").textContent = speeds.length > 0
    ? `Tốc độ TB: ${formatBytes(speeds.reduce((a, b) => a + b, 0))}/s`
    : "Tốc độ TB: Chưa đo";

  renderMounts(mounts || []);
  renderQueue(mounts || []);
  syncSelectors(mounts || []);
}

function renderMounts(mounts) {
  const container = el("mounts-list");
  container.replaceChildren();
  for (const m of mounts) {
    const card = document.createElement("div");
    card.className = "card stack";

    const head = document.createElement("div");
    head.className = "row-between";
    const title = document.createElement("strong");
    title.textContent = `[${m.config.drive_letter}] ${m.config.label || m.config.id} (${m.config.remote})`;
    const toggleBtn = document.createElement("button");
    toggleBtn.type = "button";
    toggleBtn.className = m.state === "STOPPED" ? "btn small primary" : "btn small";
    toggleBtn.textContent = m.state === "STOPPED" ? "Bật ổ" : "Dừng êm";
    toggleBtn.onclick = async () => {
      try {
        await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/toggle`, {
          method: "POST",
          body: JSON.stringify({ enabled: m.state === "STOPPED", force: false }),
        });
        await refreshState();
      } catch (e) { toast(e.message); }
    };
    head.append(title, toggleBtn);

    const statusLine = document.createElement("p");
    statusLine.className = "muted";
    const staleTag = m.stale ? " [Dữ liệu cũ]" : "";
    statusLine.textContent = `Trạng thái: ${m.state}${staleTag} (${m.checkScope || "read-only"}, ${m.latencyMs || 0}ms)${m.reason ? " — " + m.reason : ""}`;

    const usedBytes = m.vfsStats && m.vfsStats.diskCache ? m.vfsStats.diskCache.bytesUsed : 0;
    const cacheInfo = document.createElement("p");
    cacheInfo.className = "muted";
    cacheInfo.textContent = `Cache VFS: ${formatBytes(usedBytes)}${m.config.cache_max_size ? " / " + m.config.cache_max_size : ""}`;

    const actions = document.createElement("div");
    actions.className = "row-gap";

    const btnOpen = document.createElement("button");
    btnOpen.type = "button";
    btnOpen.className = "btn small";
    btnOpen.textContent = `Mở ${m.config.drive_letter}\\`;
    btnOpen.onclick = async () => {
      try {
        await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/open`, { method: "POST", body: "{}" });
      } catch (e) { toast(e.message); }
    };

    const btnRefresh = document.createElement("button");
    btnRefresh.type = "button";
    btnRefresh.className = "btn small";
    btnRefresh.textContent = "Làm mới Cache";
    btnRefresh.onclick = async () => {
      try {
        await apiFetch(`/api/mounts/${encodeURIComponent(m.config.id)}/refresh`, { method: "POST", body: JSON.stringify({ dir: "", recursive: false }) });
        toast(`Đã làm mới cache ${m.config.drive_letter}`);
      } catch (e) { toast(e.message); }
    };

    actions.append(btnOpen, btnRefresh);
    card.append(head, statusLine, cacheInfo, actions);
    container.append(card);
  }
}

function renderQueue(mounts) {
  const list = el("queue-list");
  list.replaceChildren();
  let totalItems = 0;
  for (const m of mounts) {
    for (const q of (m.queue || [])) {
      totalItems++;
      const card = document.createElement("div");
      card.className = "card stack";

      const top = document.createElement("div");
      top.className = "row-between";
      const name = document.createElement("strong");
      name.textContent = `[${m.config.drive_letter}] ${q.name}`;
      const retryBtn = document.createElement("button");
      retryBtn.type = "button";
      retryBtn.className = "btn small";
      retryBtn.textContent = "Đẩy lại ngay";
      retryBtn.disabled = Boolean(q.uploading);
      retryBtn.onclick = async () => {
        try {
          await apiFetch(`/api/queue/${encodeURIComponent(m.config.id)}/retry`, {
            method: "POST",
            body: JSON.stringify({ itemId: q.id, processSeq: m.processSeq, force: q.errorKind === "locked" || q.errorKind === "permanent" }),
          });
          toast("Đã xếp lịch thử lại 1 lần");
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
        const errBox = document.createElement("pre");
        errBox.className = "codebox muted";
        errBox.textContent = q.lastError;
        card.append(errBox);
      }
      list.append(card);
    }
  }
  if (totalItems === 0) {
    const empty = document.createElement("div");
    empty.className = "card muted";
    empty.textContent = "Hàng đợi trống.";
    list.append(empty);
  }
}

function syncSelectors(mounts) {
  for (const selId of ["oauth-mount", "cfg-mount", "log-mount"]) {
    const sel = el(selId);
    const prev = sel.value;
    if (sel.options.length !== mounts.length) {
      sel.replaceChildren();
      for (const m of mounts) {
        const opt = document.createElement("option");
        opt.value = m.config.id;
        opt.textContent = `${m.config.drive_letter} — ${m.config.label || m.config.remote}`;
        sel.append(opt);
      }
      if (prev) sel.value = prev;
    }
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
  if (!state.cfg) return;
  const id = el("cfg-mount").value || (state.cfg.mounts[0] && state.cfg.mounts[0].id);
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

document.querySelectorAll(".tab").forEach((btn) => {
  btn.onclick = () => {
    document.querySelectorAll(".tab").forEach((b) => {
      b.classList.remove("active");
      b.setAttribute("aria-selected", "false");
    });
    document.querySelectorAll(".tab-panel").forEach((p) => p.classList.remove("active"));
    btn.classList.add("active");
    btn.setAttribute("aria-selected", "true");
    el(`tab-${btn.dataset.tab}`).classList.add("active");
    if (btn.dataset.tab === "config" && state.sessionToken) loadConfigForm().catch(() => {});
  };
});

el("btn-theme").onclick = () => {
  const cur = document.documentElement.getAttribute("data-theme");
  document.documentElement.setAttribute("data-theme", cur === "dark" ? "light" : "dark");
};

el("btn-pair-start").onclick = async () => {
  try {
    const resp = await fetch("/api/session/start", { method: "POST" });
    if (!resp.ok) throw new Error(await resp.text());
    const data = await resp.json();
    state.pairingId = data.pairingId;
    el("pair-code").textContent = data.code;
    el("btn-pair-claim").disabled = false;
    el("pair-status").textContent = "Đã gửi yêu cầu tới System Tray. Bấm Yes trên hộp thoại Tray rồi bấm Hoàn tất kết nối.";
  } catch (e) { toast(e.message); }
};

el("btn-pair-claim").onclick = async () => {
  try {
    const resp = await fetch("/api/session/claim", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ pairingId: state.pairingId }),
    });
    if (!resp.ok) throw new Error(await resp.text());
    const data = await resp.json();
    state.sessionToken = data.sessionToken;
    state.csrfToken = data.csrfToken;
    el("pairing-panel").classList.add("hidden");
    el("app-main").classList.remove("hidden");
    connectSSE();
    await refreshState();
  } catch (e) { el("pair-status").textContent = e.message; }
};

el("btn-quit").onclick = async () => {
  try {
    await apiFetch("/api/app/quit", { method: "POST", body: JSON.stringify({ force: false }) });
    toast("Đang thoát êm toàn bộ ổ đĩa...");
  } catch (e) { toast(e.message); }
};

el("btn-retry-all").onclick = async () => {
  if (!state.latest || !state.latest.mounts) return;
  for (const m of state.latest.mounts) {
    try {
      const resp = await apiFetch(`/api/queue/${encodeURIComponent(m.config.id)}/retry-all`, {
        method: "POST",
        body: JSON.stringify({ processSeq: m.processSeq }),
      });
      const r = await resp.json();
      toast(`${m.config.drive_letter}: đã xếp lại ${r.retried}, bỏ qua ${r.skipped}`);
    } catch (e) { toast(e.message); }
  }
  await refreshState();
};

el("btn-pkce-start").onclick = async () => {
  try {
    const resp = await apiFetch("/api/auth/pkce/start", {
      method: "POST",
      body: JSON.stringify({
        mountId: el("oauth-mount").value,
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
    toast("Đã lưu cấu hình an toàn. Khởi động lại ổ nếu có thay đổi cờ.");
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

el("btn-open-wintrash").onclick = async () => {
  try {
    await apiFetch("/api/trash/open", { method: "POST", body: JSON.stringify({ target: "windows" }) });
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
});
