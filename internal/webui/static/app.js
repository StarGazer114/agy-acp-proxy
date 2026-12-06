(function () {
  // Remove any legacy plaintext API key previously cached in localStorage.
  try { localStorage.removeItem("agy_acp_api_key"); } catch (_) {}

  let timerId = null;
  let lastDashboard = null;
  let configLoaded = false;
  let apiKeyConfigured = true;
  let timeFilter = { mode: "24h", startDate: "", endDate: "" };

  const $ = (id) => document.getElementById(id);

  function showToast(msg, isError) {
    const el = $("toast");
    el.textContent = msg;
    el.style.borderColor = isError ? "rgba(239,68,68,0.6)" : "rgba(16,185,129,0.5)";
    el.classList.remove("hidden");
    clearTimeout(el._hideTimer);
    el._hideTimer = setTimeout(() => el.classList.add("hidden"), 2800);
  }

  function fmtNum(n) {
    return Number(n || 0).toLocaleString("en-US");
  }

  function fmtPct(num, den) {
    if (!den || den <= 0) return "0.0%";
    return ((num / den) * 100).toFixed(1) + "%";
  }

  function fmtTime(iso) {
    if (!iso) return "-";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString("zh-CN", { hour12: false });
  }

  function pad2(n) {
    return String(n).padStart(2, "0");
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
    return d.toLocaleTimeString("zh-CN", { hour12: false });
  }

  function fmtDurationSec(sec) {
    const s = Math.max(0, Number(sec || 0));
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const rem = Math.floor(s % 60);
    if (h > 0) return `${h}h ${m}m ${rem}s`;
    if (m > 0) return `${m}m ${rem}s`;
    return `${rem}s`;
  }

  function fmtResetCountdown(iso) {
    if (!iso) return "动态窗口 / 无固定重置";
    const t = new Date(iso).getTime();
    if (Number.isNaN(t)) return iso;
    const diffMs = t - Date.now();
    if (diffMs <= 0) return "已到达重置时间（等待下一次请求刷新）";
    const totalMin = Math.floor(diffMs / 60000);
    const days = Math.floor(totalMin / (60 * 24));
    const hours = Math.floor((totalMin % (60 * 24)) / 60);
    const mins = totalMin % 60;
    if (days > 0) return `${days}天 ${hours}小时后重置`;
    if (hours > 0) return `${hours}小时 ${mins}分后重置`;
    return `${Math.max(1, mins)}分钟后重置`;
  }

  function quotaColorClass(pct) {
    const v = Number(pct || 0);
    if (v >= 50) return "quota-ok";
    if (v >= 20) return "quota-warn";
    return "quota-danger";
  }

  function esc(s) {
    return String(s == null ? "" : s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function shortId(id) {
    if (!id || id.length <= 14) return id || "-";
    return id.slice(0, 8) + "..." + id.slice(-4);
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
      throw new Error(msg);
    }
    return data;
  }

  function cacheBadge(status) {
    if (status === "HIT") return '<span class="badge badge-ok">HIT</span>';
    if (status === "FORKED") return '<span class="badge badge-purple">FORKED</span>';
    if (status === "RESUMED") return '<span class="badge badge-info">RESUMED</span>';
    return '<span class="badge badge-warn">MISS</span>';
  }

  function parseLocalDateBound(dateStr, endOfDay) {
    const parts = (dateStr || "").split("-").map((v) => parseInt(v, 10));
    if (parts.length !== 3 || parts.some((v) => Number.isNaN(v))) return null;
    if (endOfDay) {
      return new Date(parts[0], parts[1] - 1, parts[2], 23, 59, 59, 999);
    }
    return new Date(parts[0], parts[1] - 1, parts[2], 0, 0, 0, 0);
  }

  function resolveDashboardRange() {
    const now = new Date();
    const todayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0);
    const todayEnd = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 23, 59, 59, 999);

    if (timeFilter.mode === "all") {
      return { query: "", label: "全部历史累计" };
    }
    if (timeFilter.mode === "today") {
      const qs = `?from=${encodeURIComponent(todayStart.toISOString())}&to=${encodeURIComponent(todayEnd.toISOString())}`;
      return { query: qs, label: `今天 (${fmtDateInput(now)})` };
    }
    if (timeFilter.mode === "7d") {
      const start = new Date(todayStart.getTime() - 6 * 24 * 3600 * 1000);
      const qs = `?from=${encodeURIComponent(start.toISOString())}&to=${encodeURIComponent(todayEnd.toISOString())}`;
      return { query: qs, label: `近 7 天 (${fmtDateInput(start)} ~ ${fmtDateInput(now)})` };
    }
    if (timeFilter.mode === "custom" && timeFilter.startDate) {
      const endStr = timeFilter.endDate || timeFilter.startDate;
      const from = parseLocalDateBound(timeFilter.startDate, false);
      const to = parseLocalDateBound(endStr, true);
      if (from && to) {
        const qs = `?from=${encodeURIComponent(from.toISOString())}&to=${encodeURIComponent(to.toISOString())}`;
        const label = timeFilter.startDate === endStr
          ? `指定日期 (${timeFilter.startDate})`
          : `自定义区间 (${timeFilter.startDate} ~ ${endStr})`;
        return { query: qs, label };
      }
    }
    // Default: last 24 hours
    const from24 = new Date(now.getTime() - 24 * 3600 * 1000);
    const qs = `?from=${encodeURIComponent(from24.toISOString())}&to=${encodeURIComponent(now.toISOString())}`;
    return { query: qs, label: "最近 24 小时" };
  }

  function syncRangeButtonsUI(label) {
    document.querySelectorAll(".range-btn").forEach((btn) => {
      btn.classList.toggle("active", btn.getAttribute("data-range") === timeFilter.mode);
    });
    const el = $("activeRangeLabel");
    if (el && label) {
      el.textContent = label;
    }
  }

  async function refreshDashboard() {
    try {
      const range = resolveDashboardRange();
      syncRangeButtonsUI(range.label);
      const data = await apiFetch("/api/dashboard" + range.query);
      lastDashboard = data;
      $("bannerAlert").classList.add("hidden");
      renderDashboard(data);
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
      const url = force ? "/api/quota?refresh=1" : "/api/quota";
      const data = await apiFetch(url);
      renderQuota(data);
      if (force) {
        showToast(data.available ? "已刷新 AGY 账号额度" : ("额度刷新失败: " + (data.error || "未知错误")), !data.available);
      }
    } catch (err) {
      const qAlert = $("quotaAlert");
      qAlert.textContent = "查询 AGY 账号额度失败: " + err.message;
      qAlert.classList.remove("hidden");
      $("quotaUpdatedAt").textContent = "查询失败";
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "刷新额度";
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
      if ((p.pool_name || "").toLowerCase().includes(keyword)) {
        return p;
      }
    }
    return null;
  }

  function renderQuota(data) {
    const account = data.account || {};
    const metaChips = [];
    if (account.tier_name) {
      metaChips.push(`<span class="badge badge-purple">${esc(account.tier_name)}</span>`);
    }
    if (account.email) {
      metaChips.push(`<span class="badge badge-info">${esc(account.email)}</span>`);
    }
    if (account.auth_method) {
      metaChips.push(`<span class="badge badge-muted">${esc(account.auth_method)}</span>`);
    }
    if (account.token_expired) {
      metaChips.push(`<span class="badge badge-warn">Token 待续期</span>`);
    }
    $("quotaAccountMeta").innerHTML = metaChips.join("");

    const cacheLabel = data.from_cache ? `缓存 (${data.cache_ttl_seconds || 60}s)` : "实时";
    $("quotaUpdatedAt").textContent = data.fetched_at
      ? `${cacheLabel} · 更新于 ${fmtShortTime(data.fetched_at)}`
      : cacheLabel;

    const alertEl = $("quotaAlert");
    const alerts = [];
    if (data.error) alerts.push(data.error);
    if (Array.isArray(data.warnings) && data.warnings.length) {
      alerts.push("部分接口告警: " + data.warnings.join("；"));
    }
    if (alerts.length) {
      alertEl.textContent = alerts.join(" | ");
      alertEl.classList.remove("hidden");
    } else {
      alertEl.classList.add("hidden");
    }

    const credits = data.credits || [];
    const creditsRow = $("quotaCreditsRow");
    if (credits.length) {
      creditsRow.innerHTML = credits.map((c) =>
        `<span class="badge badge-ok">${esc(c.credit_type || "AI Credits")}: ${esc(c.credit_amount || "0")}</span>`
      ).join("");
      creditsRow.classList.remove("hidden");
    } else {
      creditsRow.innerHTML = "";
      creditsRow.classList.add("hidden");
    }

    const groups = data.groups || [];
    const pools = data.pools || [];

    const gemWeeklyBucket = findGroupBucket(groups, "gemini", "weekly");
    const gem5hBucket = findGroupBucket(groups, "gemini", "5h");
    const gemPool = findPool(pools, "gemini");

    const claudeWeeklyBucket = findGroupBucket(groups, "claude", "weekly");
    const claude5hBucket = findGroupBucket(groups, "claude", "5h");
    const claudePool = findPool(pools, "claude");

    const rows = [
      gemWeeklyBucket
        ? {
            label: "Gemini 周额度",
            available: true,
            pct: Number(gemWeeklyBucket.remaining_percent || 0),
            resetTime: gemWeeklyBucket.reset_time || "",
          }
        : { label: "Gemini 周额度", available: false },
      gem5hBucket
        ? {
            label: "Gemini 5h 额度",
            available: true,
            pct: Number(gem5hBucket.remaining_percent || 0),
            resetTime: gem5hBucket.reset_time || (gemPool && gemPool.reset_time) || "",
          }
        : gemPool
          ? {
              label: "Gemini 5h 额度",
              available: true,
              pct: Number(gemPool.remaining_percent || 0),
              resetTime: gemPool.reset_time || "",
            }
          : { label: "Gemini 5h 额度", available: false },
      claudeWeeklyBucket
        ? {
            label: "Claude 周额度",
            available: true,
            pct: Number(claudeWeeklyBucket.remaining_percent || 0),
            resetTime: claudeWeeklyBucket.reset_time || "",
          }
        : { label: "Claude 周额度", available: false },
      claude5hBucket
        ? {
            label: "Claude 5h 额度",
            available: true,
            pct: Number(claude5hBucket.remaining_percent || 0),
            resetTime: claude5hBucket.reset_time || (claudePool && claudePool.reset_time) || "",
          }
        : claudePool
          ? {
              label: "Claude 5h 额度",
              available: true,
              pct: Number(claudePool.remaining_percent || 0),
              resetTime: claudePool.reset_time || "",
            }
          : { label: "Claude 5h 额度", available: false },
    ];

    $("quotaList").innerHTML = rows.map((row) => {
      if (!row.available) {
        return `
          <div class="quota-row">
            <div class="quota-row-top">
              <span class="quota-row-title">${esc(row.label)}</span>
              <div class="quota-row-right">
                <span class="quota-row-reset">上游未下发</span>
                <span class="quota-pct quota-na">--</span>
              </div>
            </div>
            <div class="quota-bar-track">
              <div class="quota-bar-fill quota-na" style="width:0%"></div>
            </div>
          </div>
        `;
      }
      const pct = Math.max(0, Math.min(100, Number(row.pct || 0)));
      const cls = quotaColorClass(pct);
      const resetText = row.resetTime ? fmtResetCountdown(row.resetTime) : "满额 / 动态重置";
      const resetTitle = row.resetTime ? fmtTime(row.resetTime) : "";
      return `
        <div class="quota-row">
          <div class="quota-row-top">
            <span class="quota-row-title">${esc(row.label)}</span>
            <div class="quota-row-right">
              <span class="quota-row-reset" title="${esc(resetTitle)}">${esc(resetText)}</span>
              <span class="quota-pct ${cls}">${pct.toFixed(1)}%</span>
            </div>
          </div>
          <div class="quota-bar-track">
            <div class="quota-bar-fill ${cls}" style="width:${pct}%"></div>
          </div>
        </div>
      `;
    }).join("");
  }

  function renderDashboard(data) {
    const health = data.health || {};
    const stats = data.stats || {};
    const tokens = stats.tokens || {};
    const models = data.models || {};
    const sessions = data.sessions || [];
    const modelStats = data.model_stats || [];
    const recent = data.recent_requests || [];

    // Header status
    const connBadge = $("connBadge");
    if (health.acp_connected) {
      connBadge.textContent = "ACP 已连接";
      connBadge.className = "badge badge-ok";
    } else {
      connBadge.textContent = "ACP 待连接 / 空闲";
      connBadge.className = "badge badge-warn";
    }

    const tierBadge = $("tierBadge");
    if (health.tier && health.tier.name) {
      tierBadge.textContent = health.tier.name;
      tierBadge.classList.remove("hidden");
    } else {
      tierBadge.classList.add("hidden");
    }

    const agentText = health.agent && health.agent.name ? `${health.agent.name} ${health.agent.version || ""}` : "等待初始化";
    $("subInfo").textContent = `本地 agy: ${health.agy_bin || "-"} · ${agentText} · 运行时长 ${fmtDurationSec(health.uptime_seconds)} · 配置 ${health.config_path || "./config.json"}`;

    $("tabSessCount").textContent = String(sessions.length);
    const totalListedModels = (models.available_models || []).length + (models.base_models || []).length + Object.keys(models.aliases || {}).length;
    $("tabModelCount").textContent = String((models.available_models || []).length);

    // KPIs
    $("kpiTotalTokens").textContent = fmtNum(tokens.total_tokens);
    $("kpiTotalSub").textContent = `输入 ${fmtNum(tokens.prompt_tokens)} · 输出 ${fmtNum(tokens.completion_tokens)}`;

    $("kpiCachedTokens").textContent = fmtNum(tokens.cached_tokens);
    $("kpiCachedSub").textContent = `Prompt 缓存命中率 ${fmtPct(tokens.cached_tokens, tokens.prompt_tokens)}`;

    $("kpiUncachedTokens").textContent = fmtNum(tokens.uncached_input_tokens);
    $("kpiReasoningSub").textContent = `思考推理 ${fmtNum(tokens.reasoning_tokens)} · 写入缓存 ${fmtNum(tokens.cached_write_tokens)}`;

    const reused = Number(stats.cache_hits || 0) + Number(stats.cache_forks || 0) + Number(stats.cache_resumes || 0);
    $("kpiSessionHitRate").textContent = fmtPct(reused, stats.total_requests);
    $("kpiSessionHitSub").textContent = `HIT ${stats.cache_hits || 0} · FORKED ${stats.cache_forks || 0} · RESUMED ${stats.cache_resumes || 0} · MISS ${stats.cache_misses || 0} · ERR ${stats.errors || 0}`;

    $("kpiSessionsPool").textContent = `${stats.open_sessions || 0} / ${stats.tracked_sessions || 0}`;
    $("kpiSessionsSub").textContent = `热会话 / 持久化可恢复 (${stats.session_store_path || "./sessions.json"})`;

    $("kpiModelOverview").textContent = `${(models.available_models || []).length} 个模型`;
    $("kpiModeSub").textContent = `默认模式: ${health.default_mode || "gateway"} · 思考: ${health.thinking_format || "reasoning_content"} · 总入口 ${totalListedModels}`;

    // Stacked breakdown bar
    const cached = Number(tokens.cached_tokens || 0);
    const uncached = Number(tokens.uncached_input_tokens || 0);
    const compTotal = Number(tokens.completion_tokens || 0);
    const reasoning = Number(tokens.reasoning_tokens || 0);
    const pureOut = Math.max(0, compTotal - reasoning);
    const barSum = cached + uncached + pureOut + reasoning;

    $("tokenBreakdownTotal").textContent = `总计 ${fmtNum(tokens.total_tokens)} Token`;
    $("legCached").textContent = `${fmtNum(cached)} (${fmtPct(cached, barSum)})`;
    $("legUncached").textContent = `${fmtNum(uncached)} (${fmtPct(uncached, barSum)})`;
    $("legOutput").textContent = `${fmtNum(pureOut)} (${fmtPct(pureOut, barSum)})`;
    $("legReasoning").textContent = `${fmtNum(reasoning)} (${fmtPct(reasoning, barSum)})`;

    const segs = $("tokenStackedBar").children;
    const vals = [cached, uncached, pureOut, reasoning];
    for (let i = 0; i < 4; i++) {
      segs[i].style.width = barSum > 0 ? `${(vals[i] / barSum) * 100}%` : "0%";
    }

    renderModelStats(modelStats);
    renderRecentTurns(recent);
    renderSessionsTable(sessions);
    renderModelsTab(models, modelStats);
    renderSnippets(models);
  }

  function renderModelStats(list) {
    const tbody = $("modelStatsBody");
    if (!list.length) {
      tbody.innerHTML = '<tr><td colspan="8" class="empty">暂无模型调用记录</td></tr>';
      return;
    }
    tbody.innerHTML = list.map((m) => {
      const tk = m.tokens || {};
      const avgMs = m.requests > 0 ? Math.round(m.total_latency_ms / m.requests) : 0;
      const reused = Number(m.cache_hits || 0) + Number(m.cache_forks || 0) + Number(m.cache_resumes || 0);
      return `<tr>
        <td data-label="模型 ID"><span class="mono">${esc(m.model_id)}</span></td>
        <td data-label="请求数" class="num">${fmtNum(m.requests)}${m.errors ? ` <span class="badge badge-danger">${m.errors} err</span>` : ""}</td>
        <td data-label="会话复用" class="num">${fmtNum(reused)} <span class="sub-cell">(${fmtPct(reused, m.requests)})</span></td>
        <td data-label="输入 Token" class="num">${fmtNum(tk.prompt_tokens)}</td>
        <td data-label="缓存命中" class="num accent-emerald">${fmtNum(tk.cached_tokens)} <span class="sub-cell">(${fmtPct(tk.cached_tokens, tk.prompt_tokens)})</span></td>
        <td data-label="输出 / 思考" class="num">${fmtNum(tk.completion_tokens)} <span class="sub-cell">(思 ${fmtNum(tk.reasoning_tokens)})</span></td>
        <td data-label="总 Token" class="num"><strong>${fmtNum(tk.total_tokens)}</strong></td>
        <td data-label="平均耗时" class="num">${fmtNum(avgMs)} ms</td>
      </tr>`;
    }).join("");
  }

  function renderRecentTurns(list) {
    const tbody = $("recentTurnsBody");
    if (!list.length) {
      tbody.innerHTML = '<tr><td colspan="10" class="empty">暂无请求记录</td></tr>';
      return;
    }
    tbody.innerHTML = list.map((r) => {
      const tk = r.tokens || {};
      const statusCell = r.error
        ? `<span class="badge badge-danger" title="${esc(r.error)}">错误</span>`
        : `<span class="badge badge-ok">${esc(r.finish_reason || "stop")}</span>`;
      return `<tr>
        <td data-label="日期时间" class="mono">${esc(fmtDateTime(r.timestamp))}</td>
        <td data-label="会话 ID"><span class="mono" title="${esc(r.session_id)}">${esc(shortId(r.session_id))}</span></td>
        <td data-label="模型" class="mono">${esc(r.model_id || "-")}</td>
        <td data-label="模式"><span class="badge badge-muted">${esc(r.mode)}</span></td>
        <td data-label="缓存状态">${cacheBadge(r.cache_status)}</td>
        <td data-label="前缀匹配" class="num">${r.matched_messages}/${r.total_messages}</td>
        <td data-label="格式">${r.stream ? "SSE" : "JSON"}</td>
        <td data-label="Token (缓存/总计)" class="num">${fmtNum(tk.cached_tokens)} / <strong>${fmtNum(tk.total_tokens)}</strong></td>
        <td data-label="耗时" class="num">${fmtNum(r.latency_ms)} ms</td>
        <td data-label="结果">${statusCell}</td>
      </tr>`;
    }).join("");
  }

  function renderSessionsTable(sessions) {
    const q = ($("sessionSearch").value || "").trim().toLowerCase();
    const filtered = sessions.filter((s) => {
      if (!q) return true;
      return (s.session_id || "").toLowerCase().includes(q) ||
        (s.model_id || "").toLowerCase().includes(q) ||
        (s.explicit_key || "").toLowerCase().includes(q);
    });

    const tbody = $("sessionsBody");
    if (!filtered.length) {
      tbody.innerHTML = '<tr><td colspan="10" class="empty">没有匹配的会话</td></tr>';
      return;
    }

    tbody.innerHTML = filtered.map((s) => {
      const tk = s.tokens || {};
      const avgMs = s.turn_count > 0 ? Math.round(s.total_latency_ms / s.turn_count) : 0;
      const stateBadge = s.open_in_acp
        ? '<span class="badge badge-ok">热会话 Open</span>'
        : '<span class="badge badge-info">休眠可恢复</span>';
      const checkpointBadge = s.is_checkpoint
        ? ' <span class="badge badge-purple" title="保留用于刷新/重写分叉">检查点</span>'
        : "";
      const closeBtn = s.open_in_acp
        ? `<button class="btn btn-secondary btn-xs" data-close-sid="${esc(s.session_id)}" type="button">释放内存</button>`
        : "";
      return `<tr>
        <td data-label="状态"><div>${stateBadge}${checkpointBadge}</div></td>
        <td data-label="Session ID">
          <div>
            <div class="mono" title="${esc(s.session_id)}">
              ${esc(shortId(s.session_id))}
              <button class="btn btn-secondary btn-xs" data-copy-text="${esc(s.session_id)}" type="button">复制</button>
            </div>
            ${s.explicit_key ? `<div class="sub-cell">key: ${esc(s.explicit_key)}</div>` : ""}
          </div>
        </td>
        <td data-label="模型 & 模式">
          <div>
            <div class="mono">${esc(s.model_id || "-")}</div>
            <div class="sub-cell">${esc(s.mode)} · ${esc(s.cwd)}</div>
          </div>
        </td>
        <td data-label="轮次 / 消息 / 命中" class="num">${fmtNum(s.turn_count)} 轮 / ${fmtNum(s.message_count)} 条 / 复用 ${fmtNum(s.hit_count)}</td>
        <td data-label="总 Token" class="num"><strong>${fmtNum(tk.total_tokens)}</strong></td>
        <td data-label="输入 (缓存)" class="num"><div>${fmtNum(tk.prompt_tokens)} <div class="sub-cell accent-emerald">缓存 ${fmtNum(tk.cached_tokens)} (${fmtPct(tk.cached_tokens, tk.prompt_tokens)})</div></div></td>
        <td data-label="输出 (思考)" class="num"><div>${fmtNum(tk.completion_tokens)} <div class="sub-cell">思考 ${fmtNum(tk.reasoning_tokens)}</div></div></td>
        <td data-label="平均耗时" class="num">${fmtNum(avgMs)} ms</td>
        <td data-label="最后活跃" class="mono">${esc(fmtTime(s.last_used_at))}</td>
        <td data-label="操作">
          <div class="btn-group">
            ${closeBtn}
            <button class="btn btn-danger-outline btn-xs" data-del-sid="${esc(s.session_id)}" type="button">删除</button>
          </div>
        </td>
      </tr>`;
    }).join("");
  }

  function renderModelsTab(models, modelStats) {
    const statsMap = {};
    for (const ms of modelStats) {
      statsMap[ms.model_id] = ms;
    }

    const levelsBar = $("thoughtLevelsBar");
    const levels = models.thought_levels || [];
    const defaultModel = models.default_model || "";
    const chips = [];
    if (defaultModel) {
      chips.push(`<span class="badge badge-purple">默认模型: ${esc(defaultModel)}</span>`);
    }
    if (levels.length) {
      chips.push(`<span class="badge badge-muted">支持 reasoning_effort: ${levels.map((l) => esc(l.value)).join(" / ")}</span>`);
    }
    if (models.warning) {
      chips.push(`<span class="badge badge-warn">${esc(models.warning)}</span>`);
    }
    levelsBar.innerHTML = chips.join("");

    const rows = [];
    for (const m of models.available_models || []) {
      rows.push({ id: m.modelId, desc: m.name, kind: "available", kindLabel: "标准模型", badge: "badge-ok" });
    }
    for (const b of models.base_models || []) {
      rows.push({ id: b.value, desc: b.name + " (动态思考档位)", kind: "base", kindLabel: "基础模型组", badge: "badge-info" });
    }
    const aliases = models.aliases || {};
    for (const alias of Object.keys(aliases).sort()) {
      rows.push({ id: alias, desc: "→ " + aliases[alias], kind: "alias", kindLabel: "配置别名", badge: "badge-purple" });
    }

    const q = ($("modelSearch").value || "").trim().toLowerCase();
    const typeFilter = $("modelTypeFilter").value || "all";
    const filtered = rows.filter((r) => {
      if (typeFilter !== "all" && r.kind !== typeFilter) return false;
      if (!q) return true;
      return r.id.toLowerCase().includes(q) || (r.desc || "").toLowerCase().includes(q);
    });

    const tbody = $("modelsBody");
    if (!filtered.length) {
      tbody.innerHTML = '<tr><td colspan="6" class="empty">没有匹配的模型</td></tr>';
      return;
    }
    tbody.innerHTML = filtered.map((r) => {
      const st = statsMap[r.id];
      const reqs = st ? st.requests : 0;
      const tot = st && st.tokens ? st.tokens.total_tokens : 0;
      return `<tr>
        <td data-label="模型 ID" class="mono"><strong>${esc(r.id)}</strong></td>
        <td data-label="显示名称 / 映射">${esc(r.desc || "-")}</td>
        <td data-label="类型"><span class="badge ${r.badge}">${r.kindLabel}</span></td>
        <td data-label="请求数" class="num">${fmtNum(reqs)}</td>
        <td data-label="累计 Token" class="num">${fmtNum(tot)}</td>
        <td data-label="操作"><button class="btn btn-secondary btn-xs" data-copy-text="${esc(r.id)}" type="button">复制 ID</button></td>
      </tr>`;
    }).join("");
  }

  function renderSnippets(models) {
    const baseUrl = window.location.origin + "/v1";
    $("apiBaseUrlText").textContent = baseUrl;
    const sampleModel = models.default_model ||
      ((models.available_models && models.available_models[0] && models.available_models[0].modelId) || "gemini-4-neon-high");
    $("pythonSnippet").textContent =
`from openai import OpenAI

client = OpenAI(base_url="${baseUrl}", api_key="<你的 API Key>")
resp = client.chat.completions.create(
    model="${sampleModel}",
    messages=[{"role": "user", "content": "Hello!"}],
)
print(resp.choices[0].message.content)`;
  }

  function updateApiKeyStatusUI(configured) {
    apiKeyConfigured = Boolean(configured);
    const statusText = $("cfgApiKeyStatus");
    if (statusText) {
      statusText.textContent = apiKeyConfigured
        ? "已配置（受保护，不在页面明文显示）"
        : "当前未配置 API Key（建议前往设置）";
    }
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
      configLoaded = true;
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
    $("cfg_agy_extra_args").value = (cfg.agy_extra_args || []).join("\n");
    $("cfg_default_mode").value = cfg.default_mode || "gateway";
    $("cfg_thinking_format").value = cfg.thinking_format || "reasoning_content";
    $("cfg_default_model").value = cfg.default_model || "";
    $("cfg_stream_include_usage").checked = cfg.stream_include_usage_by_default !== false;

    $("cfg_workspace_dir").value = cfg.workspace_dir || "";
    $("cfg_gateway_workspace_dir").value = cfg.gateway_workspace_dir || "/tmp/agy-acp-gateway-workspace";
    $("cfg_session_store_path").value = cfg.session_store_path || "./sessions.json";
    $("cfg_fork_checkpoints").checked = cfg.fork_checkpoints !== false;
    $("cfg_max_open_sessions").value = cfg.max_open_sessions || 64;
    $("cfg_idle_close_ttl_seconds").value = cfg.idle_close_ttl_seconds || 1800;
    $("cfg_session_persist_ttl_seconds").value = cfg.session_persist_ttl_seconds || 86400;
    $("cfg_janitor_interval_seconds").value = cfg.janitor_interval_seconds || 60;
    $("cfg_recent_requests_limit").value = cfg.recent_requests_limit || 100;
    $("cfg_request_timeout_seconds").value = cfg.request_timeout_seconds || 600;
    $("cfg_prompt_chunk_max_bytes").value = Number.isFinite(cfg.prompt_chunk_max_bytes) ? cfg.prompt_chunk_max_bytes : 153600;
    $("cfg_sse_heartbeat_seconds").value = Number.isFinite(cfg.sse_heartbeat_seconds) ? cfg.sse_heartbeat_seconds : 15;
    $("cfg_quota_cache_ttl_seconds").value = Number.isFinite(cfg.quota_cache_ttl_seconds) ? cfg.quota_cache_ttl_seconds : 60;

    $("cfg_model_aliases").value = JSON.stringify(cfg.model_aliases || {}, null, 2);
    updateConfigPreview();
  }

  function collectConfigFromForm() {
    let aliases = {};
    const rawAliases = $("cfg_model_aliases").value.trim();
    if (rawAliases) {
      aliases = JSON.parse(rawAliases);
      if (typeof aliases !== "object" || Array.isArray(aliases) || aliases === null) {
        throw new Error("model_aliases 必须是 JSON 对象");
      }
    }
    const extraArgs = $("cfg_agy_extra_args").value
      .split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean);

    return {
      listen_addr: $("cfg_listen_addr").value.trim(),
      cors_allow_origin: $("cfg_cors_allow_origin").value.trim() || "*",
      webui_enabled: $("cfg_webui_enabled").checked,
      webui_base_path: $("cfg_webui_base_path").value.trim() || "/ui",
      webui_require_api_key: $("cfg_webui_require_api_key").checked,
      agy_bin: $("cfg_agy_bin").value.trim(),
      agy_extra_args: extraArgs,
      default_mode: $("cfg_default_mode").value,
      thinking_format: $("cfg_thinking_format").value,
      default_model: $("cfg_default_model").value.trim(),
      model_aliases: aliases,
      stream_include_usage_by_default: $("cfg_stream_include_usage").checked,
      workspace_dir: $("cfg_workspace_dir").value.trim(),
      gateway_workspace_dir: $("cfg_gateway_workspace_dir").value.trim(),
      session_store_path: $("cfg_session_store_path").value.trim(),
      fork_checkpoints: $("cfg_fork_checkpoints").checked,
      max_open_sessions: parseInt($("cfg_max_open_sessions").value, 10) || 64,
      idle_close_ttl_seconds: parseInt($("cfg_idle_close_ttl_seconds").value, 10) || 1800,
      session_persist_ttl_seconds: parseInt($("cfg_session_persist_ttl_seconds").value, 10) || 86400,
      janitor_interval_seconds: parseInt($("cfg_janitor_interval_seconds").value, 10) || 60,
      recent_requests_limit: parseInt($("cfg_recent_requests_limit").value, 10) || 100,
      request_timeout_seconds: parseInt($("cfg_request_timeout_seconds").value, 10) || 600,
      prompt_chunk_max_bytes: (() => {
        const n = parseInt($("cfg_prompt_chunk_max_bytes").value, 10);
        return Number.isFinite(n) && n >= 0 ? n : 153600;
      })(),
      sse_heartbeat_seconds: (() => {
        const n = parseInt($("cfg_sse_heartbeat_seconds").value, 10);
        return Number.isFinite(n) && n >= 0 ? n : 15;
      })(),
      quota_cache_ttl_seconds: (() => {
        const n = parseInt($("cfg_quota_cache_ttl_seconds").value, 10);
        return Number.isFinite(n) && n >= 5 ? n : 60;
      })(),
      debug: $("cfg_debug").checked,
    };
  }

  function updateConfigPreview() {
    try {
      const cfg = collectConfigFromForm();
      const preview = Object.assign({ api_key: apiKeyConfigured ? "<protected>" : "" }, cfg);
      $("cfgJsonPreview").textContent = JSON.stringify(preview, null, 2);
    } catch (err) {
      $("cfgJsonPreview").textContent = "// JSON 语法待修正: " + err.message;
    }
  }

  async function saveConfig() {
    let payload;
    try {
      payload = collectConfigFromForm();
    } catch (err) {
      showToast(err.message, true);
      return;
    }
    try {
      const res = await apiFetch("/api/config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      if (typeof res.api_key_configured === "boolean") {
        updateApiKeyStatusUI(res.api_key_configured);
      }
      fillConfigForm(res.config || payload);
      showToast(res.restart_required
        ? `已保存至 ${res.config_path}（部分启动项需重启进程后生效）`
        : `已保存至 ${res.config_path} 并即时生效`);
      refreshDashboard();
    } catch (err) {
      showToast("保存配置失败: " + err.message, true);
    }
  }

  function switchTab(target) {
    document.querySelectorAll(".tab").forEach((t) => {
      t.classList.toggle("active", t.getAttribute("data-tab") === target);
    });
    document.querySelectorAll(".tab-panel").forEach((p) => {
      p.classList.toggle("active", p.id === "tab-" + target);
    });
    if ((target === "config" || target === "apikey") && !configLoaded) {
      loadConfig();
    }
  }

  async function submitChangeApiKey(e) {
    e.preventDefault();
    const alertEl = $("apiKeyAlert");
    alertEl.classList.add("hidden");

    const oldKey = $("oldApiKeyInput").value.trim();
    const newKey = $("newApiKeyInput").value.trim();
    const confirmKey = $("confirmApiKeyInput").value.trim();

    if (apiKeyConfigured && !oldKey) {
      alertEl.textContent = "请输入旧 API Key";
      alertEl.classList.remove("hidden");
      return;
    }
    if (!newKey) {
      alertEl.textContent = "请输入新 API Key";
      alertEl.classList.remove("hidden");
      return;
    }
    if (newKey !== confirmKey) {
      alertEl.textContent = "两次输入的新 API Key 不一致";
      alertEl.classList.remove("hidden");
      return;
    }

    const btn = $("btnChangeApiKey");
    btn.disabled = true;
    btn.textContent = "正在修改...";
    try {
      const res = await apiFetch("/api/auth/api-key", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          old_api_key: oldKey,
          new_api_key: newKey,
          confirm_api_key: confirmKey,
        }),
      });
      $("oldApiKeyInput").value = "";
      $("newApiKeyInput").value = "";
      $("confirmApiKeyInput").value = "";
      updateApiKeyStatusUI(Boolean(res.api_key_configured));
      updateConfigPreview();
      showToast("API Key 已修改并即时生效（登录态已自动刷新）");
    } catch (err) {
      alertEl.textContent = err.message || "修改 API Key 失败";
      alertEl.classList.remove("hidden");
    } finally {
      btn.disabled = false;
      btn.textContent = "确认修改 API Key";
    }
  }

  function setupAutoRefresh() {
    clearInterval(timerId);
    const ms = parseInt($("refreshInterval").value, 10);
    if (ms > 0) {
      timerId = setInterval(refreshDashboard, ms);
    }
  }

  function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(
        () => showToast("已复制: " + text),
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
    showToast("已复制到剪贴板");
  }

  // Time filter bindings
  function closeTimeFilterCollapse() {
    const details = $("timeFilterCollapse");
    if (details) details.open = false;
  }

  document.querySelectorAll(".range-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      timeFilter.mode = btn.getAttribute("data-range") || "24h";
      closeTimeFilterCollapse();
      refreshDashboard();
    });
  });

  $("btnApplyCustomRange").addEventListener("click", () => {
    let startVal = ($("filterStartDate").value || "").trim();
    let endVal = ($("filterEndDate").value || "").trim();
    if (!startVal && !endVal) {
      showToast("请先选择开始日期或日期区间", true);
      return;
    }
    if (!startVal && endVal) {
      startVal = endVal;
      $("filterStartDate").value = startVal;
    }
    if (!endVal) {
      endVal = startVal;
    }
    if (startVal > endVal) {
      const tmp = startVal;
      startVal = endVal;
      endVal = tmp;
      $("filterStartDate").value = startVal;
      $("filterEndDate").value = endVal;
    }
    timeFilter = { mode: "custom", startDate: startVal, endDate: endVal };
    closeTimeFilterCollapse();
    refreshDashboard();
  });

  // Event bindings
  document.querySelectorAll(".tab").forEach((btn) => {
    btn.addEventListener("click", () => {
      switchTab(btn.getAttribute("data-tab"));
    });
  });

  $("refreshInterval").addEventListener("change", setupAutoRefresh);
  $("btnRefresh").addEventListener("click", () => {
    refreshDashboard();
    refreshQuota(false);
  });
  $("btnRefreshQuota").addEventListener("click", () => refreshQuota(true));
  $("btnApiKey").addEventListener("click", () => switchTab("apikey"));
  $("btnGoApiKeyTab").addEventListener("click", () => switchTab("apikey"));
  $("apiKeyForm").addEventListener("submit", submitChangeApiKey);
  $("btnLogout").addEventListener("click", async () => {
    try {
      await fetch("/api/auth/logout", { method: "POST", credentials: "same-origin" });
    } catch (_) {}
    window.location.href = "./login";
  });

  $("sessionSearch").addEventListener("input", () => {
    if (lastDashboard) renderSessionsTable(lastDashboard.sessions || []);
  });
  $("modelSearch").addEventListener("input", () => {
    if (lastDashboard) renderModelsTab(lastDashboard.models || {}, lastDashboard.model_stats || []);
  });
  $("modelTypeFilter").addEventListener("change", () => {
    if (lastDashboard) renderModelsTab(lastDashboard.models || {}, lastDashboard.model_stats || []);
  });

  const resetHandler = async () => {
    if (!confirm("确认重置所有 Token、缓存命中和请求明细统计？（不会清除现有会话前缀缓存）")) return;
    try {
      await apiFetch("/api/stats/reset", { method: "POST" });
      showToast("统计指标已重置");
      refreshDashboard();
    } catch (err) {
      showToast("重置失败: " + err.message, true);
    }
  };
  $("btnResetStats").addEventListener("click", resetHandler);
  $("btnResetStatsOverview").addEventListener("click", resetHandler);

  $("btnClearSessions").addEventListener("click", async () => {
    if (!confirm("确认清空全部已缓存会话并关闭在线 ACP 会话？")) return;
    try {
      const res = await apiFetch("/v1/sessions", { method: "DELETE" });
      showToast(`已清空 ${res.cleared || 0} 个会话`);
      refreshDashboard();
    } catch (err) {
      showToast("清空失败: " + err.message, true);
    }
  });

  document.body.addEventListener("click", async (e) => {
    const copyVal = e.target.getAttribute("data-copy-text");
    if (copyVal) {
      copyText(copyVal);
      return;
    }
    const copyTarget = e.target.getAttribute("data-copy-target");
    if (copyTarget && $(copyTarget)) {
      copyText($(copyTarget).textContent);
      return;
    }
    const closeSid = e.target.getAttribute("data-close-sid");
    if (closeSid) {
      try {
        await apiFetch("/api/sessions/close", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ session_id: closeSid }),
        });
        showToast("已释放会话内存（保留恢复索引）");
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

  $("configForm").addEventListener("input", updateConfigPreview);
  $("btnReloadConfig").addEventListener("click", loadConfig);
  $("btnSaveConfig").addEventListener("click", saveConfig);

  refreshDashboard();
  refreshQuota(false);
  setupAutoRefresh();
  setInterval(() => refreshQuota(false), 60000);
})();
