'use strict';

// Geolocation stays on this server. Only addresses on the currently rendered
// page are resolved, in batches, without adding work to the TCP accept loop.
const geoPanel = (() => {
  let state, pollTimer, requestID = 0, paintQueued = false, painting = false;
  const locations = new Map();
  const codes = id => [...new Set(splitList($(id).value.toUpperCase()))];
  const available = () => !!state?.database.available;
  const names = typeof Intl.DisplayNames === 'function'
    ? new Intl.DisplayNames(['zh-CN'], {type:'region', fallback:'code'}) : null;
  const region = code => /^[A-Z]{2}$/.test(code) ? names?.of(code) || code : code;
  function place(info) {
    if (info.local) return '内网或保留地址';
    if (!info.found) return '归属地未知';
    return [...new Set([info.countryCode ? region(info.countryCode) : info.country,
      info.region, info.city].filter(Boolean))].join(' · ');
  }
  function label(ip) {
    if (!ip || !/^[0-9a-f:.]+$/i.test(ip) || !/[.:]/.test(ip)) return '';
    if (available() && !paintQueued) {
      paintQueued = true;
      queueMicrotask(paint);
    }
    return `<small data-geo="${esc(ip)}" class="geoPlace">${esc(locations.get(ip) || '')}</small>`;
  }
  function geoCells() {
    return Array.from(document.querySelectorAll('[data-geo]')).filter(node => !node.closest('[hidden]'));
  }
  async function paint() {
    paintQueued = false;
    if (painting || !available() || !token) return;
    const version = state.database.path;
    const ips = [...new Set(geoCells().map(node => node.dataset.geo))].filter(ip => !locations.has(ip));
    painting = true;
    try {
      while (ips.length) {
        const data = await api('geoip/lookup', 'POST', {ips: ips.splice(0, 64)});
        if (state?.database.path !== version) return;
        for (const [ip, info] of Object.entries(data)) {
          if (locations.size >= 768) locations.delete(locations.keys().next().value);
          locations.set(ip, place(info));
        }
      }
      for (const node of geoCells()) node.textContent = locations.get(node.dataset.geo) || '';
    } catch {
      // Optional labels must never block the live traffic display.
    } finally {
      painting = false;
      if (version !== state?.database.path) queueMicrotask(paint);
    }
  }
  function syncLists() {
    for (const [id, parent] of [['countryAllow', 'allowTools'], ['countryBlock', 'blockTools']]) {
      const group = $(parent).querySelector('div');
      if (!group) continue;
      group.replaceChildren();
      for (const code of codes(id).slice(0, 256)) {
        const chip = document.createElement('button');
        chip.type = 'button';
        const name = region(code);
        chip.innerHTML = `<span>${esc(name)}${name === code ? '' : ' · ' + esc(code)}</span> ×`;
        chip.setAttribute('aria-label', '移除 ' + name);
        chip.onclick = () => {
          $(id).value = codes(id).filter(v => v !== code).join(',');
          $(id).dispatchEvent(new Event('input', {bubbles:true}));
        };
        group.append(chip);
      }
    }
  }
  function setupCountries(id, parent, action) {
    const common = 'CN HK MO TW JP KR SG US GB DE FR CA AU'.split(' ');
    const iso = 'AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW'.split(' ');
    const select = document.createElement('select');
    const title = '添加' + action + '的国家或地区';
    select.setAttribute('aria-label', title);
    select.add(new Option('＋ ' + title, ''));
    for (const code of new Set([...common, ...iso])) select.add(new Option(code + ' · ' + region(code), code));
    select.onchange = () => {
      if (!select.value) return;
      $(id).value = [...new Set([...codes(id), select.value])].join(',');
      select.value = '';
      $(id).dispatchEvent(new Event('input', {bubbles:true}));
    };
    $(parent).append(select, document.createElement('div'));
  }
  function actionLabel() {
    const kind = $('geoEdition').value;
    const same = available() && state?.edition === kind;
    text('geoDownload', state?.job.busy ? '正在更新' : same ? '一键更新' : available() ? '下载并切换' : '下载并启用');
    text('geoSourceHint', (kind === 'city' ? '城市库更大，部分地区仅提供国家信息。' : '国家库适合访问控制和日常查询。') +
      '下载后立即启用，保留当前规则。');
  }
  function show(data) {
    clearTimeout(pollTimer);
    const old = state;
    const db = data.database, job = data.job;
    const switched = !old || old.database.path !== db.path || old.database.buildEpoch !== db.buildEpoch ||
      (old.job.busy && !job.busy) || old.database.available !== db.available;
    state = data;
    if (switched) {
      locations.clear();
      text('geoAnswer', '');
      if (data.edition) $('geoEdition').value = data.edition;
      if (document.activeElement !== $('geoDb')) $('geoDb').value = db.path || '';
      document.querySelectorAll('[data-geo]').forEach(node => { node.textContent = ''; });
      paint();
    }
    const installed = db.available;
    notice('geoState', installed ? '已启用' : db.path ? '文件不可用' : '未安装',
      installed ? 'badge good' : db.path ? 'badge error' : 'badge');
    const build = db.buildEpoch ? new Date(db.buildEpoch * 1000).toLocaleDateString('zh-CN') : '';
    text('geoDetails', installed ? [db.type, build, bytes(db.size)].filter(Boolean).join(' · ') :
      db.path ? '找不到有效的本地数据库，请重新下载或加载。' : '安装后可查看连接来源、诊断 IP 归属地并按地区过滤。');
    text('geoCurrentPath', db.path || '尚未指定文件');
    $('geoCredit').hidden = !db.type.startsWith('DBIP-') && page !== 'access';
    $('geoAutoRow').hidden = !data.edition;
    $('geoAuto').checked = data.autoUpdate;
    $('geoAuto').disabled = $('geoEdition').disabled = $('geoLoad').disabled = job.busy;
    $('geoDownload').disabled = job.busy || !data.downloadable;
    $('geoDownload').setAttribute('aria-busy', String(job.busy));
    $('geoProgress').hidden = !job.busy;
    if (job.total) {
      $('geoProgress').max = job.total;
      $('geoProgress').value = job.received || 0;
    } else $('geoProgress').removeAttribute('value');
    actionLabel();
    text('geoError', [db.restricted ? '国家规则缺少可用数据库，已暂停接入新连接。请重新下载或加载数据库。' : '',
      db.error, job.error].filter(Boolean).join('\n'));
    const progress = job.received ? ' · ' + bytes(job.received) + (job.total ? ' / ' + bytes(job.total) : '') : '';
    notice('geoFeedback', job.error ? (installed ? '仍在使用原数据库' : '此次未启用新库') :
      job.busy ? job.stage + progress : (job.stage || '') + (job.finishedAt ? ' · ' + date(job.finishedAt) : ''), job.busy ? 'pending' : '');
    if (job.busy) pollTimer = setTimeout(refresh, 1200);
  }
  async function refresh() {
    const id = ++requestID;
    try {
      const data = await api('geoip');
      if (id === requestID) show(data);
    } catch (e) {
      if (id !== requestID) return;
      text('geoError', e.message);
      if (state?.job.busy && token) pollTimer = setTimeout(refresh, 5000);
    }
  }
  async function change(path, method, body) {
    clearTimeout(pollTimer);
    const id = ++requestID;
    for (const el of ['geoAuto','geoDownload','geoEdition','geoLoad']) $(el).disabled = true;
    text('geoError', '');
    try {
      const result = await api('geoip/' + path, method, body, 45000);
      if (id === requestID) show(result);
    } catch (e) {
      if (id !== requestID) return;
      if (state) show(state);
      else refresh();
      text('geoError', e.message);
    }
  }
  document.addEventListener('DOMContentLoaded', () => {
    setupCountries('countryAllow','allowTools','允许');
    setupCountries('countryBlock','blockTools','阻止');
    syncLists();
    $('geoEdition').onchange = actionLabel;
    $('geoDownload').onclick = async () => {
      const edition = $('geoEdition').value;
      if (available() && state.edition !== edition &&
        !await confirmation('切换 GeoIP 数据库？','切换后，新连接将使用新库判断国家或地区。原文件和当前名单都会保留。','下载并切换')) return;
      change('update','POST',{edition});
    };
    $('geoAuto').onchange = () => change('auto','PUT',{enabled:$('geoAuto').checked});
    $('geoLocal').onsubmit = event => {
      event.preventDefault();
      change('local','PUT',{path:$('geoDb').value.trim()});
    };
    $('geoLookup').onsubmit = event => {
      event.preventDefault();
      busy($('geoCheck'), 'geoLookupError', async () => {
        text('geoAnswer','');
        const info = await api('geoip/lookup','POST',{ip:$('geoAddress').value.trim()});
        const code = info.countryCode ? ' (' + info.countryCode + ')' : '';
        $('geoAnswer').innerHTML = `<strong>${esc(place(info) + code)}</strong>
          <p>${badge(info.allowed ? '允许' : '拒绝',info.allowed ? 'good' : 'error')}${esc(info.reason)}</p>`;
      });
    };
  });
  return {label, syncLists, refresh, available, codes, paint};
})();
