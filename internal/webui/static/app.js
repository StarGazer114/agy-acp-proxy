(function () {
  // Clean up any legacy plaintext API key from localStorage.
  try { localStorage.removeItem("agy_acp_api_key"); } catch (_) {}

  const THEME_KEY = "agy_acp_theme";
  const VIEW_TITLES = {
    overview: "总览",
    accounts: "账号管理",
    sessions: "会话与分支",
    models: "模型与接入",
    settings: "设置与安全",
  };

  let timerId = null;
  let lastDashboard = null;
  let lastAccountsData = null;
  let accountsLoaded = false;
  let activeLoginFlowId = "";
  let configLoaded = false;
  let savedConfigSnapshot = "";
  let apiKeyConfigured = true;
  let timeFilter = { mode: "24h", startDate: "", endDate: "" };
  const expandedSessionGroups = new Set();

  let liveEventSource = null;
  let liveReconnectTimer = null;
  let liveReconnectDelayMs = 1000;
  let liveSessionsState = [];
  let liveTickTimer = null;
  let liveStreamConnected = false;

  const $ = (id) => document.getElementById(id);

  // ---------- Helpers ----------
  function showToast(msg, isError) {
    const el = $("toast");
    el.textContent = msg;
    el.style.outline = isError ? "1px solid var(--red)" : "none";
    el.classList.remove("hidden");
    clearTimeout(el._hideTimer);
    el._hideTimer = setTimeout(() => el.classList.add("hidden"), 2800);
  }

  function esc(s) {
    return String(s == null ? "" : s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function pad2(n) { return String(n).padStart(2, "0"); }

  function fmtNum(n) { return Number(n || 0).toLocaleString("en-US"); }

  function fmtCompact(n) {
    const v = Number(n || 0);
    if (v >= 1e6) return (v / 1e6).toFixed(1) + "M";
    if (v >= 1e3) return (v / 1e3).toFixed(1) + "k";
    return String(v);
  }

  function fmtPct(num, den) {
    if (!den || den <= 0) return "0.0%";
    return ((num / den) * 100).toFixed(1) + "%";
  }

  function fmtDateInput(d) {
    return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
  }

  function fmtDateTime(iso) {
    if (!iso) return "-";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
  }

  function fmtShortTime(iso) {
    if (!iso) return "-";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
  }

  function fmtDurationSec(sec) {
    const s = Math.max(0, Number(sec || 0));
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const rem = Math.floor(s % 60);
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${rem}s`;
    return `${rem}s`;
  }

  function fmtLatencyMs(ms) {
    const v = Math.max(0, Number(ms || 0));
    if (v >= 1000) return (v / 1000).toFixed(2) + " s";
    return Math.round(v) + " ms";
  }

  function fmtResetCountdown(iso) {
    if (!iso) return "动态窗口";
    const t = new Date(iso).getTime();
    if (Number.isNaN(t)) return iso;
    const diffMs = t - Date.now();
    if (diffMs <= 0) return "等待下次请求刷新";
    const totalMin = Math.floor(diffMs / 60000);
    const days = Math.floor(totalMin / 1440);
    const hours = Math.floor((totalMin % 1440) / 60);
    const mins = totalMin % 60;
    if (days > 0) return `${days}天 ${hours}小时后重置`;
    if (hours > 0) return `${hours}小时 ${mins}分后重置`;
    return `${Math.max(1, mins)}分钟后重置`;
  }

  function shortId(id) {
    if (!id || id.length <= 14) return id || "-";
    return id.slice(0, 8) + "..." + id.slice(-4);
  }

  function quotaColorClass(pct) {
    const v = Number(pct || 0);
    if (v >= 50) return "q-ok";
    if (v >= 20) return "q-warn";
    return "q-danger";
  }

  function cacheBadge(status) {
    if (status === "HIT") return '<span class="badge badge-ok">HIT</span>';
    if (status === "FORKED") return '<span class="badge badge-purple">FORKED</span>';
    if (status === "RESUMED") return '<span class="badge badge-info">RESUMED</span>';
    return '<span class="badge badge-warn">MISS</span>';
  }

  function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(
        () => showToast("已复制"),
        () => fallbackCopy(text)
      );
      return;
    }
    fallbackCopy(text);
  }

  function fallbackCopy(text) {
    const ta = document.createElement("textarea");
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    document.execCommand("copy");
    document.body.removeChild(ta);
    showToast("已复制");
  }

  async function apiFetch(path, options) {
    const opts = Object.assign({ headers: {}, credentials: "same-origin" }, options || {});
    const resp = await fetch(path, opts);
    if (resp.status === 401) {
      window.location.href = "./login";
      throw new Error("需要 API Key 鉴权 (401)");
    }
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      const msg = (data.error && data.error.message) || data.message || `HTTP ${resp.status}`;
      const err = new Error(msg);
      err.status = resp.status;
      err.code = data.error && data.error.code;
      err.data = data;
      throw err;
    }
    return data;
  }

  // ---------- Theme ----------
  function getThemePref() {
    try {
      const v = localStorage.getItem(THEME_KEY);
      if (v === "dark" || v === "light") return v;
    } catch (_) {}
    return "auto";
  }

  function applyThemePref(mode) {
    const root = document.documentElement;
    if (mode === "dark" || mode === "light") {
      root.setAttribute("data-theme", mode);
      try { localStorage.setItem(THEME_KEY, mode); } catch (_) {}
    } else {
      root.removeAttribute("data-theme");
      try { localStorage.removeItem(THEME_KEY); } catch (_) {}
    }
    const label = mode === "dark" ? "外观：深色" : (mode === "light" ? "外观：浅色" : "外观：自动");
    if ($("btnThemeSidebar")) $("btnThemeSidebar").textContent = label;
    if ($("btnThemeTop")) $("btnThemeTop").title = label;
  }

  function cycleTheme() {
    const cur = getThemePref();
    applyThemePref(cur === "auto" ? "dark" : (cur === "dark" ? "light" : "auto"));
  }

  // ---------- Navigation ----------
  function switchView(view) {
    document.querySelectorAll(".nav-item, .bottom-nav-item").forEach((el) => {
      el.classList.toggle("active", el.getAttribute("data-view") === view);
    });
    document.querySelectorAll(".view-panel").forEach((p) => {
      p.classList.toggle("active", p.id === "view-" + view);
    });
    if ($("pageTitle")) $("pageTitle").textContent = VIEW_TITLES[view] || "总览";
    if (view === "accounts") {
      refreshAccounts(true, !accountsLoaded);
    }
    if (view === "settings" && !configLoaded) {
      loadConfig();
    }
    updateSaveBarVisibility(view);
  }

  function switchSettingsSubtab(sub) {
    document.querySelectorAll(".sub-tab").forEach((b) => {
      b.classList.toggle("active", b.getAttribute("data-subtab") === sub);
    });
    document.querySelectorAll(".settings-pane").forEach((p) => {
      p.classList.toggle("active", p.id === "subtab-" + sub);
    });
  }

  // ---------- Time Filter ----------
  function parseLocalDateBound(dateStr, endOfDay) {
    const parts = (dateStr || "").split("-").map((v) => parseInt(v, 10));
    if (parts.length !== 3 || parts.some((v) => Number.isNaN(v))) return null;
    return endOfDay
      ? new Date(parts[0], parts[1] - 1, parts[2], 23, 59, 59, 999)
      : new Date(parts[0], parts[1] - 1, parts[2], 0, 0, 0, 0);
  }

  function resolveDashboardRange() {
    const now = new Date();
    const todayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0);
    const todayEnd = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 23, 59, 59, 999);

    if (timeFilter.mode === "all") {
      return { query: "", label: "全部历史", bucket: "day" };
    }
    if (timeFilter.mode === "today") {
      const qs = `?from=${encodeURIComponent(todayStart.toISOString())}&to=${encodeURIComponent(todayEnd.toISOString())}`;
      return { query: qs, label: `今天 (${fmtDateInput(now)})`, bucket: "hour" };
    }
    if (timeFilter.mode === "7d") {
      const start = new Date(todayStart.getTime() - 6 * 24 * 3600 * 1000);
      const qs = `?from=${encodeURIComponent(start.toISOString())}&to=${encodeURIComponent(todayEnd.toISOString())}`;
      return { query: qs, label: `近 7 天`, bucket: "day" };
    }
    if (timeFilter.mode === "custom" && timeFilter.startDate) {
      const endStr = timeFilter.endDate || timeFilter.startDate;
      const from = parseLocalDateBound(timeFilter.startDate, false);
      const to = parseLocalDateBound(endStr, true);
      if (from && to) {
        const qs = `?from=${encodeURIComponent(from.toISOString())}&to=${encodeURIComponent(to.toISOString())}`;
        const single = timeFilter.startDate === endStr;
        return {
          query: qs,
          label: single ? timeFilter.startDate : `${timeFilter.startDate} ~ ${endStr}`,
          bucket: single ? "hour" : "day",
        };
      }
    }
    const from24 = new Date(now.getTime() - 24 * 3600 * 1000);
    const qs = `?from=${encodeURIComponent(from24.toISOString())}&to=${encodeURIComponent(now.toISOString())}`;
    return { query: qs, label: "最近 24 小时", bucket: "hour" };
  }

  function syncRangeButtonsUI(label) {
    document.querySelectorAll(".range-btn").forEach((btn) => {
      btn.classList.toggle("active", btn.getAttribute("data-range") === timeFilter.mode);
    });
    if ($("activeRangeLabel") && label) $("activeRangeLabel").textContent = label;
  }

  // ---------- Inline SVG Trend Chart ----------
  function renderTrendChart(recent, bucketMode) {
    const wrap = $("trendChartWrap");
    if (!recent || !recent.length) {
      wrap.innerHTML = '<div class="chart-empty">当前时间范围内暂无请求数据</div>';
      return;
    }

    const map = new Map();
    for (const r of recent) {
      const d = new Date(r.timestamp);
      if (Number.isNaN(d.getTime())) continue;
      const key = bucketMode === "hour"
        ? `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:00`
        : `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
      const shortLabel = bucketMode === "hour"
        ? `${pad2(d.getHours())}:00`
        : `${pad2(d.getMonth() + 1)}/${pad2(d.getDate())}`;
      let b = map.get(key);
      if (!b) {
        b = { key, label: shortLabel, cached: 0, other: 0, total: 0, reqs: 0 };
        map.set(key, b);
      }
      const tk = r.tokens || {};
      const c = Number(tk.cached_tokens || 0);
      const tot = Number(tk.total_tokens || 0);
      b.cached += c;
      b.other += Math.max(0, tot - c);
      b.total += tot;
      b.reqs += 1;
    }

    const buckets = Array.from(map.values()).sort((a, b) => a.key.localeCompare(b.key));
    if (!buckets.length) {
      wrap.innerHTML = '<div class="chart-empty">当前时间范围内暂无请求数据</div>';
      return;
    }

    const maxTotal = Math.max(1, ...buckets.map((b) => b.total));
    const W = 600;
    const H = 148;
    const padTop = 10;
    const padBot = 22;
    const plotH = H - padTop - padBot;
    const step = W / buckets.length;
    const barW = Math.max(6, Math.min(28, step * 0.62));
    const labelEvery = Math.max(1, Math.ceil(buckets.length / 7));

    const gridLines = [0.25, 0.5, 0.75, 1].map((f) => {
      const y = (padTop + plotH * (1 - f)).toFixed(1);
      return `<line x1="0" y1="${y}" x2="${W}" y2="${y}" stroke="var(--border)" stroke-dasharray="3 3" stroke-width="1"/>`;
    }).join("");

    const bars = buckets.map((b, i) => {
      const cx = step * i + step / 2;
      const x = (cx - barW / 2).toFixed(1);
      const totH = Math.max(2, (b.total / maxTotal) * plotH);
      const cachedH = (b.cached / maxTotal) * plotH;
      const otherH = Math.max(0, totH - cachedH);
      const yOther = (padTop + plotH - totH).toFixed(1);
      const yCached = (padTop + plotH - cachedH).toFixed(1);
      const xLabel = (i % labelEvery === 0 || i === buckets.length - 1)
        ? `<text x="${cx.toFixed(1)}" y="${H - 5}" text-anchor="middle" fill="var(--muted)" font-size="10" font-family="var(--font-mono)">${esc(b.label)}</text>`
        : "";
      return `
        <g class="chart-bar-group" data-idx="${i}">
          <rect x="${(step * i).toFixed(1)}" y="${padTop}" width="${step.toFixed(1)}" height="${plotH}" fill="transparent"/>
          ${otherH > 0 ? `<rect x="${x}" y="${yOther}" width="${barW.toFixed(1)}" height="${otherH.toFixed(1)}" rx="2" fill="var(--blue-fill)" opacity="0.88"/>` : ""}
          ${cachedH > 0 ? `<rect x="${x}" y="${yCached}" width="${barW.toFixed(1)}" height="${cachedH.toFixed(1)}" rx="2" fill="var(--green-fill)" opacity="0.92"/>` : ""}
          ${xLabel}
        </g>`;
    }).join("");

    wrap.innerHTML = `
      <svg class="chart-svg" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" role="img" aria-label="Token 消耗趋势图">
        ${gridLines}
        ${bars}
      </svg>
      <div id="chartTooltip" class="chart-tooltip hidden"></div>
    `;

    const tip = $("chartTooltip");
    wrap.querySelectorAll(".chart-bar-group").forEach((g) => {
      const show = (ev) => {
        const b = buckets[parseInt(g.getAttribute("data-idx"), 10)];
        if (!b || !tip) return;
        const rect = wrap.getBoundingClientRect();
        const relX = Math.max(70, Math.min(rect.width - 70, ev.clientX - rect.left));
        tip.textContent = `${b.key} · ${b.reqs}次 · 总 ${fmtCompact(b.total)} (缓存 ${fmtCompact(b.cached)})`;
        tip.style.left = relX + "px";
        tip.style.top = "30px";
        tip.classList.remove("hidden");
      };
      g.addEventListener("mousemove", show);
      g.addEventListener("click", show);
    });
    wrap.addEventListener("mouseleave", () => {
      if (tip) tip.classList.add("hidden");
    });
  }

  // ---------- Dashboard & Quota ----------
  async function refreshDashboard() {
    try {
      const range = resolveDashboardRange();
      syncRangeButtonsUI(range.label);
      const data = await apiFetch("/api/dashboard" + range.query);
      lastDashboard = data;
      $("bannerAlert").classList.add("hidden");
      renderDashboard(data, range);
    } catch (err) {
      const alertEl = $("bannerAlert");
      alertEl.textContent = "获取控制台数据失败: " + err.message;
      alertEl.classList.remove("hidden");
    }
  }

  async function refreshQuota(force) {
    const btn = $("btnRefreshQuota");
    if (force && btn) {
      btn.disabled = true;
      btn.textContent = "刷新中...";
    }
    try {
      const data = await apiFetch(force ? "/api/quota?refresh=1" : "/api/quota");
      renderQuota(data);
      if (force) showToast(data.available ? "已刷新账号额度" : ("额度刷新失败: " + (data.error || "未知错误")), !data.available);
    } catch (err) {
      $("quotaAlert").textContent = "查询额度失败: " + err.message;
      $("quotaAlert").classList.remove("hidden");
      $("quotaUpdatedAt").textContent = "查询失败";
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "刷新";
      }
    }
  }

  async function reloadAccount(force) {
    const btn = $("btnReloadAccount");
    const refreshBtn = $("btnRefreshQuota");
    if (btn) {
      btn.disabled = true;
      btn.textContent = "重载中...";
    }
    if (refreshBtn) refreshBtn.disabled = true;
    try {
      const data = await apiFetch("/api/account/reload", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ force: Boolean(force) }),
      });
      if (data.quota) {
        renderQuota(data.quota);
      } else {
        await refreshQuota(true);
      }
      refreshDashboard();
      const email = (data.account_email || (data.quota && data.quota.account && data.quota.account.email) || "").trim();
      const msg = email ? `账号已重载 (${email})` : "账号已重载，ACP 进程已重连";
      showToast(msg, false);
    } catch (err) {
      if (err && err.status === 409 && err.code === "sessions_in_flight" && !force) {
        const count = (err.data && err.data.in_flight) || 1;
        if (confirm(`当前有 ${count} 个会话正在生成中，强制重载账号将中断这些请求。\n\n确认要立即强制重载吗？`)) {
          return await reloadAccount(true);
        }
        return;
      }
      const qAlert = $("quotaAlert");
      if (qAlert) {
        qAlert.textContent = "重载账号失败: " + err.message;
        qAlert.classList.remove("hidden");
      }
      showToast("重载账号失败: " + err.message, true);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "重载";
      }
      if (refreshBtn) refreshBtn.disabled = false;
    }
  }

  // ---------- Isolated Multi-Account Management ----------
  function buildFourQuotaRows(data) {
    const groups = (data && data.groups) || [];
    const pools = (data && data.pools) || [];
    const gemW = findGroupBucket(groups, "gemini", "weekly");
    const gem5 = findGroupBucket(groups, "gemini", "5h");
    const gemP = findPool(pools, "gemini");
    const claW = findGroupBucket(groups, "claude", "weekly");
    const cla5 = findGroupBucket(groups, "claude", "5h");
    const claP = findPool(pools, "claude");

    return [
      gemW ? { label: "Gemini 周额度", short: "Gem 周", ok: true, pct: Number(gemW.remaining_percent || 0), reset: gemW.reset_time || "" } : { label: "Gemini 周额度", short: "Gem 周", ok: false },
      gem5 ? { label: "Gemini 5h 额度", short: "Gem 5h", ok: true, pct: Number(gem5.remaining_percent || 0), reset: gem5.reset_time || (gemP && gemP.reset_time) || "" }
        : gemP ? { label: "Gemini 5h 额度", short: "Gem 5h", ok: true, pct: Number(gemP.remaining_percent || 0), reset: gemP.reset_time || "" }
        : { label: "Gemini 5h 额度", short: "Gem 5h", ok: false },
      claW ? { label: "Claude 周额度", short: "Cla 周", ok: true, pct: Number(claW.remaining_percent || 0), reset: claW.reset_time || "" } : { label: "Claude 周额度", short: "Cla 周", ok: false },
      cla5 ? { label: "Claude 5h 额度", short: "Cla 5h", ok: true, pct: Number(cla5.remaining_percent || 0), reset: cla5.reset_time || (claP && claP.reset_time) || "" }
        : claP ? { label: "Claude 5h 额度", short: "Cla 5h", ok: true, pct: Number(claP.remaining_percent || 0), reset: claP.reset_time || "" }
        : { label: "Claude 5h 额度", short: "Cla 5h", ok: false },
    ];
  }

  async function refreshAccounts(withQuota, forceRefresh) {
    const btn = $("btnRefreshAllAccounts");
    if (forceRefresh && btn) {
      btn.disabled = true;
      btn.textContent = "刷新中...";
    }
    try {
      const params = [];
      if (withQuota) params.push("with_quota=1");
      if (forceRefresh) params.push("refresh=1");
      const qs = params.length ? "?" + params.join("&") : "";
      const data = await apiFetch("/api/accounts" + qs);
      lastAccountsData = data;
      accountsLoaded = true;
      renderAccountsState(data);
      if (forceRefresh) showToast("已刷新全部账号额度");
    } catch (err) {
      if (err && err.status === 501) return;
      const alertEl = $("accountsAlert");
      if (alertEl) {
        alertEl.textContent = "加载账号列表失败: " + err.message;
        alertEl.classList.remove("hidden");
      }
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "刷新全部额度";
      }
    }
  }

  function fmtCooldownRemaining(untilStr) {
    if (!untilStr) return "";
    const diffSec = Math.ceil((new Date(untilStr).getTime() - Date.now()) / 1000);
    if (!Number.isFinite(diffSec) || diffSec <= 0) return "";
    if (diffSec < 60) return `${diffSec}s`;
    const m = Math.ceil(diffSec / 60);
    return `${m}m`;
  }

  function renderAccountsState(data) {
    const accounts = (data && data.accounts) || [];
    const activeId = (data && data.active_account_id) || "";
    const isoDir = (data && data.isolated_data_dir) || "";
    const autoFailover = Boolean(data && data.auto_failover);
    const cooldownSec = Number((data && data.auto_failover_cooldown_seconds) || 300);
    const recentFailovers = (data && data.recent_failovers) || [];

    if ($("navAccountCount")) $("navAccountCount").textContent = String(accounts.length);
    if ($("accountsIsolatedInfo") && isoDir) {
      $("accountsIsolatedInfo").textContent = `独立隔离运行目录: ${isoDir}（完全不读写宿主机 ~/.gemini）`;
    }
    if ($("accountsAlert")) $("accountsAlert").classList.add("hidden");

    const foToggle = $("accountsAutoFailoverToggle");
    const foBadge = $("accountsFailoverBadge");
    const foDesc = $("accountsFailoverDesc");
    const foLog = $("accountsFailoverLog");
    if (foToggle) foToggle.checked = autoFailover;
    if (foBadge) {
      foBadge.textContent = autoFailover ? "已开启" : "已关闭";
      foBadge.className = autoFailover ? "badge badge-ok" : "badge badge-muted";
    }
    if (foDesc) {
      foDesc.textContent = `触发 429 / 限额时自动切换至同模型族剩余额度最高的备用账号并无损重建上下文（冷却 ${cooldownSec}s）`;
    }
    if (foLog) {
      if (recentFailovers.length > 0) {
        const latest = recentFailovers[0];
        const fromTxt = latest.from_email || latest.from_account_id || "?";
        const toTxt = latest.to_email || latest.to_account_id || "?";
        const famTxt = (latest.family || "model").toUpperCase();
        foLog.textContent = `最近自动故障转移 (${fmtShortTime(latest.timestamp)})：${fromTxt} → ${toTxt} [${famTxt} · ${latest.model_id || "-"}]`;
        foLog.classList.remove("hidden");
      } else {
        foLog.classList.add("hidden");
      }
    }

    // Overview quick switcher & empty CTA
    const switchRow = $("quotaQuickSwitchRow");
    const quickSel = $("quickAccountSelect");
    const emptyCTA = $("quotaEmptyCTA");
    if (accounts.length > 0) {
      if (emptyCTA) emptyCTA.classList.add("hidden");
      if (switchRow && quickSel) {
        switchRow.classList.remove("hidden");
        quickSel.innerHTML = accounts.map((a) => {
          const title = a.label ? `${a.label} (${a.email})` : a.email;
          const tier = a.tier_name ? ` · ${a.tier_name}` : "";
          return `<option value="${esc(a.id)}" ${a.id === activeId ? "selected" : ""}>${esc(title + tier)}</option>`;
        }).join("");
      }
    } else {
      if (switchRow) switchRow.classList.add("hidden");
      if (emptyCTA) emptyCTA.classList.remove("hidden");
    }

    // Accounts management grid
    const grid = $("accountsGrid");
    if (!grid) return;
    if (!accounts.length) {
      grid.innerHTML = `
        <div class="accounts-empty">
          <strong>当前隔离实例尚未登录任何 Google 账号</strong>
          <p class="muted">点击下方按钮通过官方 Google OAuth 登录。每个账号拥有独立隔离目录，支持多账号一键切换且绝不影响宿主机 <code>agy</code> CLI。</p>
          <button class="btn btn-primary btn-sm" type="button" data-open-login-modal="1">+ 登录第一个 AGY 账号</button>
        </div>`;
      return;
    }

    grid.innerHTML = accounts.map((a) => {
      const isActive = Boolean(a.active || a.id === activeId);
      const q = a.quota || null;
      const rows = q ? buildFourQuotaRows(q) : null;
      const badges = [];
      if (isActive) badges.push('<span class="badge badge-ok">当前使用中</span>');
      if (a.tier_name) badges.push(`<span class="badge badge-purple">${esc(a.tier_name)}</span>`);
      if (q && q.account && q.account.token_expired) badges.push('<span class="badge badge-warn">Token 待续期</span>');
      if (a.cooldowns && typeof a.cooldowns === "object") {
        for (const [fam, until] of Object.entries(a.cooldowns)) {
          const rem = fmtCooldownRemaining(until);
          if (rem) {
            badges.push(`<span class="badge badge-warn" title="429 冷却截止 ${esc(fmtDateTime(until))}">${esc(fam.toUpperCase())} 冷却 ${esc(rem)}</span>`);
          }
        }
      }

      let quotaHTML = '<div class="muted" style="font-size:12px;">点击「刷新全部额度」查看各模型额度</div>';
      if (q && q.error && !q.available) {
        quotaHTML = `<div class="muted" style="font-size:12px;color:var(--red);">${esc(q.error)}</div>`;
      } else if (rows) {
        quotaHTML = `<div class="account-quota-mini">${rows.map((r) => {
          const pct = r.ok ? Math.max(0, Math.min(100, r.pct)) : 0;
          const cls = r.ok ? quotaColorClass(pct) : "q-na";
          const resetTxt = r.ok ? (r.reset ? fmtResetCountdown(r.reset) : "满额") : "未下发";
          return `<div class="account-quota-row">
            <div class="account-quota-top">
              <span>${esc(r.short)}</span>
              <span><span class="quota-row-reset" style="margin-right:6px;">${esc(resetTxt)}</span><strong class="mono ${cls}">${r.ok ? pct.toFixed(1) + "%" : "--"}</strong></span>
            </div>
            <div class="quota-track"><div class="quota-fill ${cls}" style="width:${pct}%"></div></div>
          </div>`;
        }).join("")}</div>`;
      }

      const lastUsed = a.last_used_at ? `最近使用 ${fmtShortTime(a.last_used_at)}` : `添加于 ${fmtShortTime(a.created_at)}`;
      return `
        <div class="account-card ${isActive ? "active" : ""}">
          <div class="account-card-head">
            <div class="account-identity">
              <div class="account-email">${esc(a.email || a.id)}</div>
              ${a.label ? `<div class="account-label">${esc(a.label)}</div>` : ""}
              <div class="account-badges">${badges.join("")}</div>
            </div>
            <span class="muted mono" style="font-size:11px;">${esc(a.id)}</span>
          </div>
          ${quotaHTML}
          <div class="account-card-foot">
            <span class="muted" style="font-size:11px;">${esc(lastUsed)}</span>
            <div class="account-card-actions">
              ${isActive
                ? `<button class="btn btn-secondary btn-xs" type="button" data-reload-active-acct="1">重载 ACP</button>`
                : `<button class="btn btn-primary btn-xs" type="button" data-switch-acct="${esc(a.id)}">切换使用</button>`}
              <button class="btn btn-secondary btn-xs" type="button" data-relogin-acct="${esc(a.label || "")}">重新登录</button>
              <button class="btn btn-secondary btn-xs" type="button" data-label-acct="${esc(a.id)}" data-cur-label="${esc(a.label || "")}">备注</button>
              <button class="btn btn-danger-outline btn-xs" type="button" data-remove-acct="${esc(a.id)}" data-acct-email="${esc(a.email || a.id)}">删除</button>
            </div>
          </div>
        </div>`;
    }).join("");
  }

  async function toggleAutoFailoverFromAccounts(enabled) {
    const toggle = $("accountsAutoFailoverToggle");
    if (toggle) toggle.disabled = true;
    try {
      const res = await apiFetch("/api/config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ auto_failover: Boolean(enabled) }),
      });
      if (configLoaded && res && res.config) {
        fillConfigForm(res.config);
        savedConfigSnapshot = JSON.stringify(collectConfigFromForm());
        updateSaveBarVisibility();
      }
      if (lastAccountsData) {
        lastAccountsData.auto_failover = Boolean(enabled);
        renderAccountsState(lastAccountsData);
      }
      refreshDashboard();
      showToast(enabled ? "已开启 429 自动故障转移（热生效）" : "已关闭 429 自动故障转移");
    } catch (err) {
      if (toggle) toggle.checked = !enabled;
      showToast("切换自动故障转移失败: " + err.message, true);
    } finally {
      if (toggle) toggle.disabled = false;
    }
  }

  async function switchAccount(accountId, force) {
    if (!accountId) return;
    try {
      showToast("正在切换账号并重启隔离 ACP...");
      const res = await apiFetch("/api/accounts/switch", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ account_id: accountId, force: Boolean(force) }),
      });
      if (res.quota) renderQuota(res.quota);
      await refreshAccounts(true, false);
      refreshDashboard();
      const email = (res.account && res.account.email) || accountId;
      showToast(`已切换至账号 ${email}`);
    } catch (err) {
      if (err && err.status === 409 && err.code === "sessions_in_flight" && !force) {
        const count = (err.data && err.data.in_flight) || 1;
        if (confirm(`当前有 ${count} 个会话正在生成中，强制切换账号将中断这些请求。\n\n确认要立即切换吗？`)) {
          return await switchAccount(accountId, true);
        }
        if (lastAccountsData) renderAccountsState(lastAccountsData);
        return;
      }
      showToast("切换账号失败: " + err.message, true);
      if (lastAccountsData) renderAccountsState(lastAccountsData);
    }
  }

  async function removeAccount(accountId, email, force) {
    if (!force) {
      if (!confirm(`确认永久删除隔离账号 ${email}？\n\n这会清除该账号在隔离目录内的凭证与缓存会话，不会影响宿主机 agy CLI。`)) return;
    }
    try {
      const res = await apiFetch("/api/accounts/remove", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ account_id: accountId, force: Boolean(force) }),
      });
      if (res.quota) {
        renderQuota(res.quota);
      } else {
        refreshQuota(true);
      }
      await refreshAccounts(true, false);
      refreshDashboard();
      showToast(`已删除账号 ${email}`);
    } catch (err) {
      if (err && err.status === 409 && err.code === "sessions_in_flight" && !force) {
        const count = (err.data && err.data.in_flight) || 1;
        if (confirm(`当前有 ${count} 个会话正在该账号下生成中，强制删除将中断请求。\n\n确认强制删除吗？`)) {
          return await removeAccount(accountId, email, true);
        }
        return;
      }
      showToast("删除账号失败: " + err.message, true);
    }
  }

  async function editAccountLabel(accountId, curLabel) {
    const next = prompt("输入账号备注名（留空清除备注）：", curLabel || "");
    if (next === null) return;
    try {
      await apiFetch("/api/accounts/update", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ account_id: accountId, label: next.trim() }),
      });
      showToast("备注已更新");
      refreshAccounts(true, false);
    } catch (err) {
      showToast("更新备注失败: " + err.message, true);
    }
  }

  // ---------- WebUI OAuth Login Modal ----------
  async function cancelActiveLoginFlow() {
    if (!activeLoginFlowId) return;
    const fid = activeLoginFlowId;
    activeLoginFlowId = "";
    try {
      await apiFetch("/api/accounts/login/cancel", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ flow_id: fid }),
      });
    } catch (_) {}
  }

  async function startLoginFlowInModal() {
    await cancelActiveLoginFlow();
    const loadingEl = $("loginStepLoading");
    const formEl = $("accountLoginForm");
    const alertEl = $("loginModalAlert");
    if (alertEl) alertEl.classList.add("hidden");
    if (loadingEl) loadingEl.classList.remove("hidden");
    if (formEl) formEl.classList.add("hidden");

    try {
      const info = await apiFetch("/api/accounts/login/start", { method: "POST" });
      activeLoginFlowId = info.flow_id || "";
      if ($("loginAuthUrlInput")) $("loginAuthUrlInput").value = info.auth_url || "";
      if ($("btnOpenLoginUrl")) $("btnOpenLoginUrl").href = info.auth_url || "#";
      if ($("loginCodeInput")) $("loginCodeInput").value = "";
      if (loadingEl) loadingEl.classList.add("hidden");
      if (formEl) formEl.classList.remove("hidden");
    } catch (err) {
      if (loadingEl) loadingEl.classList.add("hidden");
      if (alertEl) {
        alertEl.textContent = "无法启动登录流程: " + err.message;
        alertEl.classList.remove("hidden");
      }
    }
  }

  function openLoginModal(presetLabel) {
    const modal = $("accountLoginModal");
    if (!modal) return;
    if ($("loginLabelInput")) $("loginLabelInput").value = presetLabel || "";
    if ($("loginActivateCheck")) $("loginActivateCheck").checked = true;
    modal.classList.remove("hidden");
    startLoginFlowInModal();
  }

  async function closeLoginModal() {
    const modal = $("accountLoginModal");
    if (modal) modal.classList.add("hidden");
    await cancelActiveLoginFlow();
  }

  async function submitLoginCode(e) {
    e.preventDefault();
    const code = ($("loginCodeInput").value || "").trim();
    const label = ($("loginLabelInput").value || "").trim();
    const activate = Boolean($("loginActivateCheck").checked);
    const alertEl = $("loginModalAlert");
    const submitBtn = $("btnSubmitLoginCode");
    if (!activeLoginFlowId) {
      if (alertEl) {
        alertEl.textContent = "登录会话已失效，请点击「重新生成链接」";
        alertEl.classList.remove("hidden");
      }
      return;
    }
    if (!code) {
      if (alertEl) {
        alertEl.textContent = "请先粘贴授权码或完整回调 URL";
        alertEl.classList.remove("hidden");
      }
      return;
    }

    if (alertEl) alertEl.classList.add("hidden");
    if (submitBtn) {
      submitBtn.disabled = true;
      submitBtn.textContent = "验证中...";
    }
    try {
      const res = await apiFetch("/api/accounts/login/complete", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          flow_id: activeLoginFlowId,
          code_or_url: code,
          label,
          activate,
        }),
      });
      activeLoginFlowId = "";
      const modal = $("accountLoginModal");
      if (modal) modal.classList.add("hidden");
      if (res.quota && res.activated) {
        renderQuota(res.quota);
      } else {
        refreshQuota(true);
      }
      await refreshAccounts(true, false);
      refreshDashboard();
      const email = (res.account && res.account.email) || "";
      if (res.warning) {
        showToast(res.warning, true);
      } else {
        showToast(res.is_new ? `新账号已登录 (${email})` : `账号凭证已刷新 (${email})`);
      }
    } catch (err) {
      if (alertEl) {
        alertEl.textContent = "登录失败: " + err.message;
        alertEl.classList.remove("hidden");
      }
      // The flow process exited on error; clear flow ID so user can regenerate.
      activeLoginFlowId = "";
    } finally {
      if (submitBtn) {
        submitBtn.disabled = false;
        submitBtn.textContent = "完成登录";
      }
    }
  }

  function findGroupBucket(groups, family, windowKey) {
    for (const g of groups || []) {
      const gName = (g.display_name || "").toLowerCase();
      for (const b of g.buckets || []) {
        const bId = (b.bucket_id || "").toLowerCase();
        const win = (b.window || "").toLowerCase();
        const matchFamily = family === "gemini"
          ? (gName.includes("gemini") || bId.startsWith("1p-") || bId.includes("gemini"))
          : (gName.includes("claude") || gName.includes("gpt") || bId.startsWith("3p-") || bId.includes("claude"));
        if (!matchFamily) continue;
        const matchWindow = windowKey === "weekly"
          ? (win === "weekly" || bId.includes("weekly"))
          : (win === "5h" || bId.includes("5h"));
        if (matchWindow) return b;
      }
    }
    return null;
  }

  function findPool(pools, keyword) {
    for (const p of pools || []) {
      if ((p.pool_name || "").toLowerCase().includes(keyword)) return p;
    }
    return null;
  }

  function renderQuota(data) {
    const account = data.account || {};
    const chips = [];
    if (account.tier_name) chips.push(`<span class="badge badge-purple">${esc(account.tier_name)}</span>`);
    if (account.email) chips.push(`<span class="badge badge-muted">${esc(account.email)}</span>`);
    if (account.token_expired) chips.push('<span class="badge badge-warn">Token 待续期</span>');
    $("quotaAccountMeta").innerHTML = chips.join("");
    if ($("sidebarTier")) $("sidebarTier").textContent = account.tier_name || "-";

    const cacheLabel = data.from_cache ? "缓存" : "实时";
    $("quotaUpdatedAt").textContent = data.fetched_at ? `${cacheLabel} ${fmtShortTime(data.fetched_at)}` : cacheLabel;

    const alerts = [];
    if (data.error) alerts.push(data.error);
    if (Array.isArray(data.warnings) && data.warnings.length) alerts.push(data.warnings.join("；"));
    const qAlert = $("quotaAlert");
    if (alerts.length) {
      qAlert.textContent = alerts.join(" | ");
      qAlert.classList.remove("hidden");
    } else {
      qAlert.classList.add("hidden");
    }

    const credits = data.credits || [];
    const cRow = $("quotaCreditsRow");
    if (credits.length) {
      cRow.innerHTML = credits.map((c) => `<span class="badge badge-ok">${esc(c.credit_type || "Credits")}: ${esc(c.credit_amount || "0")}</span>`).join("");
      cRow.classList.remove("hidden");
    } else {
      cRow.classList.add("hidden");
    }

    const groups = data.groups || [];
    const pools = data.pools || [];
    const gemW = findGroupBucket(groups, "gemini", "weekly");
    const gem5 = findGroupBucket(groups, "gemini", "5h");
    const gemP = findPool(pools, "gemini");
    const claW = findGroupBucket(groups, "claude", "weekly");
    const cla5 = findGroupBucket(groups, "claude", "5h");
    const claP = findPool(pools, "claude");

    // Strict 4-row vertical order: Gemini Weekly -> Gemini 5h -> Claude Weekly -> Claude 5h
    const rows = [
      gemW ? { label: "Gemini 周额度", short: "Gem 周", ok: true, pct: Number(gemW.remaining_percent || 0), reset: gemW.reset_time || "" } : { label: "Gemini 周额度", short: "Gem 周", ok: false },
      gem5 ? { label: "Gemini 5h 额度", short: "Gem 5h", ok: true, pct: Number(gem5.remaining_percent || 0), reset: gem5.reset_time || (gemP && gemP.reset_time) || "" }
        : gemP ? { label: "Gemini 5h 额度", short: "Gem 5h", ok: true, pct: Number(gemP.remaining_percent || 0), reset: gemP.reset_time || "" }
        : { label: "Gemini 5h 额度", short: "Gem 5h", ok: false },
      claW ? { label: "Claude 周额度", short: "Cla 周", ok: true, pct: Number(claW.remaining_percent || 0), reset: claW.reset_time || "" } : { label: "Claude 周额度", short: "Cla 周", ok: false },
      cla5 ? { label: "Claude 5h 额度", short: "Cla 5h", ok: true, pct: Number(cla5.remaining_percent || 0), reset: cla5.reset_time || (claP && claP.reset_time) || "" }
        : claP ? { label: "Claude 5h 额度", short: "Cla 5h", ok: true, pct: Number(claP.remaining_percent || 0), reset: claP.reset_time || "" }
        : { label: "Claude 5h 额度", short: "Cla 5h", ok: false },
    ];

    $("quotaList").innerHTML = rows.map((r) => {
      if (!r.ok) {
        return `<div class="quota-row">
          <div class="quota-row-top"><span class="quota-row-title">${esc(r.label)}</span><div class="quota-row-right"><span class="quota-row-reset">未下发</span><span class="quota-pct q-na">--</span></div></div>
          <div class="quota-track"><div class="quota-fill q-na" style="width:0%"></div></div>
        </div>`;
      }
      const pct = Math.max(0, Math.min(100, r.pct));
      const cls = quotaColorClass(pct);
      const resetTxt = r.reset ? fmtResetCountdown(r.reset) : "满额 / 动态重置";
      return `<div class="quota-row">
        <div class="quota-row-top">
          <span class="quota-row-title">${esc(r.label)}</span>
          <div class="quota-row-right">
            <span class="quota-row-reset" title="${esc(r.reset ? fmtDateTime(r.reset) : "")}">${esc(resetTxt)}</span>
            <span class="quota-pct ${cls}">${pct.toFixed(1)}%</span>
          </div>
        </div>
        <div class="quota-track"><div class="quota-fill ${cls}" style="width:${pct}%"></div></div>
      </div>`;
    }).join("");

    // Sidebar mini meters
    const mini = $("sidebarQuotaMini");
    if (mini) {
      mini.innerHTML = rows.map((r) => {
        const pct = r.ok ? Math.max(0, Math.min(100, r.pct)) : 0;
        const cls = r.ok ? quotaColorClass(pct) : "q-na";
        return `<div class="mini-quota-row">
          <div class="mini-quota-meta"><span>${esc(r.short)}</span><strong>${r.ok ? pct.toFixed(0) + "%" : "--"}</strong></div>
          <div class="mini-track"><div class="mini-fill ${cls}" style="width:${pct}%"></div></div>
        </div>`;
      }).join("");
    }
  }

  function renderDashboard(data, range) {
    const health = data.health || {};
    const stats = data.stats || {};
    const tokens = stats.tokens || {};
    const models = data.models || {};
    const sessions = data.sessions || [];
    const modelStats = data.model_stats || [];
    const recent = data.recent_requests || [];

    const online = Boolean(health.acp_connected);
    if ($("sidebarDot")) $("sidebarDot").className = "status-dot " + (online ? "online" : "idle");
    if ($("mobileDot")) $("mobileDot").className = "status-dot " + (online ? "online" : "idle");
    if ($("sidebarStatusText")) $("sidebarStatusText").textContent = online ? "ACP 在线" : "ACP 待机";

    const agentTxt = health.agent && health.agent.name ? `${health.agent.name} ${health.agent.version || ""}` : "等待连接";
    const minimalTxt = health.minimal_system_prompt ? " · 极简提示词" : "";
    const foTxt = health.auto_failover ? " · 429自动切号" : "";
    const acctTxt = health.isolated
      ? (health.active_account_email ? ` · 隔离账号 ${health.active_account_email}` : " · 隔离实例(未登录)")
      : "";
    $("systemMeta").textContent = `${agentTxt} · 运行 ${fmtDurationSec(health.uptime_seconds)} · 模式 ${health.default_mode || "gateway"}${minimalTxt}${foTxt}${acctTxt}`;

    if ($("navAccountCount") && typeof health.accounts_count === "number") {
      $("navAccountCount").textContent = String(health.accounts_count);
    }

    const exposedList = (models.exposed_models && models.exposed_models.length) ? models.exposed_models : (models.available_models || []);
    $("navSessCount").textContent = String(sessions.length);
    $("navModelCount").textContent = String(exposedList.length);

    // Hero KPIs
    $("kpiTotalTokens").textContent = fmtNum(tokens.total_tokens);
    $("kpiTotalSub").textContent = `输入 ${fmtNum(tokens.prompt_tokens)} · 输出 ${fmtNum(tokens.completion_tokens)}`;

    $("kpiCachedTokens").textContent = fmtNum(tokens.cached_tokens);
    $("kpiCachePctBadge").textContent = fmtPct(tokens.cached_tokens, tokens.prompt_tokens);
    $("kpiCachedSub").textContent = `净输入 ${fmtNum(tokens.uncached_input_tokens)} · 思考 ${fmtNum(tokens.reasoning_tokens)}`;

    const reused = Number(stats.cache_hits || 0) + Number(stats.cache_forks || 0) + Number(stats.cache_resumes || 0);
    $("kpiSessionHitRate").textContent = fmtPct(reused, stats.total_requests);
    $("kpiSessionHitSub").textContent = `HIT ${stats.cache_hits || 0} · FORK ${stats.cache_forks || 0} · RESUME ${stats.cache_resumes || 0} · MISS ${stats.cache_misses || 0}`;

    $("kpiSessionsPool").textContent = `${stats.open_sessions || 0} / ${stats.tracked_sessions || 0}`;
    $("kpiModeSub").textContent = `模式: ${health.default_mode || "gateway"} · ${exposedList.length} 个模型`;

    // Breakdown legend + SVG trend chart
    const cached = Number(tokens.cached_tokens || 0);
    const uncached = Number(tokens.uncached_input_tokens || 0);
    const compTotal = Number(tokens.completion_tokens || 0);
    const reasoning = Number(tokens.reasoning_tokens || 0);
    const pureOut = Math.max(0, compTotal - reasoning);
    $("tokenBreakdownTotal").textContent = `总计 ${fmtNum(tokens.total_tokens)}`;
    $("legCached").textContent = fmtNum(cached);
    $("legUncached").textContent = fmtNum(uncached);
    $("legOutput").textContent = fmtNum(pureOut);
    $("legReasoning").textContent = fmtNum(reasoning);

    renderTrendChart(recent, range ? range.bucket : "hour");
    if (!liveStreamConnected && Array.isArray(data.live_sessions)) {
      renderLiveSessions(data.live_sessions);
    }
    renderModelStats(modelStats);
    renderRecentTurns(recent);
    renderSessionsTable(sessions);
    renderModelsTab(models, modelStats);
    renderSnippets(models);
    populateModelDatalist(models);
  }

  function formatLiveEffort(s) {
    const eff = (s.reasoning_effort || "").trim();
    if (!eff) return "无思考";
    return s.reasoning_effort_auto ? `${eff} (auto)` : eff;
  }

  function formatLiveContext(s) {
    const used = Number(s.context_used_tokens || 0);
    const win = Number(s.context_window_size || 0);
    const est = Number(s.context_estimated_tokens || 0);
    const msgs = Number(s.total_messages || 0);
    const msgLabel = msgs > 0 ? `${msgs} 条消息` : "当前对话";
    if (used > 0) {
      const main = win > 0 ? `${fmtCompact(used)} / ${fmtCompact(win)}` : `${fmtCompact(used)} tok`;
      return { val: main, sub: msgLabel };
    }
    if (est > 0) {
      return { val: `~${fmtCompact(est)} tok`, sub: `估算 · ${msgLabel}` };
    }
    return { val: msgLabel, sub: "上下文统计中" };
  }

  function formatLiveCache(s) {
    const status = s.cache_status || "MISS";
    const matched = `${Number(s.matched_messages || 0)}/${Number(s.total_messages || 0)}`;
    if (typeof s.cache_hit_rate === "number" && !Number.isNaN(s.cache_hit_rate)) {
      const pct = s.cache_hit_rate.toFixed(1) + "%";
      const cls = s.cache_hit_rate >= 50 ? "text-green" : "";
      const sub = status === "MISS" ? `MISS · ${matched}` : `${status} · ${matched}`;
      return { val: pct, sub, cls };
    }
    if (status === "FORKED") {
      return { val: "重建缓存", sub: `FORKED · ${matched}`, cls: "text-purple" };
    }
    return { val: "-", sub: `${status} · ${matched}`, cls: "" };
  }

  function formatLiveOutput(s) {
    const outChars = Number(s.output_chars || 0);
    const thoughtChars = Number(s.thought_chars || 0);
    if (s.phase === "waiting") {
      return { val: "0 字", sub: "等待上游首字" };
    }
    if (s.phase === "thinking" && outChars === 0) {
      return { val: `${fmtNum(thoughtChars)} 字`, sub: "思考输出中" };
    }
    const sub = thoughtChars > 0 ? `思考 ${fmtNum(thoughtChars)} 字` : (s.completed ? (s.phase === "error" ? "已中断" : "生成完成") : (s.stream ? "SSE 流式" : "非流式"));
    return { val: `${fmtNum(outChars)} 字`, sub };
  }

  function updateLiveElapsedClocks() {
    const listEl = $("liveSessionsList");
    if (!listEl) return;
    const now = Date.now();
    listEl.querySelectorAll("[data-live-started]").forEach((el) => {
      const ts = Number(el.getAttribute("data-live-started") || 0);
      const prefix = el.getAttribute("data-live-prefix") || "已耗时";
      if (ts > 0) {
        const sec = Math.max(0, (now - ts) / 1000);
        el.textContent = `${prefix} ${sec.toFixed(1)}s`;
      }
    });
  }

  function syncLiveClockTimer(hasActive) {
    if (hasActive && !liveTickTimer) {
      liveTickTimer = setInterval(updateLiveElapsedClocks, 500);
    } else if (!hasActive && liveTickTimer) {
      clearInterval(liveTickTimer);
      liveTickTimer = null;
    }
  }

  function renderLiveSessions(sessions) {
    const sec = $("liveSessionsSection");
    const list = $("liveSessionsList");
    const countEl = $("liveSessionsCount");
    const pulseDot = $("livePulseDot");
    if (!sec || !list) return;

    const prevActiveIds = new Set(liveSessionsState.filter((x) => !x.completed).map((x) => x.run_id));
    const nextList = Array.isArray(sessions) ? sessions : [];
    const nextActiveList = nextList.filter((x) => !x.completed);
    const nextActiveIds = new Set(nextActiveList.map((x) => x.run_id));
    let anyFinished = false;
    for (const id of prevActiveIds) {
      if (!nextActiveIds.has(id)) {
        anyFinished = true;
        break;
      }
    }
    liveSessionsState = nextList;

    const hasRunning = nextActiveIds.size > 0;
    const allWaiting = hasRunning && nextActiveList.every((x) => x.phase === "waiting");
    if (countEl) {
      countEl.textContent = String(nextList.length);
      countEl.className = hasRunning ? (allWaiting ? "badge badge-warn" : "badge badge-ok") : "badge badge-muted";
    }
    if (pulseDot) {
      pulseDot.classList.toggle("is-idle", !hasRunning);
      pulseDot.classList.toggle("is-waiting", allWaiting);
    }
    sec.classList.toggle("is-waiting", allWaiting);
    sec.classList.toggle("is-completed", nextList.length > 0 && !hasRunning);

    if (!nextList.length) {
      sec.classList.add("hidden");
      list.innerHTML = "";
      syncLiveClockTimer(false);
      if (anyFinished) refreshDashboard();
      return;
    }

    // Preserve user scroll position inside each live prompt box across 400ms progress updates.
    const savedScrollTop = new Map();
    list.querySelectorAll(".live-item[data-run-id]").forEach((el) => {
      const p = el.querySelector(".live-prompt");
      if (p && p.scrollTop > 0) {
        savedScrollTop.set(el.getAttribute("data-run-id"), p.scrollTop);
      }
    });

    sec.classList.remove("hidden");
    const now = Date.now();
    list.innerHTML = nextList.map((s) => {
      let phaseBadge = '<span class="badge badge-ok">生成中</span>';
      if (s.phase === "waiting") {
        phaseBadge = '<span class="badge badge-warn">等待首字中</span>';
      } else if (s.phase === "thinking") {
        phaseBadge = '<span class="badge badge-purple">思考中</span>';
      } else if (s.phase === "completed" || s.completed) {
        phaseBadge = s.phase === "error"
          ? '<span class="badge badge-danger">已中断</span>'
          : '<span class="badge badge-muted">已完成</span>';
      }

      const effortText = formatLiveEffort(s);
      const effortBadge = s.reasoning_effort
        ? `<span class="badge badge-info">思考: ${esc(effortText)}</span>`
        : `<span class="badge badge-muted">${esc(effortText)}</span>`;
      const ctxInfo = formatLiveContext(s);
      const cacheInfo = formatLiveCache(s);
      const outInfo = formatLiveOutput(s);
      const startedMs = s.started_at ? new Date(s.started_at).getTime() : now;
      const clockPrefix = s.phase === "waiting" ? "已等待" : "已耗时";
      const elapsedHTML = s.completed
        ? `<span class="live-elapsed">总耗时 ${esc(fmtLatencyMs(s.total_latency_ms || Math.max(0, now - startedMs)))}</span>`
        : `<span class="live-elapsed" data-live-started="${startedMs}" data-live-prefix="${clockPrefix}">${clockPrefix} ${Math.max(0, (now - startedMs) / 1000).toFixed(1)}s</span>`;
      const ttftVal = s.phase === "waiting"
        ? "等待中…"
        : (s.completed && !s.first_token_at ? "-" : fmtLatencyMs(s.ttft_ms));
      const ttftSub = s.phase === "waiting" ? "上游处理中" : "TTFT";
      const promptTxt = (s.last_user_prompt || "").trim() || "(无文本提示词)";
      const routedHint = s.routed_model_id && s.routed_model_id !== s.model_id ? `路由: ${s.routed_model_id}` : s.model_id;

      return `<div class="live-item" data-run-id="${esc(s.run_id)}">
        <div class="live-item-head">
          <div class="live-item-tags">
            ${phaseBadge}
            <span class="live-model-name" title="${esc(routedHint)}">${esc(s.model_id || "-")}</span>
            ${effortBadge}
            ${cacheBadge(s.cache_status)}
          </div>
          ${elapsedHTML}
        </div>
        <div class="live-prompt">${esc(promptTxt)}</div>
        <div class="live-metrics">
          <div class="live-metric">
            <span class="live-metric-label">上下文长度</span>
            <span class="live-metric-val">${esc(ctxInfo.val)}</span>
            <span class="live-metric-sub">${esc(ctxInfo.sub)}</span>
          </div>
          <div class="live-metric">
            <span class="live-metric-label">缓存命中率</span>
            <span class="live-metric-val ${cacheInfo.cls}">${esc(cacheInfo.val)}</span>
            <span class="live-metric-sub">${esc(cacheInfo.sub)}</span>
          </div>
          <div class="live-metric">
            <span class="live-metric-label">首字延迟</span>
            <span class="live-metric-val">${esc(ttftVal)}</span>
            <span class="live-metric-sub">${esc(ttftSub)}</span>
          </div>
          <div class="live-metric">
            <span class="live-metric-label">${s.completed ? "本次输出" : "实时输出"}</span>
            <span class="live-metric-val">${esc(outInfo.val)}</span>
            <span class="live-metric-sub">${esc(outInfo.sub)}</span>
          </div>
        </div>
      </div>`;
    }).join("");

    if (savedScrollTop.size > 0) {
      list.querySelectorAll(".live-item[data-run-id]").forEach((el) => {
        const prevTop = savedScrollTop.get(el.getAttribute("data-run-id"));
        if (prevTop > 0) {
          const p = el.querySelector(".live-prompt");
          if (p) p.scrollTop = prevTop;
        }
      });
    }

    syncLiveClockTimer(hasRunning);
    if (anyFinished) refreshDashboard();
  }

  function connectLiveSessionsStream() {
    if (typeof EventSource === "undefined") return;
    if (liveReconnectTimer) {
      clearTimeout(liveReconnectTimer);
      liveReconnectTimer = null;
    }
    if (liveEventSource) {
      try { liveEventSource.close(); } catch (_) {}
      liveEventSource = null;
    }

    const es = new EventSource("/api/live-sessions?stream=1");
    liveEventSource = es;

    es.onopen = () => {
      liveStreamConnected = true;
      liveReconnectDelayMs = 1000;
    };

    const handleSnapshot = (ev) => {
      try {
        const parsed = JSON.parse(ev.data || "{}");
        renderLiveSessions(parsed.sessions || []);
      } catch (_) {}
    };
    es.addEventListener("snapshot", handleSnapshot);
    es.onmessage = handleSnapshot;

    es.onerror = () => {
      liveStreamConnected = false;
      try { es.close(); } catch (_) {}
      if (liveEventSource === es) liveEventSource = null;
      const delay = liveReconnectDelayMs;
      liveReconnectDelayMs = Math.min(10000, Math.round(liveReconnectDelayMs * 1.6));
      liveReconnectTimer = setTimeout(connectLiveSessionsStream, delay);
    };
  }

  function renderModelStats(list) {
    const tbody = $("modelStatsBody");
    if (!list.length) {
      tbody.innerHTML = '<tr><td colspan="8" class="empty">当前时间范围内暂无模型调用数据</td></tr>';
      return;
    }
    tbody.innerHTML = list.map((m) => {
      const tk = m.tokens || {};
      const avgMs = m.requests > 0 ? Math.round(m.total_latency_ms / m.requests) : 0;
      const reused = Number(m.cache_hits || 0) + Number(m.cache_forks || 0) + Number(m.cache_resumes || 0);
      return `<tr>
        <td data-label="模型 ID" class="mono"><strong>${esc(m.model_id)}</strong></td>
        <td data-label="请求数" class="num">${fmtNum(m.requests)}${m.errors ? ` <span class="badge badge-danger">${m.errors} err</span>` : ""}</td>
        <td data-label="会话复用" class="num">${fmtNum(reused)} <span class="sub-cell">(${fmtPct(reused, m.requests)})</span></td>
        <td data-label="输入 Token" class="num">${fmtNum(tk.prompt_tokens)}</td>
        <td data-label="缓存命中" class="num text-green">${fmtNum(tk.cached_tokens)} <span class="sub-cell">(${fmtPct(tk.cached_tokens, tk.prompt_tokens)})</span></td>
        <td data-label="输出 / 思考" class="num">${fmtNum(tk.completion_tokens)} <span class="sub-cell">(思 ${fmtNum(tk.reasoning_tokens)})</span></td>
        <td data-label="总 Token" class="num"><strong>${fmtNum(tk.total_tokens)}</strong></td>
        <td data-label="平均耗时" class="num">${fmtNum(avgMs)} ms</td>
      </tr>`;
    }).join("");
  }

  function renderRecentTurns(list) {
    const box = $("recentTurnsList");
    if (!list.length) {
      box.innerHTML = '<div class="empty">当前时间范围内暂无请求记录</div>';
      return;
    }
    box.innerHTML = list.map((r) => {
      const tk = r.tokens || {};
      const statusBadge = r.error
        ? '<span class="badge badge-danger">错误</span>'
        : `<span class="badge badge-ok">${esc(r.finish_reason || "stop")}</span>`;
      return `
        <details class="req-item">
          <summary class="req-summary">
            <span class="req-col-time mono">${esc(fmtDateTime(r.timestamp))}</span>
            <span class="req-col-model mono">${esc(r.model_id || "-")}</span>
            <span class="req-col-cache">${cacheBadge(r.cache_status)}</span>
            <span class="req-col-tokens mono">总 <strong>${fmtNum(tk.total_tokens)}</strong> <span class="sub-cell">(缓 ${fmtNum(tk.cached_tokens)})</span></span>
            <span class="req-col-latency mono">${fmtNum(r.latency_ms)} ms</span>
            <span class="req-col-status">${statusBadge}</span>
          </summary>
          <div class="req-detail">
            <div class="req-kv">
              <span>Session ID</span>
              <strong>${esc(r.session_id || "-")} <button class="btn btn-secondary btn-xs" data-copy-text="${esc(r.session_id || "")}" type="button">复制</button></strong>
            </div>
            <div class="req-kv"><span>模式 / 传输格式</span><strong>${esc(r.mode || "gateway")} · ${r.stream ? "SSE" : "JSON"}</strong></div>
            <div class="req-kv"><span>前缀匹配消息</span><strong>${r.matched_messages} / ${r.total_messages}</strong></div>
            <div class="req-kv"><span>Token 拆分</span><strong>入 ${fmtNum(tk.prompt_tokens)} (缓 ${fmtNum(tk.cached_tokens)}) · 出 ${fmtNum(tk.completion_tokens)} (思 ${fmtNum(tk.reasoning_tokens)})</strong></div>
            ${r.error ? `<div class="req-err-box">${esc(r.error)}</div>` : ""}
          </div>
        </details>`;
    }).join("");
  }

  // Group sessions into conversation lineages (union-find via parent_session_id).
  // Each lineage displays ONE primary conversation card + a collapsible "已创建 X 个检查点" drawer.
  function groupSessionsByConversation(sessions) {
    const byId = new Map(sessions.map((s) => [s.session_id, s]));
    const parentOf = new Map();
    const findRoot = (id) => {
      let cur = id;
      const seen = new Set();
      while (cur && !seen.has(cur)) {
        seen.add(cur);
        const rec = byId.get(cur);
        if (!rec || !rec.parent_session_id || !byId.has(rec.parent_session_id)) break;
        cur = rec.parent_session_id;
      }
      return cur;
    };

    for (const s of sessions) {
      const rootId = findRoot(s.session_id);
      if (!parentOf.has(rootId)) parentOf.set(rootId, []);
      parentOf.get(rootId).push(s);
    }

    const groups = [];
    for (const [rootId, members] of parentOf.entries()) {
      // Pick the most recent active (preferring non-checkpoint / open) session as the primary display session
      const sorted = members.slice().sort((a, b) => {
        if (Boolean(a.is_checkpoint) !== Boolean(b.is_checkpoint)) {
          return a.is_checkpoint ? 1 : -1;
        }
        const ta = new Date(a.last_used_at || 0).getTime();
        const tb = new Date(b.last_used_at || 0).getTime();
        if (tb !== ta) return tb - ta;
        return (b.message_count || 0) - (a.message_count || 0);
      });
      const primary = sorted[0];
      const checkpoints = sorted.slice(1).sort((a, b) => {
        if ((b.message_count || 0) !== (a.message_count || 0)) {
          return (b.message_count || 0) - (a.message_count || 0);
        }
        return new Date(b.last_used_at || 0).getTime() - new Date(a.last_used_at || 0).getTime();
      });

      // Aggregate totals across the whole conversation lineage
      const agg = {
        turn_count: 0,
        hit_count: 0,
        total_tokens: 0,
        prompt_tokens: 0,
        cached_tokens: 0,
        open_count: 0,
        latest_used_at: primary.last_used_at,
      };
      for (const m of members) {
        const tk = m.tokens || {};
        agg.turn_count += Number(m.turn_count || 0);
        agg.hit_count += Number(m.hit_count || 0);
        agg.total_tokens += Number(tk.total_tokens || 0);
        agg.prompt_tokens += Number(tk.prompt_tokens || 0);
        agg.cached_tokens += Number(tk.cached_tokens || 0);
        if (m.open_in_acp) agg.open_count += 1;
        if (new Date(m.last_used_at || 0).getTime() > new Date(agg.latest_used_at || 0).getTime()) {
          agg.latest_used_at = m.last_used_at;
        }
      }

      groups.push({ rootId, primary, checkpoints, members, agg });
    }

    groups.sort((a, b) => new Date(b.agg.latest_used_at || 0).getTime() - new Date(a.agg.latest_used_at || 0).getTime());
    return groups;
  }

  function renderSessionsTable(sessions) {
    const allGroups = groupSessionsByConversation(sessions);
    if ($("navSessCount")) $("navSessCount").textContent = String(allGroups.length);

    const q = ($("sessionSearch").value || "").trim().toLowerCase();
    const groups = allGroups.filter((g) => {
      if (!q) return true;
      return g.members.some((s) =>
        (s.session_id || "").toLowerCase().includes(q) ||
        (s.model_id || "").toLowerCase().includes(q) ||
        (s.explicit_key || "").toLowerCase().includes(q)
      );
    });

    const summaryEl = $("sessionsSummary");
    if (summaryEl) {
      const totalCkpts = allGroups.reduce((acc, g) => acc + g.checkpoints.length, 0);
      summaryEl.textContent = `共 ${allGroups.length} 个对话（含 ${totalCkpts} 个检查点/历史分支）`;
    }

    const list = $("sessionsList");
    if (!groups.length) {
      list.innerHTML = '<div class="empty">没有匹配的会话</div>';
      return;
    }

    list.innerHTML = groups.map((g) => {
      const s = g.primary;
      const stateBadge = s.open_in_acp
        ? '<span class="badge badge-ok">热会话</span>'
        : '<span class="badge badge-info">可恢复</span>';
      const closeBtn = s.open_in_acp
        ? `<button class="btn btn-secondary btn-xs" data-close-sid="${esc(s.session_id)}" type="button">释放内存</button>`
        : "";
      const isOpen = expandedSessionGroups.has(g.rootId);

      const ckptSection = g.checkpoints.length > 0 ? `
        <details class="ckpt-collapse" data-group-id="${esc(g.rootId)}"${isOpen ? " open" : ""}>
          <summary class="ckpt-summary">
            <span class="ckpt-summary-left">
              <span class="badge badge-purple">已创建 ${g.checkpoints.length} 个检查点</span>
              <span class="muted">点击查看该对话的所有检查点与分叉记录</span>
            </span>
            <span class="ckpt-chevron" aria-hidden="true">
              <svg class="icon icon-sm" viewBox="0 0 24 24"><polyline points="6 9 12 15 18 9"/></svg>
            </span>
          </summary>
          <div class="ckpt-list">
            ${g.checkpoints.map((c) => {
              const cTk = c.tokens || {};
              const cState = c.open_in_acp
                ? '<span class="badge badge-ok">热</span>'
                : '<span class="badge badge-muted">休眠</span>';
              const cRole = c.is_checkpoint
                ? '<span class="badge badge-purple">检查点</span>'
                : '<span class="badge badge-info">历史分支</span>';
              const cClose = c.open_in_acp
                ? `<button class="btn btn-secondary btn-xs" data-close-sid="${esc(c.session_id)}" type="button">释放</button>`
                : "";
              return `<div class="ckpt-row">
                <div>${cRole} ${cState}</div>
                <div class="mono" title="${esc(c.session_id)}">
                  ${esc(shortId(c.session_id))}
                  <button class="btn btn-secondary btn-xs" data-copy-text="${esc(c.session_id)}" type="button">复制</button>
                </div>
                <span class="mono muted">${fmtNum(c.message_count)} 条消息</span>
                <span class="mono">Token ${fmtNum(cTk.total_tokens)}</span>
                <span class="mono muted">${esc(fmtDateTime(c.last_used_at))}</span>
                <div class="btn-group">${cClose}<button class="btn btn-danger-outline btn-xs" data-del-sid="${esc(c.session_id)}" type="button">删除</button></div>
              </div>`;
            }).join("")}
          </div>
        </details>` : "";

      return `<div class="sess-card">
        <div class="sess-main">
          <div class="sess-head">
            <div class="sess-head-left">
              ${stateBadge}
              <span class="sess-id-inline mono" title="${esc(s.session_id)}">
                <strong>${esc(shortId(s.session_id))}</strong>
                <button class="btn btn-secondary btn-xs" data-copy-text="${esc(s.session_id)}" type="button">复制</button>
              </span>
              <span class="badge badge-muted">${esc(s.model_id || "-")}</span>
              <span class="badge badge-muted">${esc(s.mode || "gateway")}</span>
              ${s.explicit_key ? `<span class="sub-cell mono">key: ${esc(s.explicit_key)}</span>` : ""}
            </div>
            <div class="btn-group">
              ${closeBtn}
              <button class="btn btn-danger-outline btn-xs" data-del-sid="${esc(s.session_id)}" type="button">删除</button>
            </div>
          </div>
          <div class="sess-metrics">
            <div class="sess-metric"><span>轮次 / 消息 / 复用</span><strong>${fmtNum(g.agg.turn_count)} 轮 · ${fmtNum(s.message_count)} 条 · ${fmtNum(g.agg.hit_count)} 次</strong></div>
            <div class="sess-metric"><span>累计总 Token</span><strong>${fmtNum(g.agg.total_tokens)}</strong></div>
            <div class="sess-metric"><span>缓存读取 / 输入</span><strong class="text-green">${fmtNum(g.agg.cached_tokens)} <span class="sub-cell">(${fmtPct(g.agg.cached_tokens, g.agg.prompt_tokens)})</span></strong></div>
            <div class="sess-metric"><span>最后活跃</span><strong>${esc(fmtDateTime(g.agg.latest_used_at))}</strong></div>
          </div>
        </div>
        ${ckptSection}
      </div>`;
    }).join("");

    list.querySelectorAll("details.ckpt-collapse").forEach((det) => {
      det.addEventListener("toggle", () => {
        const gid = det.getAttribute("data-group-id");
        if (!gid) return;
        if (det.open) expandedSessionGroups.add(gid);
        else expandedSessionGroups.delete(gid);
      });
    });
  }

  function renderModelsTab(models, modelStats) {
    const statsMap = {};
    for (const ms of modelStats) statsMap[ms.model_id] = ms;

    const chips = [];
    if (models.default_model) chips.push(`<span class="badge badge-purple">默认: ${esc(models.default_model)}</span>`);
    chips.push('<span class="badge badge-info">API 仅暴露原名模型 · auto → medium · 严格校验档位</span>');
    if ((models.thought_levels || []).length) {
      chips.push(`<span class="badge badge-muted">上游档位集合: ${models.thought_levels.map((l) => esc(l.value)).join(" / ")}</span>`);
    }
    if (models.warning) chips.push(`<span class="badge badge-warn">${esc(models.warning)}</span>`);
    $("thoughtLevelsBar").innerHTML = chips.join("");

    const aggregateSpecStats = (spec) => {
      const keys = new Set([spec.id]);
      if (spec.direct_model_id) keys.add(spec.direct_model_id);
      if (spec.variants) {
        for (const vid of Object.values(spec.variants)) keys.add(vid);
      }
      let requests = 0;
      let totalTokens = 0;
      for (const k of keys) {
        const st = statsMap[k];
        if (!st) continue;
        requests += Number(st.requests || 0);
        totalTokens += Number((st.tokens && st.tokens.total_tokens) || 0);
      }
      return { requests, totalTokens };
    };

    const rows = [];
    const exposed = models.exposed_models || [];
    for (const sp of exposed) {
      const levels = Array.isArray(sp.supported_levels) ? sp.supported_levels : [];
      const levelText = levels.length
        ? `档位: ${levels.join(" / ")} (auto → medium)`
        : "无思考档位";
      const agg = aggregateSpecStats(sp);
      rows.push({
        id: sp.id,
        desc: `${sp.name || sp.id} · ${levelText}`,
        kind: "base",
        label: levels.length ? "原名模型" : "原名模型 (直连)",
        badge: "badge-ok",
        requests: agg.requests,
        totalTokens: agg.totalTokens,
      });
    }
    const aliases = models.aliases || {};
    for (const k of Object.keys(aliases).sort()) {
      const st = statsMap[k] || statsMap[aliases[k]];
      rows.push({
        id: k,
        desc: "→ " + aliases[k],
        kind: "alias",
        label: "配置别名",
        badge: "badge-purple",
        requests: st ? Number(st.requests || 0) : 0,
        totalTokens: st && st.tokens ? Number(st.tokens.total_tokens || 0) : 0,
      });
    }

    const q = ($("modelSearch").value || "").trim().toLowerCase();
    const tf = $("modelTypeFilter").value || "all";
    const filtered = rows.filter((r) => (tf === "all" || r.kind === tf) && (!q || r.id.toLowerCase().includes(q) || (r.desc || "").toLowerCase().includes(q)));

    const tbody = $("modelsBody");
    if (!filtered.length) {
      tbody.innerHTML = '<tr><td colspan="6" class="empty">没有匹配的模型</td></tr>';
      return;
    }
    tbody.innerHTML = filtered.map((r) => {
      return `<tr>
        <td data-label="模型 ID" class="mono"><strong>${esc(r.id)}</strong></td>
        <td data-label="名称 / 映射">${esc(r.desc || "-")}</td>
        <td data-label="类型"><span class="badge ${r.badge}">${r.label}</span></td>
        <td data-label="请求数" class="num">${fmtNum(r.requests)}</td>
        <td data-label="累计 Token" class="num">${fmtNum(r.totalTokens)}</td>
        <td data-label="操作"><button class="btn btn-secondary btn-xs" data-copy-text="${esc(r.id)}" type="button">复制 ID</button></td>
      </tr>`;
    }).join("");
  }

  function renderSnippets(models) {
    const baseUrl = window.location.origin + "/v1";
    $("apiBaseUrlText").textContent = baseUrl;
    const exposedFirst = models.exposed_models && models.exposed_models[0] && models.exposed_models[0].id;
    const sample = models.default_model || exposedFirst || "gemini-4-neon";
    $("pythonSnippet").textContent = `from openai import OpenAI\n\nclient = OpenAI(base_url="${baseUrl}", api_key="<你的 API Key>")\nresp = client.chat.completions.create(\n    model="${sample}",\n    reasoning_effort="medium",  # 可选: auto / low / medium / high / xhigh (视模型支持)\n    messages=[{"role": "user", "content": "Hello!"}],\n)\nprint(resp.choices[0].message.content)`;
  }

  function populateModelDatalist(models) {
    const dl = $("availableModelsDatalist");
    if (!dl) return;
    const ids = new Set();
    for (const sp of models.exposed_models || []) ids.add(sp.id);
    if (ids.size === 0) {
      for (const b of models.base_models || []) ids.add(b.value);
    }
    dl.innerHTML = Array.from(ids).map((id) => `<option value="${esc(id)}"></option>`).join("");
  }

  // ---------- Visual Alias Editor & Config ----------
  function renderAliasRows(aliasesObj) {
    const list = $("aliasList");
    const entries = Object.entries(aliasesObj || {}).sort((a, b) => a[0].localeCompare(b[0]));
    if (!entries.length) {
      list.innerHTML = '<div class="muted">暂无模型别名，点击右上角「+ 新增映射」添加。</div>';
      return;
    }
    list.innerHTML = entries.map(([k, v]) => aliasRowHTML(k, v)).join("");
  }

  function aliasRowHTML(aliasKey, targetVal) {
    return `<div class="alias-row">
      <input class="input mono alias-key" type="text" value="${esc(aliasKey)}" placeholder="客户端模型名 (如 gpt-4o)">
      <span class="alias-arrow">→</span>
      <input class="input mono alias-target" type="text" list="availableModelsDatalist" value="${esc(targetVal)}" placeholder="目标 AGY 模型 ID">
      <button class="btn btn-danger-outline btn-xs btn-del-alias" type="button">删除</button>
    </div>`;
  }

  function collectAliasesFromDOM() {
    const out = {};
    document.querySelectorAll("#aliasList .alias-row").forEach((row) => {
      const k = (row.querySelector(".alias-key").value || "").trim();
      const v = (row.querySelector(".alias-target").value || "").trim();
      if (k && v) out[k] = v;
    });
    return out;
  }

  function updateApiKeyStatusUI(configured) {
    apiKeyConfigured = Boolean(configured);
    const badge = $("apiKeyStatusBadge");
    if (badge) {
      badge.textContent = apiKeyConfigured ? "已配置（受保护）" : "未配置";
      badge.className = apiKeyConfigured ? "badge badge-ok" : "badge badge-warn";
    }
    const oldGroup = $("oldApiKeyGroup");
    const oldInput = $("oldApiKeyInput");
    if (oldGroup && oldInput) {
      oldGroup.classList.toggle("hidden", !apiKeyConfigured);
      oldInput.required = apiKeyConfigured;
      if (!apiKeyConfigured) oldInput.value = "";
    }
  }

  async function loadConfig() {
    try {
      const res = await apiFetch("/api/config");
      const cfg = res.config || {};
      $("cfgPathLabel").textContent = res.config_path || "./config.json";
      updateApiKeyStatusUI(Boolean(res.api_key_configured));
      fillConfigForm(cfg);
      savedConfigSnapshot = JSON.stringify(collectConfigFromForm());
      configLoaded = true;
      updateSaveBarVisibility();
    } catch (err) {
      showToast("加载配置失败: " + err.message, true);
    }
  }

  function fillConfigForm(cfg) {
    $("cfg_listen_addr").value = cfg.listen_addr || "";
    $("cfg_cors_allow_origin").value = cfg.cors_allow_origin || "*";
    $("cfg_webui_enabled").checked = cfg.webui_enabled !== false;
    $("cfg_webui_base_path").value = cfg.webui_base_path || "/ui";
    $("cfg_webui_require_api_key").checked = cfg.webui_require_api_key !== false;
    $("cfg_debug").checked = Boolean(cfg.debug);
    $("cfg_agy_bin").value = cfg.agy_bin || "";
    if ($("cfg_isolated_data_dir")) $("cfg_isolated_data_dir").value = cfg.isolated_data_dir || "./agy-isolated";
    if ($("cfg_auto_failover")) $("cfg_auto_failover").checked = Boolean(cfg.auto_failover);
    if ($("cfg_auto_failover_cooldown_seconds")) $("cfg_auto_failover_cooldown_seconds").value = Number.isFinite(cfg.auto_failover_cooldown_seconds) && cfg.auto_failover_cooldown_seconds >= 10 ? cfg.auto_failover_cooldown_seconds : 300;
    $("cfg_agy_extra_args").value = (cfg.agy_extra_args || []).join("\n");
    $("cfg_minimal_system_prompt").checked = Boolean(cfg.minimal_system_prompt);
    $("cfg_default_mode").value = cfg.default_mode || "gateway";
    $("cfg_thinking_format").value = cfg.thinking_format || "reasoning_content";
    $("cfg_default_model").value = cfg.default_model || "";
    $("cfg_stream_include_usage").checked = cfg.stream_include_usage_by_default !== false;
    $("cfg_workspace_dir").value = cfg.workspace_dir || "";
    $("cfg_gateway_workspace_dir").value = cfg.gateway_workspace_dir || "/tmp/agy-acp-gateway-workspace";
    $("cfg_session_store_path").value = cfg.session_store_path || "./sessions.json";
    $("cfg_fork_checkpoints").checked = cfg.fork_checkpoints !== false;
    $("cfg_checkpoint_depth").value = Number.isFinite(cfg.checkpoint_depth) && cfg.checkpoint_depth >= 1 ? cfg.checkpoint_depth : 5;
    $("cfg_rp_warm_regen").checked = Boolean(cfg.rp_warm_regen);
    $("cfg_rp_tail_edit_continuity").checked = Boolean(cfg.rp_tail_edit_continuity);
    $("cfg_rp_system_drift_delta").checked = Boolean(cfg.rp_system_drift_delta);
    $("cfg_max_open_sessions").value = cfg.max_open_sessions || 64;
    $("cfg_idle_close_ttl_seconds").value = cfg.idle_close_ttl_seconds || 1800;
    $("cfg_session_persist_ttl_seconds").value = cfg.session_persist_ttl_seconds || 86400;
    $("cfg_janitor_interval_seconds").value = cfg.janitor_interval_seconds || 60;
    $("cfg_recent_requests_limit").value = cfg.recent_requests_limit || 2000;
    $("cfg_request_timeout_seconds").value = cfg.request_timeout_seconds || 600;
    $("cfg_prompt_chunk_max_bytes").value = Number.isFinite(cfg.prompt_chunk_max_bytes) ? cfg.prompt_chunk_max_bytes : 153600;
    $("cfg_sse_heartbeat_seconds").value = Number.isFinite(cfg.sse_heartbeat_seconds) ? cfg.sse_heartbeat_seconds : 15;
    $("cfg_quota_cache_ttl_seconds").value = Number.isFinite(cfg.quota_cache_ttl_seconds) ? cfg.quota_cache_ttl_seconds : 60;
    renderAliasRows(cfg.model_aliases || {});
    updateConfigPreview();
  }

  function collectConfigFromForm() {
    const extraArgs = $("cfg_agy_extra_args").value.split(/\r?\n/).map((s) => s.trim()).filter(Boolean);
    const numOr = (id, min, fallback) => {
      const n = parseInt($(id).value, 10);
      return Number.isFinite(n) && n >= min ? n : fallback;
    };
    return {
      listen_addr: $("cfg_listen_addr").value.trim(),
      cors_allow_origin: $("cfg_cors_allow_origin").value.trim() || "*",
      webui_enabled: $("cfg_webui_enabled").checked,
      webui_base_path: $("cfg_webui_base_path").value.trim() || "/ui",
      webui_require_api_key: $("cfg_webui_require_api_key").checked,
      agy_bin: $("cfg_agy_bin").value.trim(),
      isolated_data_dir: $("cfg_isolated_data_dir") ? $("cfg_isolated_data_dir").value.trim() : "./agy-isolated",
      auto_failover: $("cfg_auto_failover") ? $("cfg_auto_failover").checked : false,
      auto_failover_cooldown_seconds: $("cfg_auto_failover_cooldown_seconds") ? numOr("cfg_auto_failover_cooldown_seconds", 10, 300) : 300,
      agy_extra_args: extraArgs,
      minimal_system_prompt: $("cfg_minimal_system_prompt").checked,
      default_mode: $("cfg_default_mode").value,
      thinking_format: $("cfg_thinking_format").value,
      default_model: $("cfg_default_model").value.trim(),
      model_aliases: collectAliasesFromDOM(),
      stream_include_usage_by_default: $("cfg_stream_include_usage").checked,
      workspace_dir: $("cfg_workspace_dir").value.trim(),
      gateway_workspace_dir: $("cfg_gateway_workspace_dir").value.trim(),
      session_store_path: $("cfg_session_store_path").value.trim(),
      fork_checkpoints: $("cfg_fork_checkpoints").checked,
      checkpoint_depth: numOr("cfg_checkpoint_depth", 1, 5),
      rp_warm_regen: $("cfg_rp_warm_regen").checked,
      rp_tail_edit_continuity: $("cfg_rp_tail_edit_continuity").checked,
      rp_system_drift_delta: $("cfg_rp_system_drift_delta").checked,
      max_open_sessions: numOr("cfg_max_open_sessions", 1, 64),
      idle_close_ttl_seconds: numOr("cfg_idle_close_ttl_seconds", 1, 1800),
      session_persist_ttl_seconds: numOr("cfg_session_persist_ttl_seconds", 1, 86400),
      janitor_interval_seconds: numOr("cfg_janitor_interval_seconds", 1, 60),
      recent_requests_limit: numOr("cfg_recent_requests_limit", 1, 2000),
      request_timeout_seconds: numOr("cfg_request_timeout_seconds", 1, 600),
      prompt_chunk_max_bytes: numOr("cfg_prompt_chunk_max_bytes", 0, 153600),
      sse_heartbeat_seconds: numOr("cfg_sse_heartbeat_seconds", 0, 15),
      quota_cache_ttl_seconds: numOr("cfg_quota_cache_ttl_seconds", 5, 60),
      debug: $("cfg_debug").checked,
    };
  }

  function updateConfigPreview() {
    const cfg = collectConfigFromForm();
    $("cfgJsonPreview").textContent = JSON.stringify(Object.assign({ api_key: apiKeyConfigured ? "<protected>" : "" }, cfg), null, 2);
    updateSaveBarVisibility();
  }

  function updateSaveBarVisibility(activeView) {
    const bar = $("saveBar");
    if (!bar) return;
    const inSettings = activeView ? activeView === "settings" : $("view-settings").classList.contains("active");
    const dirty = configLoaded && JSON.stringify(collectConfigFromForm()) !== savedConfigSnapshot;
    bar.classList.toggle("hidden", !(inSettings && dirty));
  }

  async function saveConfig() {
    const payload = collectConfigFromForm();
    try {
      const res = await apiFetch("/api/config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      if (typeof res.api_key_configured === "boolean") updateApiKeyStatusUI(res.api_key_configured);
      fillConfigForm(res.config || payload);
      savedConfigSnapshot = JSON.stringify(collectConfigFromForm());
      updateSaveBarVisibility();
      showToast(res.restart_required ? "已保存（部分启动项需重启生效）" : "配置已保存并热生效");
      refreshDashboard();
      if (accountsLoaded) refreshAccounts(false, false);
    } catch (err) {
      showToast("保存失败: " + err.message, true);
    }
  }

  async function submitChangeApiKey(e) {
    e.preventDefault();
    const alertEl = $("apiKeyAlert");
    alertEl.classList.add("hidden");
    const oldKey = $("oldApiKeyInput").value.trim();
    const newKey = $("newApiKeyInput").value.trim();
    const confirmKey = $("confirmApiKeyInput").value.trim();
    if (apiKeyConfigured && !oldKey) { alertEl.textContent = "请输入旧 API Key"; alertEl.classList.remove("hidden"); return; }
    if (!newKey) { alertEl.textContent = "请输入新 API Key"; alertEl.classList.remove("hidden"); return; }
    if (newKey !== confirmKey) { alertEl.textContent = "两次输入的新 API Key 不一致"; alertEl.classList.remove("hidden"); return; }

    const btn = $("btnChangeApiKey");
    btn.disabled = true;
    btn.textContent = "正在修改...";
    try {
      const res = await apiFetch("/api/auth/api-key", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ old_api_key: oldKey, new_api_key: newKey, confirm_api_key: confirmKey }),
      });
      $("oldApiKeyInput").value = "";
      $("newApiKeyInput").value = "";
      $("confirmApiKeyInput").value = "";
      updateApiKeyStatusUI(Boolean(res.api_key_configured));
      updateConfigPreview();
      showToast("API Key 已更新并刷新登录态");
    } catch (err) {
      alertEl.textContent = err.message || "修改失败";
      alertEl.classList.remove("hidden");
    } finally {
      btn.disabled = false;
      btn.textContent = "确认修改 API Key";
    }
  }

  function setupAutoRefresh() {
    clearInterval(timerId);
    const ms = parseInt($("refreshInterval").value, 10);
    if (ms > 0) timerId = setInterval(refreshDashboard, ms);
  }

  async function doLogout() {
    try { await fetch("/api/auth/logout", { method: "POST", credentials: "same-origin" }); } catch (_) {}
    window.location.href = "./login";
  }

  // ---------- Event Bindings ----------
  applyThemePref(getThemePref());
  $("btnThemeSidebar").addEventListener("click", cycleTheme);
  $("btnThemeTop").addEventListener("click", cycleTheme);
  $("btnLogoutSidebar").addEventListener("click", doLogout);
  $("btnLogoutTop").addEventListener("click", doLogout);

  document.querySelectorAll(".nav-item, .bottom-nav-item").forEach((el) => {
    el.addEventListener("click", () => switchView(el.getAttribute("data-view")));
  });
  document.querySelectorAll(".sub-tab").forEach((el) => {
    el.addEventListener("click", () => switchSettingsSubtab(el.getAttribute("data-subtab")));
  });

  $("refreshInterval").addEventListener("change", setupAutoRefresh);
  $("btnRefresh").addEventListener("click", () => { refreshDashboard(); refreshQuota(false); refreshAccounts(false, false); });
  $("btnReloadAccount").addEventListener("click", () => reloadAccount(false));
  $("btnRefreshQuota").addEventListener("click", () => refreshQuota(true));

  if ($("btnOpenLoginModal")) $("btnOpenLoginModal").addEventListener("click", () => openLoginModal(""));
  if ($("btnQuickAddAccount")) $("btnQuickAddAccount").addEventListener("click", () => openLoginModal(""));
  if ($("btnEmptyLoginAccount")) $("btnEmptyLoginAccount").addEventListener("click", () => openLoginModal(""));
  if ($("btnRefreshAllAccounts")) $("btnRefreshAllAccounts").addEventListener("click", () => refreshAccounts(true, true));
  if ($("accountsAutoFailoverToggle")) {
    $("accountsAutoFailoverToggle").addEventListener("change", (e) => {
      toggleAutoFailoverFromAccounts(Boolean(e.target.checked));
    });
  }
  if ($("quickAccountSelect")) {
    $("quickAccountSelect").addEventListener("change", (e) => {
      const targetId = e.target.value;
      if (targetId && (!lastAccountsData || targetId !== lastAccountsData.active_account_id)) {
        switchAccount(targetId, false);
      }
    });
  }
  if ($("btnCloseLoginModal")) $("btnCloseLoginModal").addEventListener("click", closeLoginModal);
  if ($("btnCancelLoginModal")) $("btnCancelLoginModal").addEventListener("click", closeLoginModal);
  if ($("btnRestartLoginFlow")) $("btnRestartLoginFlow").addEventListener("click", startLoginFlowInModal);
  if ($("btnCopyLoginUrl")) {
    $("btnCopyLoginUrl").addEventListener("click", () => {
      const u = $("loginAuthUrlInput") ? $("loginAuthUrlInput").value : "";
      if (u) copyText(u);
    });
  }
  if ($("accountLoginForm")) $("accountLoginForm").addEventListener("submit", submitLoginCode);
  if ($("accountLoginModal")) {
    $("accountLoginModal").addEventListener("click", (e) => {
      if (e.target === $("accountLoginModal")) closeLoginModal();
    });
  }
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && $("accountLoginModal") && !$("accountLoginModal").classList.contains("hidden")) {
      closeLoginModal();
    }
  });

  // Time filter
  const closeFilter = () => { if ($("timeFilterCollapse")) $("timeFilterCollapse").open = false; };
  document.querySelectorAll(".range-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      timeFilter.mode = btn.getAttribute("data-range") || "24h";
      closeFilter();
      refreshDashboard();
    });
  });
  $("btnApplyCustomRange").addEventListener("click", () => {
    let s = ($("filterStartDate").value || "").trim();
    let e = ($("filterEndDate").value || "").trim();
    if (!s && !e) { showToast("请先选择日期", true); return; }
    if (!s) { s = e; $("filterStartDate").value = s; }
    if (!e) e = s;
    if (s > e) { const t = s; s = e; e = t; $("filterStartDate").value = s; $("filterEndDate").value = e; }
    timeFilter = { mode: "custom", startDate: s, endDate: e };
    closeFilter();
    refreshDashboard();
  });

  // Search & filters
  $("sessionSearch").addEventListener("input", () => { if (lastDashboard) renderSessionsTable(lastDashboard.sessions || []); });
  $("modelSearch").addEventListener("input", () => { if (lastDashboard) renderModelsTab(lastDashboard.models || {}, lastDashboard.model_stats || []); });
  $("modelTypeFilter").addEventListener("change", () => { if (lastDashboard) renderModelsTab(lastDashboard.models || {}, lastDashboard.model_stats || []); });

  // Reset & Clear
  const resetHandler = async () => {
    if (!confirm("确认重置所有 Token、缓存命中和请求明细统计？（保留会话前缀缓存）")) return;
    try {
      await apiFetch("/api/stats/reset", { method: "POST" });
      showToast("统计已重置");
      refreshDashboard();
    } catch (err) {
      showToast("重置失败: " + err.message, true);
    }
  };
  $("btnResetStats").addEventListener("click", resetHandler);
  $("btnResetStatsOverview").addEventListener("click", resetHandler);

  $("btnClearSessions").addEventListener("click", async () => {
    if (!confirm("确认清空全部已缓存会话？")) return;
    try {
      const res = await apiFetch("/v1/sessions", { method: "DELETE" });
      showToast(`已清空 ${res.cleared || 0} 个会话`);
      refreshDashboard();
    } catch (err) {
      showToast("清空失败: " + err.message, true);
    }
  });

  // Visual Alias Editor events
  $("btnAddAlias").addEventListener("click", () => {
    const list = $("aliasList");
    if (list.querySelector(".muted")) list.innerHTML = "";
    list.insertAdjacentHTML("beforeend", aliasRowHTML("", ""));
    updateConfigPreview();
  });
  $("aliasList").addEventListener("click", (e) => {
    if (e.target.classList.contains("btn-del-alias")) {
      e.target.closest(".alias-row").remove();
      if (!$("aliasList").querySelector(".alias-row")) {
        $("aliasList").innerHTML = '<div class="muted">暂无模型别名，点击右上角「+ 新增映射」添加。</div>';
      }
      updateConfigPreview();
    }
  });

  $("configForm").addEventListener("input", updateConfigPreview);
  $("configForm").addEventListener("change", updateConfigPreview);
  $("btnSaveConfig").addEventListener("click", saveConfig);
  $("btnDiscardConfig").addEventListener("click", loadConfig);
  $("apiKeyForm").addEventListener("submit", submitChangeApiKey);

  // Delegated copy / close / delete / account actions
  document.body.addEventListener("click", async (e) => {
    const openLogin = e.target.getAttribute("data-open-login-modal");
    if (openLogin) { openLoginModal(""); return; }
    const switchId = e.target.getAttribute("data-switch-acct");
    if (switchId) { switchAccount(switchId, false); return; }
    const reloadActive = e.target.getAttribute("data-reload-active-acct");
    if (reloadActive) { reloadAccount(false); return; }
    const reloginLabel = e.target.getAttribute("data-relogin-acct");
    if (reloginLabel !== null) { openLoginModal(reloginLabel); return; }
    const labelAcctId = e.target.getAttribute("data-label-acct");
    if (labelAcctId) { editAccountLabel(labelAcctId, e.target.getAttribute("data-cur-label") || ""); return; }
    const removeAcctId = e.target.getAttribute("data-remove-acct");
    if (removeAcctId) { removeAccount(removeAcctId, e.target.getAttribute("data-acct-email") || removeAcctId, false); return; }

    const copyVal = e.target.getAttribute("data-copy-text");
    if (copyVal) { copyText(copyVal); return; }
    const copyTarget = e.target.getAttribute("data-copy-target");
    if (copyTarget && $(copyTarget)) { copyText($(copyTarget).textContent); return; }
    const closeSid = e.target.getAttribute("data-close-sid");
    if (closeSid) {
      try {
        await apiFetch("/api/sessions/close", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ session_id: closeSid }),
        });
        showToast("已释放会话内存");
        refreshDashboard();
      } catch (err) {
        showToast("操作失败: " + err.message, true);
      }
      return;
    }
    const delSid = e.target.getAttribute("data-del-sid");
    if (delSid) {
      try {
        await apiFetch("/v1/sessions?id=" + encodeURIComponent(delSid), { method: "DELETE" });
        showToast("已删除会话");
        refreshDashboard();
      } catch (err) {
        showToast("删除失败: " + err.message, true);
      }
    }
  });

  refreshDashboard();
  refreshQuota(false);
  refreshAccounts(false, false);
  connectLiveSessionsStream();
  setupAutoRefresh();
  setInterval(() => refreshQuota(false), 60000);
})();
