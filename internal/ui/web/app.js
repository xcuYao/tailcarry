(() => {
  const TOKEN = window.__TSDROP_TOKEN__ || "";
  const state = {
    self: null,
    peers: [],
    selected: null,
    history: [],
    unread: {},
    transfers: new Map(),
  };

  const $ = (id) => document.getElementById(id);
  const peerListEl = $("peer-list");
  const timelineEl = $("timeline");
  const transfersEl = $("transfers");
  const msgInput = $("msg-input");
  const btnSend = $("btn-send");
  const dropzone = $("dropzone");
  const fileInput = $("file-input");

  function fmtSize(n) {
    if (n == null || n < 0) return "";
    const units = ["B", "KB", "MB", "GB", "TB"];
    let i = 0, v = n;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return (i === 0 ? v : v.toFixed(v >= 10 ? 1 : 2)) + " " + units[i];
  }

  function fmtTime(iso) {
    const d = new Date(iso);
    return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  }

  let toastTimer = null;
  function showToast(msg) {
    const el = $("toast");
    el.textContent = msg;
    el.classList.remove("hidden");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.add("hidden"), 3500);
  }

  async function api(path, opts = {}) {
    const headers = Object.assign({}, opts.headers || {});
    if (opts.method && opts.method !== "GET") {
      headers["X-Tsdrop-Token"] = TOKEN;
    }
    const resp = await fetch(path, Object.assign({}, opts, { headers }));
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
    return data;
  }

  function peerStatus(p) {
    if (p.ready) return { cls: "ready", label: "TailCarry 就绪" };
    if (p.online) return { cls: "online", label: "在线 · 未运行 TailCarry" };
    return { cls: "offline", label: "离线" };
  }

  function renderPeers() {
    peerListEl.innerHTML = "";
    if (!state.peers.length) {
      peerListEl.innerHTML = `<div class="empty-state" style="padding:16px">没有其他设备</div>`;
      return;
    }
    for (const p of state.peers) {
      const st = peerStatus(p);
      const item = document.createElement("div");
      item.className = "peer-item" + (state.selected === p.name ? " active" : "");
      item.onclick = () => selectPeer(p.name);

      const dot = document.createElement("span");
      dot.className = "dot " + st.cls;

      const meta = document.createElement("div");
      meta.className = "peer-meta";
      const name = document.createElement("div");
      name.className = "peer-name";
      name.textContent = p.name;
      const detail = document.createElement("div");
      detail.className = "peer-detail";
      detail.textContent = `${p.os || "unknown"} · ${(p.ips && p.ips[0]) || ""}`;
      meta.append(name, detail);

      item.append(dot, meta);

      const count = state.unread[p.name] || 0;
      if (count > 0) {
        const badge = document.createElement("span");
        badge.className = "unread";
        badge.textContent = count > 99 ? "99+" : String(count);
        item.append(badge);
      }
      peerListEl.append(item);
    }
  }

  function renderHeader() {
    const p = state.peers.find((x) => x.name === state.selected);
    const badge = $("peer-status-badge");
    if (!p) {
      $("peer-title").textContent = "请选择左侧设备";
      $("peer-sub").textContent = "同一 Tailnet 内点对点加密传输文件与消息";
      badge.classList.add("hidden");
      msgInput.disabled = true;
      btnSend.disabled = true;
      return;
    }
    const st = peerStatus(p);
    $("peer-title").textContent = p.name;
    $("peer-sub").textContent = `${p.os || "unknown"} · ${(p.ips && p.ips[0]) || ""} · ${p.dnsName || ""}`;
    badge.className = "badge " + st.cls;
    badge.textContent = st.label;
    msgInput.disabled = false;
    btnSend.disabled = false;
  }

  function renderTimeline() {
    if (!state.selected) {
      timelineEl.innerHTML = `<div class="empty-state">从左侧选择一台设备，即可发送文字消息或拖拽文件。</div>`;
      return;
    }
    const items = state.history.filter((e) => e.peer === state.selected);
    timelineEl.innerHTML = "";
    if (!items.length) {
      timelineEl.innerHTML = `<div class="empty-state">暂无与 ${state.selected} 的收发记录</div>`;
      return;
    }
    for (const e of items) {
      const row = document.createElement("div");
      row.className = "msg-row " + (e.dir === "out" ? "out" : "in");

      const bubble = document.createElement("div");
      bubble.className = "bubble";
      if (e.kind === "file") {
        const card = document.createElement("div");
        card.className = "file-card";
        const title = document.createElement("div");
        title.className = "file-title";
        title.textContent = "📄 " + (e.savedAs || e.fileName || "file");
        const meta = document.createElement("div");
        meta.className = "file-meta";
        const parts = [];
        if (e.size != null) parts.push(fmtSize(e.size));
        if (e.sha256) parts.push("sha256:" + e.sha256.slice(0, 8));
        if (e.error) parts.push("失败: " + e.error);
        else parts.push(e.dir === "out" ? "已发送 ✓" : "已保存到收件箱 ✓");
        meta.textContent = parts.join(" · ");
        card.append(title, meta);
        bubble.append(card);
      } else {
        bubble.textContent = e.text || "";
      }

      const t = document.createElement("div");
      t.className = "msg-time";
      t.textContent = fmtTime(e.time);

      row.append(bubble, t);
      timelineEl.append(row);
    }
    timelineEl.scrollTop = timelineEl.scrollHeight;
  }

  function renderTransfers() {
    if (state.transfers.size === 0) {
      transfersEl.classList.add("hidden");
      transfersEl.innerHTML = "";
      return;
    }
    transfersEl.classList.remove("hidden");
    transfersEl.innerHTML = "";
    for (const tr of state.transfers.values()) {
      const pct = tr.total > 0 ? Math.min(100, Math.round((tr.sent / tr.total) * 100)) : 0;
      const div = document.createElement("div");
      div.className = "transfer-item";
      const head = document.createElement("div");
      head.className = "transfer-head";
      const left = document.createElement("span");
      left.textContent = `发送给 ${tr.peer}：${tr.fileName}`;
      const right = document.createElement("span");
      right.textContent = tr.error ? `失败: ${tr.error}` : `${fmtSize(tr.sent)} / ${fmtSize(tr.total)} (${pct}%)`;
      head.append(left, right);
      const bar = document.createElement("div");
      bar.className = "progress-bar";
      const fill = document.createElement("div");
      fill.className = "progress-fill";
      fill.style.width = pct + "%";
      bar.append(fill);
      div.append(head, bar);
      transfersEl.append(div);
    }
  }

  function selectPeer(name) {
    state.selected = name;
    state.unread[name] = 0;
    renderPeers();
    renderHeader();
    renderTimeline();
    msgInput.focus();
  }

  async function refreshPeers() {
    try {
      const data = await api("/ui/peers");
      state.self = data.self;
      state.peers = data.peers || [];
      $("version").textContent = data.version ? "v" + data.version : "";
      $("self-info").textContent = `${data.self.name} · ${(data.self.ips && data.self.ips[0]) || ""}`;
      $("inbox-path").textContent = "收件箱: " + (data.inbox || "");
      $("inbox-path").title = data.inbox || "";
      if (!state.selected && state.peers.length) {
        state.selected = state.peers[0].name;
      }
      renderPeers();
      renderHeader();
      renderTimeline();
    } catch (err) {
      $("self-info").textContent = "Tailscale 未就绪：" + err.message;
      showToast("刷新设备失败：" + err.message);
    }
  }

  async function loadHistory() {
    try {
      const data = await api("/ui/history?limit=300");
      state.history = data.items || [];
      renderTimeline();
    } catch (err) {
      showToast("加载历史失败：" + err.message);
    }
  }

  async function sendFiles(files) {
    if (!state.selected) {
      showToast("请先选择一台目标设备");
      return;
    }
    const target = state.selected;
    for (const file of files) {
      const id = Math.random().toString(36).slice(2, 10);
      state.transfers.set(id, { id, peer: target, fileName: file.name, sent: 0, total: file.size });
      renderTransfers();

      const fd = new FormData();
      // Keep peer/size/id BEFORE file so server streams without buffering.
      fd.append("peer", target);
      fd.append("size", String(file.size));
      fd.append("id", id);
      fd.append("file", file, file.name);

      try {
        await api("/ui/send/file", { method: "POST", body: fd });
        showToast(`已发送 ${file.name} 给 ${target}`);
      } catch (err) {
        showToast(`发送 ${file.name} 失败：${err.message}`);
      } finally {
        state.transfers.delete(id);
        renderTransfers();
      }
    }
  }

  async function sendMessage(text) {
    if (!state.selected || !text.trim()) return;
    btnSend.disabled = true;
    try {
      await api("/ui/send/message", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ peer: state.selected, text }),
      });
      msgInput.value = "";
    } catch (err) {
      showToast("发送消息失败：" + err.message);
    } finally {
      btnSend.disabled = false;
      msgInput.focus();
    }
  }

  function connectSSE() {
    const es = new EventSource("/ui/events");
    es.addEventListener("item", (ev) => {
      const item = JSON.parse(ev.data);
      if (!state.history.some((x) => x.id === item.id)) {
        state.history.push(item);
      }
      if (item.dir === "in") {
        if (item.peer !== state.selected) {
          state.unread[item.peer] = (state.unread[item.peer] || 0) + 1;
          renderPeers();
        }
        const summary = item.kind === "file"
          ? `收到 ${item.peer} 发来的文件：${item.savedAs || item.fileName}`
          : `${item.peer}：${item.text}`;
        showToast(summary);
        if ("Notification" in window && Notification.permission === "granted") {
          new Notification("TailCarry", { body: summary });
        }
      }
      if (item.peer === state.selected) {
        renderTimeline();
      }
    });
    es.addEventListener("progress", (ev) => {
      const p = JSON.parse(ev.data);
      if (p.done) {
        state.transfers.delete(p.id);
      } else {
        state.transfers.set(p.id, p);
      }
      renderTransfers();
    });
    es.onerror = () => {
      es.close();
      setTimeout(connectSSE, 3000);
    };
  }

  $("btn-refresh").onclick = refreshPeers;
  $("btn-inbox").onclick = async () => {
    try { await api("/ui/open-inbox", { method: "POST" }); }
    catch (err) { showToast("打开收件箱失败：" + err.message); }
  };
  $("btn-pick").onclick = () => fileInput.click();
  fileInput.onchange = () => {
    if (fileInput.files.length) sendFiles(Array.from(fileInput.files));
    fileInput.value = "";
  };

  dropzone.addEventListener("dragover", (e) => { e.preventDefault(); dropzone.classList.add("dragover"); });
  dropzone.addEventListener("dragleave", () => dropzone.classList.remove("dragover"));
  dropzone.addEventListener("drop", (e) => {
    e.preventDefault();
    dropzone.classList.remove("dragover");
    if (e.dataTransfer.files.length) sendFiles(Array.from(e.dataTransfer.files));
  });

  $("msg-form").onsubmit = (e) => {
    e.preventDefault();
    sendMessage(msgInput.value);
  };
  msgInput.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      sendMessage(msgInput.value);
    }
  });

  if ("Notification" in window && Notification.permission === "default") {
    Notification.requestPermission().catch(() => {});
  }

  refreshPeers();
  loadHistory();
  connectSSE();
  setInterval(refreshPeers, 30000);
})();
