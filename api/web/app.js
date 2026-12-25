/* AI 桥前端。只用组件自带的 /api/* 和 /v1/*，不依赖任何宿主。
   宿主（WaLingo 的面板 / Go+WebView2 的页面）可以照这份逻辑改写，接口是同一个。 */

const $ = (s) => document.querySelector(s);
const esc = (s) => String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

// 可选 API token：用 /?token=<token> 打开一次，前端记住并清掉 URL。
(() => {
  try {
    const u = new URL(location.href);
    const t = u.searchParams.get('token');
    if (t) {
      localStorage.setItem('hubToken', t);
      u.searchParams.delete('token');
      history.replaceState(null, '', u.pathname + u.search + u.hash);
    }
  } catch (_) {}
})();
const HUB_TOKEN = (() => {
  try { return localStorage.getItem('hubToken') || ''; } catch (_) { return ''; }
})();

function showErr(m) {
  const e = $('#err');
  e.textContent = m || '';
  if (m) setTimeout(() => { if (e.textContent === m) e.textContent = ''; }, 4000);
}

async function api(path, opts) {
  const headers = Object.assign({ 'Content-Type': 'application/json' }, (opts && opts.headers) || {});
  if (HUB_TOKEN) headers.Authorization = 'Bearer ' + HUB_TOKEN;
  const r = await fetch(path, Object.assign({}, opts || {}, { headers }));
  let j = null;
  try { j = await r.json(); } catch (_) {}
  if (!r.ok || (j && j.ok === false)) throw new Error((j && (j.error || j.message)) || ('HTTP ' + r.status));
  return j;
}

function dotClass(b) {
  if (b.running && b.loggedIn) return 'online';
  if (b.running) return 'idle';
  return 'offline';
}

function fmtNum(v) {
  return v == null ? '—' : (typeof v === 'number' ? String(Math.round(v * 100) / 100) : String(v));
}

// 把各桥归一后的额度对象转成一行人话。
function quotaText(q) {
  if (!q) return '—';
  let s = '';
  if (q.daily != null) s = `积分：永久 ${fmtNum(q.balance)} · 每日 ${fmtNum(q.daily)} · 可用 ${fmtNum(q.available)}`;
  else if (q.creditText) s = `积分：${q.creditText}`;
  else if (q.left != null || q.total != null) s = `积分：可用 ${fmtNum(q.left != null ? q.left : q.available)} / 共 ${fmtNum(q.total)}`;
  else if (q.balance != null) s = `积分：${fmtNum(q.balance)}`;
  if (q.expiring && q.expiring.amount != null) {
    s += ` · 最近到期 ${fmtNum(q.expiring.amount)}` + (q.expiring.expiresAt ? `（${String(q.expiring.expiresAt).slice(0, 10)}）` : '');
  }
  return s;
}

// 有号池的桥逐账号展示（额度 + 按账号签到/抽奖）。
function accountRows(b) {
  const list = b.accountQuotas || [];
  if (!list.length) return '';
  return `<div style="margin-top:6px;display:flex;flex-direction:column;gap:4px">` + list.map((it) => {
    const a = it.account || {};
    const aid = a.id || '';
    const name = a.name || aid;
    const active = a.active === true;
    const text = it.error ? ('读取失败：' + it.error) : quotaText(it.quota || {});
    const btns = [];
    if (b.supportsAccountSwitch && !active) btns.push(`<button class="dc-btn dc-btn-outline" data-act="acct-active" data-id="${esc(b.id)}" data-aid="${esc(aid)}">切到该号</button>`);
    if (b.supportsAccountCheckin) btns.push(`<button class="dc-btn dc-btn-outline" data-act="acct-checkin" data-id="${esc(b.id)}" data-aid="${esc(aid)}">签到</button>`);
    if (b.supportsDraw) btns.push(`<button class="dc-btn dc-btn-outline" data-act="acct-draw" data-id="${esc(b.id)}" data-aid="${esc(aid)}">抽奖</button>`);
    return `<div style="display:flex;gap:6px;align-items:center;justify-content:space-between;flex-wrap:wrap">
      <span><span class="mono">${esc(name)}</span>${active ? ' <span class="dc-tag ok">当前</span>' : ''} <span class="dc-sub">${esc(text)}</span></span>
      <span class="dc-actions">${btns.join('')}</span>
    </div>`;
  }).join('') + `</div>`;
}

function bridgeCard(b) {
  const pending = (b.message || '').includes('待接入');
  const state = b.running
    ? (b.loggedIn ? (pending ? '已识别 · 待接入转发' : '已就绪') : '已启动 · 未登录')
    : '未启动';
  const meta = [state,
    b.quota,
    (b.running && b.port) ? ('端口 ' + b.port) : '',
    b.message && b.message !== state ? b.message : '']
    .filter(Boolean).join(' · ');
  const btns = [];
  if (b.loggedIn && b.supportsCheckin) {
    btns.push(`<button class="dc-btn dc-btn-outline" data-act="checkin" data-id="${esc(b.id)}">签到</button>`);
  }
  if (b.loggedIn && b.supportsAccountCheckin && (b.accounts || 0) > 1) {
    btns.push(`<button class="dc-btn dc-btn-outline" data-act="checkin-all-accounts" data-id="${esc(b.id)}">全部签到</button>`);
  }
  if (b.loggedIn && b.supportsDraw) {
    btns.push(`<button class="dc-btn dc-btn-outline" data-act="draw" data-id="${esc(b.id)}">抽奖</button>`);
  }
  if (!b.running) {
    btns.push(`<button class="dc-btn" data-act="start" data-id="${esc(b.id)}">启动</button>`);
  } else {
    if (!b.loggedIn) btns.push(`<button class="dc-btn dc-btn-primary" data-act="login" data-id="${esc(b.id)}">登录</button>`);
    btns.push(`<button class="dc-btn dc-btn-outline" data-act="stop" data-id="${esc(b.id)}">停止</button>`);
  }
  const quotaLine = b.quotaText ? `<div class="dc-sub" style="margin-top:3px">${esc(b.quotaText)}</div>` : '';
  const acctRows = (b.accounts || 0) > 1 ? accountRows(b) : '';
  return `<div class="dc-source">
    <div class="dc-source-main">
      <span class="dc-dot ${dotClass(b)}"></span>
      <div style="min-width:0">
        <div class="dc-source-name">${esc(b.label)}${b.loggedIn ? ' <span class="dc-tag ok">已登录</span>' : ''}</div>
        <div class="dc-source-meta">${esc(meta)}</div>
        ${quotaLine}
        ${acctRows}
        ${b.hint ? `<div class="dc-sub">${esc(b.hint)}</div>` : ''}
      </div>
    </div>
    <div class="dc-actions">${btns.join('')}</div>
  </div>`;
}

// 拉各桥额度（只问支持 quota 且已登录的），失败就静默不显示
async function fillQuotas(list) {
  const targets = list.filter((b) => b.supportsQuota && b.loggedIn);
  await Promise.all(targets.map(async (b) => {
    try {
      const j = await api(`/api/bridges/${encodeURIComponent(b.id)}/quota`);
      b.quotaText = quotaText((j && j.quota) || {});
    } catch (_) {}
  }));
  // 多账号的桥：逐账号额度（失败的行会带 error）。
  const acctTargets = list.filter((b) => b.supportsAccountQuota && b.loggedIn && (b.accounts || 0) > 1);
  await Promise.all(acctTargets.map(async (b) => {
    try {
      const j = await api(`/api/bridges/${encodeURIComponent(b.id)}/accounts/quotas`);
      b.accountQuotas = (j && j.accounts) || [];
    } catch (_) {}
  }));
}

// ---- 自动签到 / 自动抽奖 ----
let automation = null;

async function loadAutomation() {
  const box = $('#automation');
  if (!box) return;
  try {
    automation = await api('/api/automation');
    renderAutomation();
  } catch (_) {
    box.textContent = '自动任务接口不可用。';
  }
}

function renderAutomation() {
  const c = (automation && automation.config) || {};
  const ck = c.checkin || {};
  const dr = c.draw || {};
  $('#automation').innerHTML = `<div style="display:flex;flex-direction:column;gap:6px">
    <label><input type="checkbox" id="autoCheckinEnabled" ${ck.enabled ? 'checked' : ''}>
      每天自动签到（
      <input type="number" id="autoCheckinHour" min="0" max="23" value="${ck.hour != null ? ck.hour : 8}" style="width:48px"> 点后）</label>
    <label><input type="checkbox" id="autoDrawEnabled" ${dr.enabled ? 'checked' : ''}>
      每天自动抽奖（
      <input type="number" id="autoDrawHour" min="0" max="23" value="${dr.hour != null ? dr.hour : 9}" style="width:48px"> 点后，搭子）</label>
    <div class="dc-actions">
      <button class="dc-btn dc-btn-primary" data-act="auto-save">保存自动任务</button>
      <button class="dc-btn dc-btn-outline" data-act="auto-run" data-task="checkin">立即签到</button>
      <button class="dc-btn dc-btn-outline" data-act="auto-run" data-task="draw">立即抽奖</button>
    </div>
    <div class="dc-sub">默认关闭；按北京时间每天一次。配置存 data/hub-automation.json。</div>
  </div>`;
}

// ---- 豆包设置（toolEmulation / enabledModelIds / project） ----
async function loadDoubaoSettings() {
  const box = $('#doubao-settings');
  if (!box) return;
  try {
    const j = await api('/api/bridges/doubao/settings');
    renderDoubaoSettings(j.settings || {});
    await loadDoubaoStats();
  } catch (_) {
    box.innerHTML = '<span class="dc-sub">当前没有可编辑的豆包设置（仅豆包桥支持）。</span>';
  }
}

function renderDoubaoSettings(s) {
  const box = $('#doubao-settings');
  if (!box) return;
  const ids = Array.isArray(s.enabledModelIds) ? s.enabledModelIds.join(', ') : '';
  box.innerHTML = `<div style="display:flex;flex-direction:column;gap:6px">
    <label><input type="checkbox" id="dbToolEmulation" ${s.toolEmulation !== false ? 'checked' : ''}> 工具调用（提示词模拟）</label>
    <label>启用的模型 ID（逗号分隔，留空=全部）<input id="dbEnabledModels" value="${esc(ids)}" style="width:100%"></label>
    <label>项目 ID（可选）<input id="dbProjectId" value="${esc(s.projectId || '')}" style="width:100%"></label>
    <label>项目名称（可选，按名字查找/创建）<input id="dbProjectName" value="${esc(s.projectName || '')}" style="width:100%"></label>
    <div class="dc-actions"><button class="dc-btn dc-btn-primary" data-act="doubao-settings-save">保存豆包设置</button></div>
    <div class="dc-sub">项目归属只在新建会话时生效；工具模拟关闭后带 tools 的请求按普通对话处理。设置存 data/doubao-settings.json。</div>
    <div class="dc-sub" id="dbStats"></div>
  </div>`;
}

async function loadDoubaoStats() {
  const el = $('#dbStats');
  if (!el) return;
  try {
    const j = await api('/api/bridges/doubao/stats');
    const s = (j && j.stats) || {};
    const tps = Number(s.avgTps || 0).toFixed(1);
    el.textContent = `本进程：请求 ${s.requests || 0}（错误 ${s.errors || 0}）· token 估算 ${s.totalTokens || 0}（prompt ${s.promptTokens || 0} / completion ${s.completionTokens || 0}）· 最近 ${s.lastDurationMs || 0}ms · 平均 ${tps} tok/s`;
  } catch (_) {
    el.textContent = '';
  }
}

async function refresh() {
  const j = await api('/api/bridges');
  const list = (j && j.bridges) || [];
  await fillQuotas(list);
  $('#bridgeCount').textContent = list.length;
  $('#bridges').innerHTML = list.length ? list.map(bridgeCard).join('') : '<div class="dc-box dc-sub">没有注册任何桥。</div>';

  const mj = await api('/v1/models');
  const models = (mj && mj.data) || [];
  $('#modelCount').textContent = models.length;
  $('#models').innerHTML = models.length
    ? models.map((m) => `<div style="display:flex;justify-content:space-between;gap:8px;padding:3px 0">
         <span class="mono">${esc(m.id)}</span>
         <span class="dc-sub">${esc(m.label || m.bridge || '')}${m.creditRateText ? ' · ' + esc(m.creditRateText) : (m.creditMultiplier != null ? ' · x' + esc(m.creditMultiplier) : '')}</span>
       </div>`).join('')
    : '还没有可用模型。先在上面登录一个桥。';
}

// ---- 扫描窗口 ----
const SCAN_STATE = {
  captured: ['已识别', 'ok'], probing: ['检测中…', 'idle'],
  waiting: ['等待中', 'offline'], failed: ['没识别到', 'offline'],
};
function renderScan(s) {
  const box = $('#scanBox'), bar = $('#scanBar'), listEl = $('#scanList');
  const on = s && s.active;
  bar.classList.toggle('hidden', !on);
  listEl.classList.toggle('hidden', !s || !s.bridges || !s.bridges.length);
  if (on) {
    $('#scanLeft').textContent = s.remaining;
    $('#scanFill').style.width = Math.max(0, Math.min(100, (1 - s.remaining / s.seconds) * 100)) + '%';
    $('#scanHint').textContent = `已识别 ${s.captured} / ${s.total}。继续打开其它客户端，程序会自己读。`;
  } else if (s && s.total) {
    $('#scanHint').textContent = `本轮识别到 ${s.captured} / ${s.total}。`;
  }
  const btn = $('#scanBtn');
  btn.textContent = on ? '重新扫描' : '开始扫描';
  btn.disabled = false;
  if (!s || !s.bridges) return;
  listEl.innerHTML = s.bridges.map((b) => {
    const [txt, dot] = SCAN_STATE[b.state] || ['等待中', 'offline'];
    return `<div class="dc-source" style="margin-bottom:6px">
      <div class="dc-source-main">
        <span class="dc-dot ${dot}"></span>
        <div style="min-width:0">
          <div class="dc-source-name">${esc(b.label)}
            <span class="dc-tag ${b.state === 'captured' ? 'ok' : ''}">${esc(txt)}</span></div>
          <div class="dc-source-meta">${esc(b.message || '')}</div>
        </div>
      </div>
    </div>`;
  }).join('');
}

async function pollScan() {
  try {
    const j = await api('/api/scan/status');
    renderScan(j && j.scan);
  } catch (_) {}
}

// ---- 账号密码表单（session 过期后自动续期用） ----
let credTarget = "";

function showCredForm(id, label, message) {
  credTarget = id;
  const el = $('#credForm');
  el.classList.remove('hidden');
  el.innerHTML = `
    <div class="dc-label">${esc(label)} 登录</div>
    <div class="dc-sub" style="margin:2px 0 8px">${esc(message || '')}</div>
    <div class="cred-row">
      <input class="dc-input" id="credPhone" placeholder="手机号" inputmode="numeric" autocomplete="username">
      <input class="dc-input" id="credPass" type="password" placeholder="密码" autocomplete="current-password">
      <button class="dc-btn dc-btn-primary" data-act="cred-save" data-id="${esc(id)}">保存并登录</button>
      <button class="dc-btn dc-btn-outline" data-act="cred-cancel">取消</button>
    </div>
    <div class="dc-sub" style="margin-top:6px">密码只存在本机（data/&lt;桥&gt;/account.json，仅本人可读）。不填也能用，只是过期后要回客户端重新登录。</div>`;
}

function hideCredForm() {
  credTarget = '';
  const el = $('#credForm');
  el.classList.add('hidden');
  el.innerHTML = '';
}

document.addEventListener('click', async (ev) => {
  const el = ev.target.closest('[data-act]');
  if (!el) return;
  const id = el.dataset.id, act = el.dataset.act;
  el.disabled = true;
  try {
    if (act === 'scan-start') {
      const j = await api('/api/scan/start', { method: 'POST', body: JSON.stringify({ seconds: 180 }) });
      renderScan(j && j.scan);
      await refresh();
      return;
    }
    if (act === 'scan-stop') {
      const j = await api('/api/scan/stop', { method: 'POST' });
      renderScan(j && j.scan);
      await refresh();
      return;
    }
    if (act === 'cred-cancel') {
      hideCredForm();
      return;
    }
    if (act === 'cred-save') {
      const phone = (document.getElementById('credPhone') || {}).value || '';
      const password = (document.getElementById('credPass') || {}).value || '';
      if (!phone || !password) { showErr('手机号和密码都要填'); return; }
      await api(`/api/bridges/${id}/credentials`, {
        method: 'POST', body: JSON.stringify({ phone: phone.trim(), password: password }),
      });
      hideCredForm();
      showErr('登录成功，已保存');
      await refresh();
      return;
    }
    if (act === 'checkin') {
      const j = await api(`/api/bridges/${id}/checkin`, { method: 'POST' });
      const r = (j && j.result) || {};
      showErr(r.state === 'done' ? '签到成功' : (r.message || '已处理'));
      await refresh();
      return;
    }
    if (act === 'draw') {
      const j = await api(`/api/bridges/${encodeURIComponent(id)}/draw`, { method: 'POST' });
      const r = (j && j.result) || {};
      showErr(r.message || (r.state === 'done' ? '抽奖成功' : '已处理'));
      await refresh();
      return;
    }
    if (act === 'acct-active') {
      const aid = el.dataset.aid || '';
      await api(`/api/bridges/${encodeURIComponent(id)}/accounts/${encodeURIComponent(aid)}/active`, { method: 'POST' });
      showErr('已切换到该账号');
      await refresh();
      return;
    }
    if (act === 'acct-checkin' || act === 'acct-draw') {
      const aid = el.dataset.aid || '';
      const suffix = act === 'acct-checkin' ? 'checkin' : 'draw';
      const j = await api(`/api/bridges/${encodeURIComponent(id)}/accounts/${encodeURIComponent(aid)}/${suffix}`, { method: 'POST' });
      const r = (j && j.result) || {};
      showErr(r.message || (r.state === 'done' ? (suffix === 'checkin' ? '签到成功' : '抽奖成功') : '已处理'));
      await refresh();
      return;
    }
    if (act === 'checkin-all-accounts') {
      const j = await api(`/api/bridges/${encodeURIComponent(id)}/accounts/checkin`, { method: 'POST' });
      const results = (j && j.results) || {};
      const done = Object.values(results).filter((x) => x && x.state === 'done').length;
      const already = Object.values(results).filter((x) => x && x.state === 'already').length;
      showErr(`全部签到已执行：成功 ${done}，已签 ${already}`);
      await refresh();
      return;
    }
    if (act === 'auto-save') {
      const cur = (automation && automation.config) || {};
      const ck = {
        enabled: !!($('#autoCheckinEnabled') || {}).checked,
        hour: parseInt(($('#autoCheckinHour') || {}).value, 10),
      };
      const dr = {
        enabled: !!($('#autoDrawEnabled') || {}).checked,
        hour: parseInt(($('#autoDrawHour') || {}).value, 10),
      };
      if (cur.checkin && cur.checkin.bridges) ck.bridges = cur.checkin.bridges;
      if (cur.draw && cur.draw.bridges) dr.bridges = cur.draw.bridges;
      await api('/api/automation', { method: 'POST', body: JSON.stringify({ checkin: ck, draw: dr }) });
      showErr('自动任务已保存');
      await loadAutomation();
      return;
    }
    if (act === 'doubao-settings-save') {
      const ids = ((($('#dbEnabledModels') || {}).value || '')).split(',').map((s) => s.trim()).filter(Boolean);
      await api('/api/bridges/doubao/settings', {
        method: 'POST',
        body: JSON.stringify({
          toolEmulation: !!($('#dbToolEmulation') || {}).checked,
          enabledModelIds: ids,
          projectId: ((($('#dbProjectId') || {}).value || '')).trim(),
          projectName: ((($('#dbProjectName') || {}).value || '')).trim(),
        }),
      });
      showErr('豆包设置已保存');
      await loadDoubaoSettings();
      await refresh();
      return;
    }
    if (act === 'auto-run') {
      const task = el.dataset.task || 'checkin';
      await api('/api/automation/run', { method: 'POST', body: JSON.stringify({ task: task }) });
      showErr(task === 'draw' ? '抽奖已执行' : '签到已执行');
      await refresh();
      return;
    }
    if (act === 'start') await api(`/api/bridges/${id}/start`, { method: 'POST' });
    if (act === 'stop') await api(`/api/bridges/${id}/stop`, { method: 'POST' });
    if (act === 'login') {
      const j = await api(`/api/bridges/${id}/login`, { method: 'POST' });
      const g = (j && j.guide) || {};
      if (g.mode === 'form') {
        const b = ((j && j.bridges) || []).find((x) => x.id === id);
        showCredForm(id, (b && b.label) || id, g.message);
      } else if (g.message) {
        showErr(g.message);
      }
    }
    await refresh();
  } catch (e) {
    showErr(String(e.message || e));
  } finally {
    el.disabled = false;
  }
});

refresh().catch((e) => showErr('连不上组件：' + e.message));
loadAutomation();
loadDoubaoSettings();
pollScan();
setInterval(() => { refresh().catch(() => {}); pollScan(); }, 2000);
