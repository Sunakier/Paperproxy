'use strict';

const $ = id => document.getElementById(id);
const text = (id, value) => { $(id).textContent = value; };
const esc = value => String(value ?? '').replace(/[&<>"']/g, c =>
  ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'})[c]);
const count = value => Number(value || 0).toLocaleString('zh-CN');
const time = value => new Date(value).toLocaleTimeString('zh-CN', {hour12: false});
const date = value => new Date(value).toLocaleString('zh-CN', {hour12: false});
const ms = n => Number.isFinite(n) ? `${+n.toFixed(2)} ms` : '—';
const option = (value, label, selected) =>
  `<option value="${esc(value)}"${value === selected ? ' selected' : ''}>${esc(label)}</option>`;
const badge = (label, kind) => `<span class="badge ${kind}">${esc(label)}</span>`;
const empty = message => `<div class="empty">${esc(message)}</div>`;
const changed = new Set();
let page = 'overview';
let token = '';

function bytes(n) {
  let value = Math.max(0, Number(n) || 0);
  let unit = 'B';
  for (const next of ['KiB', 'MiB', 'GiB', 'TiB', 'PiB']) {
    if (value < 1024) break;
    value /= 1024;
    unit = next;
  }
  return `${+value.toFixed(value >= 100 || unit === 'B' ? 0 : 1)} ${unit}`;
}

function table(headers, rows, numeric = []) {
  const cell = (value, i, tag) => {
    const header = tag === 'th';
    const label = header ? '' : `<span aria-hidden="true" class="cellLabel">${esc(headers[i])}</span>`;
    return `<${tag} ${header ? 'scope="col" role="columnheader"' : 'role="cell"'} class="${numeric.includes(i) ? 'num' : ''}">${label}<span>${value}</span></${tag}>`;
  };
  return `<div class="table-wrap"><table role="table"><thead role="rowgroup"><tr role="row">${headers.map((v, i) => cell(esc(v), i, 'th')).join('')}</tr></thead>
    <tbody role="rowgroup">${rows.map(row => `<tr role="row">${row.map((v, i) => cell(v, i, 'td')).join('')}</tr>`).join('')}</tbody></table></div>`;
}

// Keep hidden forms mounted so switching sections preserves unfinished edits.
function showPanel(group, selected) {
  for (const button of $(group).querySelectorAll('button[aria-controls]')) {
    const panel = button.getAttribute('aria-controls');
    button.setAttribute('aria-pressed', String(panel === selected));
    $(panel).hidden = panel !== selected;
  }
  geoPanel.paint();
}

const narrow = matchMedia('(max-width: 760px)');
const listSize = () => narrow.matches ? 8 : 20;

function notice(id, message, type = '') {
  const el = $(id);
  if (el.className !== type) el.className = type;
  if (el.textContent !== message) el.textContent = message;
}

function confirmation(title, body, action) {
  const dialog = $('confirmation');
  text('confirmTitle', title);
  text('confirmBody', body);
  text('confirmAction', action);
  dialog.returnValue = 'cancel';
  dialog.showModal();
  return new Promise(resolve => {
    dialog.addEventListener('close', () => resolve(dialog.returnValue === 'ok'), {once: true});
  });
}

async function busy(button, errorId, task) {
  if (button.getAttribute('aria-busy') === 'true') return;
  button.setAttribute('aria-busy', 'true');
  button.disabled = true;
  text(errorId, '');
  try {
    await task();
  } catch (error) {
    notice(errorId, error.message, 'error');
  } finally {
    button.removeAttribute('aria-busy');
    button.disabled = false;
  }
}

async function api(path, method = 'GET', body, timeout = 15000) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeout);
  try {
    const headers = {Authorization: 'Bearer ' + token};
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    const response = await fetch('/api/' + path, {
      method, headers, body: JSON.stringify(body), signal: controller.signal, cache: 'no-store'
    });
    if (response.status === 401) {
      token = '';
      try { sessionStorage.removeItem('paperproxy-token'); } catch {}
      $('login').hidden = false;
      $('app').hidden = true;
      text('loginError', '管理令牌无效，请重新输入。');
      throw new Error('管理令牌无效，请重新输入。');
    }
    if (response.status === 204) return;
    const result = await response.json().catch(() => null);
    if (!response.ok) {
      if (response.status === 409 && path === 'lines') {
        throw new Error('配置版本已变化。请先保留草稿内容，重新载入后再编辑。');
      }
      throw new Error(result?.error || `请求失败（HTTP ${response.status}）`);
    }
    if (!result) throw new Error('服务器返回的数据格式不正确。');
    return result;
  } catch (error) {
    if (error.name === 'AbortError') throw new Error('请求超时，请刷新确认结果。');
    throw error;
  } finally {
    clearTimeout(timer);
  }
}

const scrollPositions = new Map();
function navigate(next) {
  scrollPositions.set(page, window.scrollY);
  $(page).hidden = true;
  page = next;
  $(page).hidden = false;
  for (const button of document.querySelectorAll('[data-page]')) {
    if (button.dataset.page === page) button.setAttribute('aria-current', 'page');
    else button.removeAttribute('aria-current');
  }
  if (page === 'overview') { drawChart(); renderSessions(); poll(); }
  if (page === 'players') loadUsers();
  if (page === 'access') {
    if (!changed.has('access')) loadAccess();
    else geoPanel.refresh();
  }
  if (page === 'lines' || page === 'diagnostics') loadLines();
  window.scrollTo(0, scrollPositions.get(next) || 0);
}

document.querySelector('nav').addEventListener('click', event => {
  const button = event.target.closest('[data-page]');
  if (!button) return;
  if (page !== button.dataset.page) navigate(button.dataset.page);
  else window.scrollTo(0, 0);
  if (event.detail === 0) {
    const heading = $(page).querySelector('h1');
    heading.tabIndex = -1;
    heading.focus();
  }
});
window.addEventListener('beforeunload', event => {
  if (!changed.size) return;
  event.preventDefault();
  event.returnValue = true;
});
$('logout').onclick = async () => {
  if (changed.size && !await confirmation('退出控制台？', '未保存的配置会丢失。', '放弃更改并退出')) return;
  changed.clear();
  token = '';
  try { sessionStorage.removeItem('paperproxy-token'); } catch {}
  location.reload();
};

// Overview
let snapshot;
let samples = [];
let sessionList = 'active';
let sessionPage = 0;

function drawChart() {
  const canvas = $('chart');
  const w = canvas.clientWidth, h = canvas.clientHeight;
  if (!w || !h || !samples.length) return;
  const ratio = window.devicePixelRatio || 1;
  canvas.width = Math.round(w * ratio);
  canvas.height = Math.round(h * ratio);
  const ctx = canvas.getContext('2d');
  ctx.scale(ratio, ratio);
  const css = getComputedStyle(document.documentElement);
  const color = name => css.getPropertyValue('--' + name);
  const max = Math.max(1024, ...samples.map(p => Math.max(p.up || 0, p.down || 0)));
  const end = samples.at(-1).t;
  const x = t => 80 + (w - 84) * (1 - (end - t) / 60000);
  const y = rate => 12 + (h - 40) * (1 - rate / max);
  ctx.font = '12px system-ui, sans-serif';
  ctx.fillStyle = color('muted');
  ctx.strokeStyle = color('line');
  for (let i = 0; i <= 4; i++) {
    const rate = max * i / 4;
    ctx.fillText(bytes(rate) + '/s', 0, y(rate) + 4);
    ctx.beginPath();
    ctx.moveTo(80, y(rate));
    ctx.lineTo(w - 4, y(rate));
    ctx.stroke();
  }
  ctx.fillText('60 秒前', x(end - 60000), h - 4);
  ctx.textAlign = 'right';
  ctx.fillText('现在', w - 4, h - 4);
  for (const key of ['down', 'up']) {
    ctx.setLineDash(key === 'up' ? [5, 4] : []);
    ctx.strokeStyle = color(key === 'up' ? 'muted' : 'accent');
    ctx.lineWidth = 2;
    ctx.beginPath();
    let pen = false;
    for (const p of samples) {
      if (p[key] == null) { pen = false; continue; }
      if (pen) ctx.lineTo(x(p.t), y(p[key]));
      else ctx.moveTo(x(p.t), y(p[key]));
      pen = true;
    }
    ctx.stroke();
  }
}
window.addEventListener('resize', drawChart);

// A cache hit is not a zero-latency dial.
function summarize(records) {
  const groups = new Map();
  for (const r of records) {
    const key = JSON.stringify([r.service, r.upstream, r.egress, r.outbound]);
    if (!groups.has(key)) groups.set(key, {
      source: r, n: 0, failures: 0, upload: 0, download: 0, dials: 0, elapsed: 0, cached: 0
    });
    const g = groups.get(key);
    g.n++;
    g.upload += r.bytesUp;
    g.download += r.bytesDown;
    if (r.error) g.failures++;
    else if (r.cached) g.cached++;
    else if (r.dialMs > 0) { g.dials++; g.elapsed += r.dialMs; }
  }
  return [...groups.values()].sort((a, b) => b.n - a.n);
}

function renderSessions() {
  if (!snapshot) return;
  const pageSize = listSize();
  $('sessions').dataset.list = sessionList;
  const summary = sessionList === 'summary';
  const recent = sessionList !== 'active';
  const sessions = [...(snapshot[recent ? 'recent' : 'active'] || [])];
  if (recent) sessions.reverse();
  else sessions.sort((a, b) => b.startedAt.localeCompare(a.startedAt));
  const query = $('sessionSearch').value.trim().toLowerCase();
  const filtered = sessions.filter(r => [r.username, r.remoteAddr, r.service, r.outbound, r.upstream, r.egress, r.error]
    .some(v => String(v || '').toLowerCase().includes(query)));
  const items = summary ? summarize(filtered) : filtered;
  const pages = Math.max(1, Math.ceil(items.length / pageSize));
  sessionPage = Math.min(sessionPage, pages - 1);
  const start = sessionPage * pageSize;
  const kinds = {status: '状态查询', login: '登录', transfer: '转移', tcp: 'TCP'};
  $('previous').disabled = !sessionPage;
  $('next').disabled = sessionPage + 1 >= pages;
  if (summary) {
    const rows = items.slice(start, start + pageSize).map(g => [
      esc(g.source.service), esc(g.source.upstream || '—'),
      esc(g.source.egress || (g.source.upstream ? '直连' : '—')),
      count(g.n), count(g.failures), g.dials ? ms(g.elapsed / g.dials) : '—',
      count(g.cached), bytes(g.upload), bytes(g.download)
    ]);
    $('sessions').innerHTML = rows.length ?
      table(['入口', '上游', '出口', '连接', '报错', '平均拨号', '缓存命中', '上传', '下载'], rows, [3,4,5,6,7,8]) :
      empty('暂无可汇总的已结束连接。');
    text('sessionCount', `最近 ${sessions.length} 条已结束连接 · 匹配 ${items.length} 组 · 第 ${sessionPage + 1} / ${pages} 页`);
    return;
  }
  const rows = items.slice(start, start + pageSize).map(r => {
    const seconds = Math.max(0, (r.durationMs ?? (Date.parse(snapshot.timestamp) - Date.parse(r.startedAt))) / 1000);
    return [
      `${esc(r.username || kinds[r.kind] || '—')}<small>${esc(r.remoteAddr)}</small>${geoPanel.label(r.remoteAddr)}`,
      `${esc(r.service)}<small>${esc(r.outbound)}</small>`,
      `${esc(r.upstream || '—')}<small>${esc(r.egress || (r.upstream ? '直连' : ''))}</small>`,
      (r.cached ? '缓存命中' : r.upstream || r.dialMs ? ms(r.dialMs) : '—') +
        (r.statusMs ? `<small>状态 ${ms(r.statusMs)}</small>` : ''),
      `${bytes(r.bytesUp)}<small>${bytes(r.bytesDown)}</small>`,
      count((r.packetsUp || 0) + (r.packetsDown || 0)),
      `${seconds.toFixed(1)} 秒<small>${date(recent ? r.endedAt : r.startedAt)}</small>`,
      r.error ? `<span class="error">${esc(r.error)}</span>` : esc(kinds[r.kind] || '—')
    ];
  });
  $('sessions').innerHTML = rows.length
    ? table(['玩家 / 来源 IP', '入口 / 出站', '上游 / 出口', '拨号 / 状态', '上传 / 下载', '复制次数', recent ? '时长 / 结束时间' : '时长 / 开始时间', '类型或错误'], rows, [3, 4, 5, 6])
    : empty(query ? '没有匹配的连接，请调整筛选条件。' : recent ? '暂无已结束的连接。' : '当前没有活动连接。');
  text('sessionCount', `共 ${filtered.length} 条 · 第 ${sessionPage + 1} / ${pages} 页`);
}

$('sessionTabs').onclick = event => {
  if (!event.target.dataset.list) return;
  sessionList = event.target.dataset.list;
  for (const button of $('sessionTabs').children) button.setAttribute('aria-pressed', String(button === event.target));
  sessionPage = 0;
  if (sessionList !== 'active' && !snapshot?.recent?.length) {
    text('sessions', '正在读取最近连接…');
    poll();
  } else renderSessions();
};
$('sessionSearch').oninput = () => { sessionPage = 0; renderSessions(); };
function turnPage(toolbar, render) {
  render();
  if (narrow.matches) $(toolbar).scrollIntoView({block: 'start'});
}
$('previous').onclick = () => { sessionPage--; turnPage('sessionToolbar', renderSessions); };
$('next').onclick = () => { sessionPage++; turnPage('sessionToolbar', renderSessions); };

function renderStats(data) {
  const t = Date.parse(data.timestamp);
  const elapsed = snapshot ? (t - Date.parse(snapshot.timestamp)) / 1000 : 0;
  if (elapsed <= 0) samples = [];
  const rate = key => elapsed > 0 && elapsed < 8 && data[key] >= snapshot[key]
    ? (data[key] - snapshot[key]) / elapsed : null;
  const point = {t, up: rate('totalBytesUp'), down: rate('totalBytesDown')};
  samples.push(point);
  samples = samples.filter(p => t - p.t <= 60000);
  snapshot = data;
  notice('status', '已连接', 'badge good');
  text('networkError', '');
  text('updated', `更新于 ${time(data.timestamp)}`);
  text('active', count(data.activeConnections));
  text('totalConnections', count(data.totalConnections));
  text('upload', bytes(data.totalBytesUp));
  text('download', bytes(data.totalBytesDown));
  text('copies', `累计复制 ${count((data.totalPacketsUp || 0) + (data.totalPacketsDown || 0))} 次`);
  text('upRate', point.up == null ? '—' : bytes(point.up) + '/s');
  text('downRate', point.down == null ? '—' : bytes(point.down) + '/s');
  text('recordError', [
    data.recordWriteErrors ? `记录写入失败 ${count(data.recordWriteErrors)} 次` : '',
    data.recordError, data.invalidRecords ? `已跳过 ${count(data.invalidRecords)} 条损坏记录` : ''
  ].filter(Boolean).join(' · '));
  if (page === 'overview') { drawChart(); renderSessions(); }
}

// Player lists are distinct from active sessions.
let players = [];
let playerPage = 0;
function renderPlayers() {
  const search = $('playerSearch').value.trim().toLowerCase();
  const filtered = players.map((user, index) => ({user, index})).filter(({user}) =>
    !search || user.username.toLowerCase().includes(search) || user.uuid.toLowerCase().includes(search));
  const size = listSize();
  const pages = Math.max(1, Math.ceil(filtered.length / size));
  playerPage = Math.min(pages - 1, playerPage);
  const rows = filtered.slice(playerPage * size, (playerPage + 1) * size);
  text('playerCount', `共 ${filtered.length} 名玩家`);
  text('playerPage', `${playerPage + 1} / ${pages}`);
  $('playerPages').hidden = pages === 1;
  $('playerPrev').disabled = playerPage === 0;
  $('playerNext').disabled = playerPage + 1 === pages;
  $('users').innerHTML = rows.length ? table(
    ['用户名', '本地 UUID', '名单状态', '更新时间', '操作'],
    rows.map(({user, index}) => [
      esc(user.username), `<span class="mono">${esc(user.uuid)}</span>`,
      user.enabled ? badge('已启用', 'good') : badge('已停用', ''), date(user.updatedAt),
      `<button data-toggle="${index}" aria-label="${user.enabled ? '停用' : '启用'}玩家 ${esc(user.username)}">${user.enabled ? '停用' : '启用'}</button><button class="danger" data-delete="${index}" aria-label="删除玩家 ${esc(user.username)}">删除</button>`
    ]), [3, 4]) : empty(search ? '没有匹配的玩家，请调整筛选条件。' : '暂无玩家，请在上方添加用户名。');
}
$('playerSearch').oninput = () => { playerPage = 0; renderPlayers(); };
$('playerPrev').onclick = () => { playerPage--; turnPage('playerToolbar', renderPlayers); };
$('playerNext').onclick = () => { playerPage++; turnPage('playerToolbar', renderPlayers); };
function loadUsers() {
  return busy($('reloadUsers'), 'userStatus', async () => {
    players = await api('users');
    renderPlayers();
  });
}
$('reloadUsers').onclick = loadUsers;
$('createUser').onsubmit = event => {
  event.preventDefault();
  busy(event.submitter || $('createUser').querySelector('button'), 'userStatus', async () => {
    const user = await api('users', 'POST', {username: $('username').value.trim(), enabled: true});
    $('username').value = '';
    await loadUsers();
    if (!$('userStatus').textContent) notice('userStatus', `已添加 ${user.username}`);
  });
};
$('users').onclick = async event => {
  const button = event.target.closest('button');
  if (!button) return;
  const remove = button.dataset.delete !== undefined;
  const user = players[button.dataset.delete ?? button.dataset.toggle];
  if (remove && !await confirmation(`删除玩家 ${user.username}？`, '本地记录及其 UUID 将被删除，无法撤销。', '删除玩家')) return;
  busy(button, 'userStatus', async () => {
    const path = 'users/' + encodeURIComponent(user.id);
    if (remove) await api(path, 'DELETE');
    else await api(path, 'PATCH', {enabled: !user.enabled});
    await loadUsers();
  });
};

// Public access policy
const splitList = value => value.split(/[,\n，]/).map(x => x.trim()).filter(Boolean);
function showPolicyFields() {
  const mode = $('ipMode').value;
  $('policyLists').hidden = !mode;
  $('allowFields').hidden = mode !== 'allow';
  $('ipMatch').disabled = !mode;
  text('policyHint', mode
    ? '策略在握手前生效。被拒绝的连接不会收到 MOTD。按地区筛选前请先启用上方数据库。'
    : '保存后将清空动态名单。主配置文件中的静态访问规则仍然生效。');
}

function renderPolicy(data) {
  const allow = [...(data.allow || []), ...(data.allowCountries || [])];
  const block = [...(data.block || []), ...(data.blockCountries || [])];
  $('ipMode').value = data.mode || (allow.length ? 'allow' : block.length ? 'block' : '');
  $('ipMatch').value = data.match || 'any';

  $('ipAllow').value = (data.allow || []).join('\n');
  $('ipBlock').value = (data.block || []).join('\n');
  $('countryAllow').value = (data.allowCountries || []).join(',');
  $('countryBlock').value = (data.blockCountries || []).join(',');
  showPolicyFields();
  geoPanel.syncLists();
  $('accessForm').classList.remove('dirty');
  changed.delete('access');
  $('accessForm').hidden = false;
}

async function loadAccess() {
  if (changed.has('access') && !await confirmation('重新载入 IP 策略？', '未保存的策略将被覆盖。', '放弃更改')) return;
  geoPanel.refresh();
  await busy($('reloadAccess'), 'accessError', async () => {
    $('accessFields').disabled = $('saveAccess').disabled = true;
    try {
      renderPolicy(await api('access'));
      text('accessStatus', '');
    } finally {
      $('accessFields').disabled = $('saveAccess').disabled = false;
    }
  });
}
$('reloadAccess').onclick = loadAccess;
$('ipMode').onchange = showPolicyFields;
$('accessForm').oninput = () => {
  changed.add('access');
  $('accessForm').classList.add('dirty');
  geoPanel.syncLists();
  notice('accessStatus', '尚未保存', 'pending');
};
$('accessForm').onsubmit = async event => {
  event.preventDefault();
  const mode = $('ipMode').value;
  const policy = {
    mode, match: $('ipMatch').value,
    allow: mode ? splitList($('ipAllow').value) : [],
    block: mode ? splitList($('ipBlock').value) : [],
    allowCountries: mode ? geoPanel.codes('countryAllow') : [],
    blockCountries: mode ? geoPanel.codes('countryBlock') : []
  };
  if ((mode === 'allow' && policy.allowCountries.length || policy.blockCountries.length) && !geoPanel.available()) {
    text('accessError', '请先下载或加载 GeoIP 数据库，再保存国家或地区规则。');
    $('geoManager').scrollIntoView({block:'start'});
    return;
  }
  if (mode === 'allow' && !policy.allow.length && !policy.allowCountries.length) {
    if (!await confirmation('允许名单为空', '保存后所有新连接都会被拒绝。', '拒绝所有新连接')) return;
  }
  if (!mode && !await confirmation('关闭动态策略？', '将清空所有动态 IP 和国家名单。', '清空并关闭')) return;
  await busy($('saveAccess'), 'accessError', async () => {
    $('accessFields').disabled = $('reloadAccess').disabled = true;
    try {
      renderPolicy(await api('access', 'PUT', policy));
      notice('accessStatus', '策略已保存');
      text('geoAnswer','');
    } finally {
      $('accessFields').disabled = $('reloadAccess').disabled = false;
    }
  });
};

// The server owns the saved revision. A draft keeps object references to
// egresses so renaming one also updates each of its upstreams.
let saved;
let draft;
let loadingLines = false;
const methods = ['aes-256-gcm', 'aes-128-gcm', 'chacha20-ietf-poly1305'];
const endpoint = (host, port) => `${host.includes(':') ? '[' + host + ']' : host}:${port}`;
const lineAction = (action, label, danger = false) =>
  `<button type="button" data-action="${action}" class="plain${danger ? ' danger' : ''}">${label}</button>`;
const portInput = (name, value) =>
  `<input name="${name}" type="number" inputmode="numeric" min="1" max="65535" required value="${esc(value)}">`;

// Object identity survives upstream reordering and edits to a display name.
const folded = new WeakSet();
function modelFor(node) {
  if (node.hasAttribute('data-up')) return draft.entries[node.closest('[data-entry]').dataset.entry].upstreams[node.dataset.up];
  return node.hasAttribute('data-entry') ? draft.entries[node.dataset.entry] : draft.egresses[node.dataset.proxy];
}

function editorLabel(item) {
  if (item.upstreams) return [item.name || '未命名入口', [item.listen && `:${item.listen}`,
    item.protocol === 'minecraft' ? 'Minecraft' : 'TCP', `${item.upstreams.length} 个上游`].filter(Boolean).join(' · ')];
  if (item.type) return [item.name || '未命名出口', [item.type.toUpperCase(), item.address].filter(Boolean).join(' · ')];
  return [item.host ? endpoint(item.host, item.port) : '未填写目标', item.proxy ? item.proxy.name || '未命名出口' : '直连'];
}

function summaryLabel(prefix, item) {
  const [name, info] = editorLabel(item);
  return `<summary><span class="muted">${prefix}</span><span class="itemLabel">${esc(name)}</span><small>${esc(info)}</small></summary>`;
}

function updateEditorLabel(node, item) {
  const [name, info] = editorLabel(item);
  node.querySelector(':scope > summary .itemLabel').textContent = name;
  node.querySelector(':scope > summary small').textContent = info;
}

function syncFoldAction() {
  const group = $('entryGroup').hidden ? $('proxyGroup') : $('entryGroup');
  $('foldLines').hidden = !group.querySelector('details');
  text('foldLines', group.querySelector('details.editor[open]') ? '全部收起' : '全部展开');
}

$('lineFields').addEventListener('toggle', event => {
  const node = event.target;
  if (node.tagName !== 'DETAILS' || !node.isConnected) return;
  if (node.open) folded.delete(modelFor(node));
  else folded.add(modelFor(node));
  syncFoldAction();
}, true);

$('lineIndex').onclick = event => {
  const button = event.target.closest('button');
  if (!button) return;
  if (button.id === 'foldLines') {
    const group = $('entryGroup').hidden ? $('proxyGroup') : $('entryGroup');
    const expand = !group.querySelector('details.editor[open]');
    for (const item of group.querySelectorAll('details')) item.open = expand;
  } else {
    showPanel('lineIndex', button.getAttribute('aria-controls'));
  }
  syncFoldAction();
  // Scroll the section itself. A sticky index is already in the viewport.
  ($('entryGroup').hidden ? $('proxyGroup') : $('entryGroup')).scrollIntoView({block: 'start'});
};

function revealEditor(field) {
  const group = field.closest('#entryGroup, #proxyGroup');
  if (!group) return;
  showPanel('lineIndex', group.id);
  for (let node = field.closest('details'); node; node = node.parentElement.closest('details')) {
    folded.delete(modelFor(node));
    node.open = true;
  }
  syncFoldAction();
}

// Native validation can only focus visible fields. Reveal the first invalid
// input synchronously, including its group and any collapsed ancestors.
$('lineForm').addEventListener('invalid', event => {
  if (event.target === $('lineForm').querySelector('input:invalid,select:invalid')) {
    revealEditor(event.target);
    event.target.scrollIntoView({block: 'center'});
  } else event.preventDefault();
}, true);

function newUpstream() {
  return {host: '', port: 25565, mode: 'auto', ip: '', proxy: null};
}

function createDraft() {
  const egresses = (saved.egresses || []).map(e => ({...e, password: '', clearPassword: false}));
  const entries = (saved.entries || []).map(entry => ({
    ...entry, upstreams: entry.upstreams.map(up => ({
      ...up, proxy: egresses.find(e => e.name === up.egress) || null,
      mode: !up.ip ? '' : up.ip === 'auto' ? 'auto' : 'fixed',
      ip: up.ip === 'auto' ? '' : up.ip || ''
    }))
  }));
  draft = {revision: saved.revision, entries, egresses};
  for (const list of [entries, egresses, ...entries.map(e => e.upstreams)]) {
    for (const item of list.slice(1)) folded.add(item);
  }
  changed.delete('lines');
  text('draftState', '');
  text('lineError', '');
  notice('lineNote', saved.preset
    ? '当前使用初始预设。保存后将使用真实上游的 MOTD，并短时缓存。' : '', 'pending');
  renderLines();
}

function markDraft() {
  changed.add('lines');
  if (!$('draftState').textContent) text('draftState', '未保存');
  text('lineError', '');
  if (!saved.preset) text('lineNote', '');
  $('saveLines').disabled = false;
}

function upstreamEditor(up, j, total) {
  return `<details class="upstream" data-up="${j}"${folded.has(up) ? '' : ' open'}>
    ${summaryLabel(`上游 ${j + 1}`, up)}
    <div class="grid">
      <label>目标主机<input name="host" autocapitalize="none" spellcheck="false" required maxlength="253" placeholder="域名或 IP" value="${esc(up.host)}"></label>
      <label>目标端口${portInput('port', up.port)}</label>
      <label>目标解析<select name="mode">
        ${option('auto', '本地 DNS 测速优选', up.mode)}${option('', '使用原始地址', up.mode)}${option('fixed', '固定 IP', up.mode)}
      </select></label>
      <label>出口<select name="proxy">
        ${option(-1, '直连', up.proxy ? null : -1)}
        ${draft.egresses.map((p, i) => option(i, p.name || `出口 ${i + 1}`, p === up.proxy ? i : -1)).join('')}
      </select></label>
      ${up.mode === 'fixed' ? `<label class="wide">固定连接 IP，保留原目标主机名<input name="ip" autocapitalize="none" spellcheck="false" required value="${esc(up.ip)}" placeholder="IPv4 或 IPv6"></label>` : ''}
    </div>
    ${total > 1 ? `<div class="row itemActions">
      ${j > 0 ? lineAction('up', '上移') : ''}${j + 1 < total ? lineAction('down', '下移') : ''}
      ${lineAction('removeUp', '移除上游', true)}</div>` : ''}
  </details>`;
}

function entryEditor(entry, i) {
  return `<details class="sheet editor" data-entry="${i}"${folded.has(entry) ? '' : ' open'}>
    ${summaryLabel(`入口 ${i + 1}`, entry)}
    <div class="padded">
    <div class="grid four">
      <label>入口名称<input name="name" required value="${esc(entry.name)}" placeholder="例如 主线路"></label>
      <label>监听端口${portInput('listen', entry.listen)}</label>
      <label>协议<select name="protocol">
        ${option('minecraft', 'Minecraft', entry.protocol)}${option('tcp', 'TCP', entry.protocol)}
      </select></label>
      <label>上游策略<select name="strategy">
        ${option('fastest', '测速优选', entry.strategy)}${option('first', '固定首个', entry.strategy)}
        ${option('round-robin', '按连接轮询', entry.strategy)}
      </select></label>
    </div>
    ${entry.protocol === 'minecraft' ? `<p><label class="check"><input name="usersOnly" type="checkbox"${entry.usersOnly ? ' checked' : ''}>只允许名单内已启用的玩家名（忽略大小写，不验证正版身份）</label></p>` : ''}
    ${entry.upstreams.map((up, j) => upstreamEditor(up, j, entry.upstreams.length)).join('')}
    <div class="row itemActions">${lineAction('addUp', '＋ 新增上游')}${lineAction('removeEntry', '移除入口', true)}</div>
    <small>仅新连接按当前策略选路。</small>
    </div>
  </details>`;
}

function canRetainPassword(p) {
  return (saved.egresses || []).some(old => old.hasPassword && old.name === p.name &&
    old.address === p.address && old.type === p.type);
}

function proxyEditor(p, i) {
  const ss = p.type === 'ss';
  const withSecret = ss || p.type === 'socks5';
  return `<details class="sheet editor" data-proxy="${i}"${folded.has(p) ? '' : ' open'}>
    ${summaryLabel(`出口 ${i + 1}`, p)}
    <div class="padded">
    <div class="grid three">
      <label>出口名称<input name="name" value="${esc(p.name)}" required></label>
      <label>代理类型<select name="type">
        ${['socks5', 'ss', 'socks4', 'socks4a'].map(type => option(type, type === 'ss' ? 'Shadowsocks' : type.toUpperCase(), p.type)).join('')}
      </select></label>
      <label>接入地址<input name="address" autocapitalize="none" spellcheck="false" value="${esc(p.address)}" placeholder="host:port 或 [IPv6]:port" required></label>
      ${ss ? `<label>加密方式<select name="method">${methods.map(m => option(m, m, p.method)).join('')}</select></label>`
        : `<label>用户名（可选）<input name="username" value="${esc(p.username)}" autocomplete="off" autocapitalize="none" spellcheck="false"></label>`}
      ${withSecret ? `<label>密码<input type="password" name="password" autocomplete="new-password"></label>` : ''}
      ${p.hasPassword && p.type === 'socks5' ? `<label class="check"><input type="checkbox" name="clearPassword"${p.clearPassword ? ' checked' : ''}>清除用户名与密码</label>` : ''}
    </div>
    ${p.hasPassword ? '<p class="muted">名称、类型和地址未变时留空可保留密码。更改后请重新输入。</p>' : ''}
    <div class="row itemActions">${lineAction('removeProxy', '移除出口', true)}</div>
    </div>
  </details>`;
}

function updatePasswordState(node, p) {
  const input = node.querySelector('[name=password]');
  if (!input) return;
  const retain = canRetainPassword(p);
  const username = node.querySelector('[name=username]');
  input.placeholder = retain ? '留空保留原密码' : p.type === 'ss' ? '请输入密码' : '无认证可留空';
  input.required = !retain && (p.type === 'ss' || !!p.username);
  input.disabled = !!p.clearPassword;
  if (username) username.disabled = !!p.clearPassword;
}

function renderLines() {
  $('lineForm').hidden = false;
  text('entryCount', count(draft.entries.length));
  text('proxyCount', count(draft.egresses.length));
  $('saveLines').disabled = !changed.has('lines');
  $('entries').innerHTML = draft.entries.map(entryEditor).join('') ||
    empty('暂无面板管理的入口。可新增入口并设置一个或多个上游。');
  $('egresses').innerHTML = draft.egresses.map(proxyEditor).join('') ||
    empty('未配置代理出口。默认使用直连。');
  for (const node of $('egresses').children) {
    const proxy = draft.egresses[node.dataset.proxy];
    if (!proxy) continue;
    const input = node.querySelector('[name=password]');
    if (input) input.value = proxy.password;
    updatePasswordState(node, proxy);
  }
  $('advanced').hidden = !saved.unmanaged?.length;
  syncFoldAction();
  text('unmanaged', (saved.unmanaged || []).map(e => `${e.name} · :${e.listen}`).join('　'));
}

$('lineForm').oninput = event => {
  const input = event.target;
  const {name} = input;
  if (!name) return;
  markDraft();
  const proxyNode = input.closest('[data-proxy]');
  const entryNode = input.closest('[data-entry]');
  const upNode = input.closest('[data-up]');
  const entry = draft.entries[entryNode?.dataset.entry];
  const proxy = draft.egresses[proxyNode?.dataset.proxy];
  const item = upNode ? entry.upstreams[upNode.dataset.up] : proxy || entry;
  item[name] = name === 'proxy' ? draft.egresses[input.value] || null :
    input.type === 'checkbox' ? input.checked : input.value;
  if (['name', 'listen', 'host', 'port', 'proxy', 'address'].includes(name)) {
    updateEditorLabel(upNode || entryNode || proxyNode, item);
  }
  if (proxy) {
    if (name === 'type') {
      proxy.method = proxy.type === 'ss' ? methods[0] : '';
      proxy.clearPassword = false;
      proxy.username = proxy.password = '';
    }
    if (name === 'name') {
      for (const select of $('entries').querySelectorAll('select[name=proxy]')) {
        const index = Number(proxyNode.dataset.proxy);
        select.options[index + 1].text = proxy.name || `出口 ${index + 1}`;
        if (select.value === String(index)) {
          const node = select.closest('[data-up]');
          updateEditorLabel(node, modelFor(node));
        }
      }
    }
    updatePasswordState(proxyNode, proxy);
  }
  if (['protocol', 'mode', 'type'].includes(name)) {
    const selector = proxy ? `[data-proxy="${proxyNode.dataset.proxy}"]` :
      `[data-entry="${entryNode.dataset.entry}"]` + (upNode ? ` [data-up="${upNode.dataset.up}"]` : '');
    renderLines();
    $('lineForm').querySelector(`${selector} [name=${name}]`).focus({preventScroll: true});
  }
};

$('lineForm').onclick = async event => {
  const button = event.target.closest('button');
  if (!button) return;
  const i = Number(button.closest('[data-entry]')?.dataset.entry);
  const j = Number(button.closest('[data-up]')?.dataset.up);
  const k = Number(button.closest('[data-proxy]')?.dataset.proxy);
  const entry = draft.entries[i], proxy = draft.egresses[k];
  const ups = entry?.upstreams;
  let focus;
  switch (button.dataset.action || button.id) {
    case 'addEntry':
      draft.entries.push({name: '', listen: '', protocol: 'minecraft', strategy: 'fastest', upstreams: [newUpstream()]});
      focus = '#entries > :last-child [name=name]';
      break;
    case 'addEgress':
      draft.egresses.push({name: '', address: '', type: 'socks5', username: '', password: ''});
      focus = '#egresses > :last-child [name=name]';
      break;
    case 'addUp':
      ups.push(newUpstream());
      focus = `[data-entry="${i}"] [data-up="${ups.length - 1}"] [name=host]`;
      break;
    case 'up':
    case 'down': {
      const dest = j + (button.dataset.action === 'up' ? -1 : 1);
      [ups[j], ups[dest]] = [ups[dest], ups[j]];
      focus = `[data-entry="${i}"] [data-up="${dest}"] > summary`;
      break;
    }
    case 'removeUp':
      if (!await confirmation(`移除上游 ${j + 1}？`, '保存配置后将不再向此上游分配新连接。', '移除上游')) return;
      ups.splice(j, 1);
      break;
    case 'removeEntry':
      if (!await confirmation(`移除入口 ${entry.name || i + 1}？`, '保存配置后将停止监听该入口。', '移除入口')) return;
      draft.entries.splice(i, 1);
      break;
    case 'removeProxy':
      if (draft.entries.some(e => e.upstreams.some(up => up.proxy === proxy))) {
        text('lineError', '该出口仍被上游引用，请先为上游选择其他出口。');
        $('lineError').scrollIntoView({block: 'nearest'});
        return;
      }
      if (!await confirmation(`移除出口 ${proxy.name || k + 1}？`, '保存配置后代理及其凭据将被删除。', '移除出口')) return;
      draft.egresses.splice(k, 1);
      break;
    default: return;
  }
  markDraft();
  renderLines();
  if (focus) {
    const field = document.querySelector(focus);
    revealEditor(field);
    field.focus();
  }
};

function linePayload() {
  const entries = draft.entries.map(e => ({
    name: e.name.trim(), listen: Number(e.listen), protocol: e.protocol, strategy: e.strategy,
    usersOnly: e.protocol === 'minecraft' && !!e.usersOnly,
    upstreams: e.upstreams.map(up => ({
      host: up.host.trim(), port: Number(up.port), ip: up.mode === 'fixed' ? up.ip.trim() : up.mode,
      egress: up.proxy?.name.trim() || ''
    }))
  }));
  const egresses = draft.egresses.map(p => ({
    name: p.name.trim(), type: p.type, address: p.address.trim(),
    method: p.type === 'ss' ? p.method || methods[0] : '',
    username: p.clearPassword || p.type === 'ss' ? '' : p.username || '',
    password: p.clearPassword ? '' : p.password || '',
    clearPassword: !!p.clearPassword || (!p.hasPassword && !p.password)
  }));
  return {revision: draft.revision, entries, egresses};
}

function acceptLines(data, force = false) {
  const updated = !saved || saved.revision !== data.revision;
  saved = data;
  probeRefreshedAt = Date.now();
  if (force || !draft || (updated && !changed.has('lines'))) createDraft();
  else if (draft.revision !== saved.revision) {
    text('lineError', '服务器配置已更新。草稿保留在本页，请复制需要保留的内容后重新载入。');
  }
  renderTargets(updated || force);
}

async function loadLines(force = false) {
  if (loadingLines || $('lineFields').disabled) return;
  if (force && changed.has('lines') && !await confirmation('重新载入线路？', '尚未保存的入口与代理设置将被覆盖。', '放弃更改')) return;
  loadingLines = true;
  const before = saved;
  $('reloadLines').disabled = true;
  $('reloadLines').setAttribute('aria-busy', 'true');
  if (force) $('lineFields').disabled = $('saveLines').disabled = true;
  const errorId = page === 'diagnostics' ? 'diagError' : 'lineError';
  try {
    const data = await api('lines');
    if (saved !== before || $('saveLines').hasAttribute('aria-busy')) return;
    acceptLines(data, force);
    if (errorId === 'lineError' && !changed.has('lines')) text(errorId, '');
    if (errorId === 'diagError') text(errorId, '');
  } catch (error) {
    text(errorId, error.message);
  } finally {
    loadingLines = false;
    $('reloadLines').disabled = $('saveLines').hasAttribute('aria-busy');
    $('reloadLines').removeAttribute('aria-busy');
    if (force) {
      $('lineFields').disabled = false;
      $('saveLines').disabled = !changed.has('lines');
    }
  }
}

$('reloadLines').onclick = () => loadLines(true);
$('lineForm').onsubmit = async event => {
  event.preventDefault();
  if (!changed.has('lines')) return;
  const body = linePayload();
  if (saved.preset && !await confirmation('保存并替换初始预设？', '将改用上游 MOTD 和短时缓存，后续由面板管理此入口。', '替换预设')) return;
  $('lineFields').disabled = $('reloadLines').disabled = true;
  await busy($('saveLines'), 'lineError', async () => {
    acceptLines(await api('lines', 'PUT', body, 30000), true);
    notice('lineNote', '线路配置已保存。可前往线路诊断查看实测结果。');
  });
  $('lineFields').disabled = $('reloadLines').disabled = false;
  $('saveLines').disabled = !changed.has('lines');
  if (page === 'lines') ($('lineError').textContent ? $('lineError') : $('lineNote')).scrollIntoView({block: 'nearest'});
};

// Diagnostics operate on saved entry/index pairs only. Never let the polling
// loop change an in-progress editor, manual result or selected trace address.
let targets = [];
let diagnosing = false;
let probePage = 0;
let probeRefreshedAt;
$('liveRoutes').open = !narrow.matches;
$('diagMode').onclick = event => {
  const button = event.target.closest('button');
  if (button) showPanel('diagMode', button.getAttribute('aria-controls'));
};
$('probePrev').onclick = () => { probePage--; turnPage('liveRoutes', () => renderTargets(false)); };
$('probeNext').onclick = () => { probePage++; turnPage('liveRoutes', () => renderTargets(false)); };
function target() { return targets[$('target').value]; }

function resultRow(v) {
  return [
    esc(v.ip || '原地址') + geoPanel.label(v.ip), v.dialMs > 0 ? ms(v.dialMs) : '—',
    v.error ? '—' : ms(v.statusMs),
    v.error ? `<span class="error">${esc(v.error)}</span>` :
      v.proxyOnly ? badge('仅代理接入', '') : v.selected ? badge('当前选中', 'good') : badge('可达', ''),
    time(v.checkedAt)
  ];
}

function renderTargets(reset) {
  if (reset) {
    probePage = 0;
    targets = (saved.entries || []).flatMap(e => e.upstreams.map((up, index) => ({
      entry: e.name, index, protocol: e.protocol, up,
      proxy: (saved.egresses || []).find(p => p.name === up.egress)
    })));
    $('target').innerHTML = targets.length ? targets.map((item, i) =>
      option(i, `${item.entry} · 上游 ${item.index + 1} · ${endpoint(item.up.host, item.up.port)} · ${item.up.egress || '直连'}`)
    ).join('') : option('', '暂无可诊断的线路');
    resetTarget();
  }
  const byTarget = new Map();
  for (const v of saved.results || []) {
    const key = JSON.stringify([v.entry, v.index]);
    if (!byTarget.has(key)) byTarget.set(key, []);
    byTarget.get(key).push(v);
  }
  const rows = [];
  for (const item of targets) {
    const {entry, index, up} = item;
    const label = `${esc(entry)} · ${index + 1}<small>${esc(endpoint(up.host, up.port))}</small>`;
    const results = byTarget.get(JSON.stringify([entry, index])) || [];
    if (results.length) {
      for (const v of results) rows.push([label, esc(up.egress || '直连'), ...resultRow(v)]);
    } else {
      rows.push([label, esc(up.egress || '直连'), esc(up.ip === 'auto' ? '优选' : up.ip || '原地址'), '—', '—', '暂无探测', '—']);
    }
  }
  const headers = ['入口 / 上游', '出口', '候选 IP', '拨号', '总耗时', '探测结果', '检测时间'];
  const size = listSize();
  const pages = Math.max(1, Math.ceil(rows.length / size));
  probePage = Math.min(pages - 1, probePage);
  $('probePages').hidden = pages === 1;
  $('probePrev').disabled = probePage === 0;
  $('probeNext').disabled = probePage + 1 === pages;
  text('probeCount', `第 ${probePage + 1} / ${pages} 页`);
  const visible = rows.slice(probePage * size, (probePage + 1) * size);
  $('probeSummary').innerHTML = rows.length ? table(headers, visible, [3, 4, 6]) : empty('请先添加并保存一条线路。');
  text('probeTime', `${rows.length} 项 · ${time(probeRefreshedAt)} 刷新`);
}

function updateDiagControls() {
  for (const id of ['target', 'dns', 'probe', 'mtr']) $(id).disabled = diagnosing || !target();
  $('traceIP').disabled = diagnosing || !target() || !!target().proxy;
  for (const button of $('diagMode').children) button.disabled = diagnosing;
}

function traceOptions(ips = []) {
  const item = target();
  if (!item) { $('traceIP').innerHTML = option('', '暂无目标'); return; }
  if (item.proxy) {
    $('traceIP').innerHTML = option('', `代理接入点 · ${item.proxy.address}`);
    return;
  }
  const fixed = item.up.ip && item.up.ip !== 'auto' ? item.up.ip : '';
  const results = (saved.results || []).filter(v => v.entry === item.entry && v.index === item.index);
  const selected = results.find(v => v.selected)?.ip;
  const choices = [...new Set([fixed, ...ips, ...results.map(v => v.ip)].filter(Boolean))];
  $('traceIP').innerHTML = option('', fixed || `${item.up.host} · DNS 首个地址`) +
    choices.filter(ip => ip !== fixed).map(ip => option(ip, ip, selected)).join('');
}

function clearTrace() {
  text('traceNote', '');
  text('traceResults', '');
}

function resetTarget() {
  clearTrace();
  text('diagNote', '');
  text('probeResults', '');
  const item = target();
  text('targetInfo', item
    ? `${item.entry} · ${endpoint(item.up.host, item.up.port)} · ${item.up.egress || '直连'}`
    : '请先在“线路与出口”中添加并保存一条线路。');
  traceOptions();
  updateDiagControls();
  text('diagScope', !item ? '' : [
    'DNS 查询由当前服务器发起。',
    item.protocol === 'minecraft' ? '总耗时包含拨号和 Minecraft 状态查询。' :
      item.proxy?.type === 'ss' ? 'TCP 经 SS 仅能测到代理接入时延，不参与 IP 优选。' : 'TCP 测试仅验证拨号。',
    item.protocol === 'tcp' && item.proxy?.type === 'ss' ? '' : '测速优选每 60 秒刷新，手动测速也会参与选路。'
  ].join(''));
  text('traceScope', !item ? '' : item.proxy
    ? '仅测试当前服务器到代理接入点的路径，不含代理到上游的路段。'
    : '从当前服务器发起测试。任播地址的路径可能随出口变化，中间跳未响应不代表业务丢包。');
}

async function diagnose(action) {
  const item = target();
  if (!item || diagnosing) return;
  const rev = saved.revision;
  const tracing = action === 'mtr';
  const statusId = tracing ? 'traceNote' : 'diagNote';
  const payload = {entry: item.entry, index: item.index};
  if (tracing && $('traceIP').value) payload.ip = $('traceIP').value;
  clearTrace();
  if (!tracing) text('probeResults', '');
  diagnosing = true;
  updateDiagControls();
  $(action).setAttribute('aria-busy', 'true');
  notice(statusId, tracing ? '正在跟踪路径，最多约 35 秒…' : action === 'dns' ? '正在解析地址…' : '正在测试候选地址…', 'pending');
  try {
    const data = await api('lines/' + action, 'POST', payload, 45000);
    if (rev !== saved.revision || item !== target()) return;
    if (tracing) {
      const method = data.method === 'icmp-tracert' ? 'ICMP tracert' : data.method === 'tcp-mtr' ? 'TCP MTR' : '路径跟踪';
      notice(statusId, `${method} · ${data.scope === 'proxy' ? '代理接入点' : '上游'} · ${data.target}`);
      const hops = data.hops || [];
      $('traceResults').innerHTML = hops.length ? table(
        ['跳数', '主机', '未响应率', '发送', '最近', '平均', '最佳', '最差'],
        hops.map(h => [
          count(h.ttl), esc(h.host) + geoPanel.label(h.host), `${Number(h.loss).toFixed(1)}%`, count(h.sent),
          ...[h.last, h.avg, h.best, h.worst].map(t => h.loss >= 100 ? '—' : ms(t))
        ]), [0, 2, 3, 4, 5, 6, 7]) : empty('未收到可显示的路径信息。');
    } else if (action === 'dns') {
      const ips = data.ips || [];
      traceOptions(ips);
      notice(statusId, `解析出 ${ips.length} 个地址 · ${ms(data.durationMs)}`);
      $('probeResults').innerHTML = ips.length ? table(['DNS 地址'], ips.map(ip => [esc(ip) + geoPanel.label(ip)])) : empty('未找到可用 IP。');
    } else {
      const results = data.results || [];
      traceOptions(results.map(v => v.ip));
      notice(statusId, `已完成 ${results.length} 项测试。可将可用 IP 写入草稿，保存后固定使用。`);
      $('probeResults').innerHTML = results.length ? table(
        ['候选 IP', '拨号', '总耗时', '结果', '检测时间', '操作'],
        results.map(v => [...resultRow(v), !v.error && !v.proxyOnly && v.ip
          ? `<button data-pin="${esc(v.ip)}" aria-label="将 ${esc(v.ip)} 写入草稿">写入草稿</button>` : '—']), [1, 2, 4, 5]) : empty('本次未返回测速数据。');
      loadLines();
    }
  } catch (error) {
    if (rev === saved.revision && item === target()) notice(statusId, error.message, 'error');
  } finally {
    $(action).removeAttribute('aria-busy');
    diagnosing = false;
    updateDiagControls();
  }
}

$('target').onchange = resetTarget;
$('traceIP').onchange = clearTrace;
$('editLines').onclick = () => navigate('lines');
for (const id of ['dns', 'probe', 'mtr']) $(id).onclick = () => diagnose(id);
$('probeResults').onclick = event => {
  const ip = event.target.dataset.pin;
  if (!ip || !target()) return;
  if (changed.has('lines') || draft.revision !== saved.revision || $('lineFields').disabled) {
    notice('diagNote', '线路草稿已有更改，请先保存或重新载入，再写入测试结果。', 'error');
    return;
  }
  const item = target();
  const i = draft.entries.findIndex(e => e.name === item.entry);
  const up = draft.entries[i].upstreams[item.index];
  up.mode = 'fixed';
  up.ip = ip;
  markDraft();
  renderLines();
  navigate('lines');
  notice('lineNote', `已将 ${ip} 写入 ${item.entry} 的上游 ${item.index + 1}，请确认后保存。`, 'pending');
  const field = document.querySelector(`[data-entry="${i}"] [data-up="${item.index}"] [name=ip]`);
  revealEditor(field);
  field.focus();
};

narrow.addEventListener('change', () => {
  sessionPage = playerPage = probePage = 0;
  renderSessions();
  renderPlayers();
  if (saved) renderTargets(false);
});

let timer;
let pollID = 0;
async function poll() {
  const id = ++pollID;
  clearTimeout(timer);
  if (!token || $('app').hidden) return;
  if (!document.hidden) {
    try {
      if (page === 'overview') {
        const data = await api(sessionList === 'active' ? 'stats?view=active' : 'stats');
        if (id === pollID) renderStats(data);
      }
      else {
        await api('health');
        notice('status', '已连接', 'badge good');
        text('networkError', '');
      }
      if (page === 'diagnostics' && !diagnosing) loadLines();
    } catch (error) {
      notice('status', '已中断', 'badge error');
      text('networkError', `${error.message} 正在重试，当前显示上次数据。`);
    }
  }
  if (id === pollID) timer = setTimeout(poll, page === 'overview' ? 2000 : 6000);
}

function login() {
  busy($('connect'), 'loginError', async () => {
    token = $('token').value.trim();
    const data = await api(sessionList === 'active' ? 'stats?view=active' : 'stats');
    try { sessionStorage.setItem('paperproxy-token', token); } catch {}
    $('token').value = '';
    $('login').hidden = true;
    $('app').hidden = false;
    geoPanel.refresh();
    renderStats(data);
    updateDiagControls();
    clearTimeout(timer);
    timer = setTimeout(poll, 2000);
  });
}

$('loginForm').onsubmit = event => { event.preventDefault(); login(); };
try { localStorage.removeItem('paperproxy-token'); } catch {}
try { $('token').value = sessionStorage.getItem('paperproxy-token') || ''; } catch {}
if ($('token').value) login();
