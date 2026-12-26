(function () {
  'use strict';

  var sdk = window.ZTEPlusSDK;
  var state = null;
  var draft = null;
  var currentFilter = 'all';
  var searchQuery = '';
  var saving = false;
  var pollTimer = null;

  var els = {
    statusBadge: document.getElementById('status-badge'),
    mockBadge: document.getElementById('mock-badge'),
    errorBanner: document.getElementById('error-banner'),
    mWan1: document.getElementById('m-wan1'),
    mWan1Sub: document.getElementById('m-wan1-sub'),
    mWan2: document.getElementById('m-wan2'),
    mWan2Sub: document.getElementById('m-wan2-sub'),
    mW2Count: document.getElementById('m-w2-count'),
    mW2Traffic: document.getElementById('m-w2-traffic'),
    mBugState: document.getElementById('m-bug-state'),
    mBugSub: document.getElementById('m-bug-sub'),
    natSummary: document.getElementById('nat-summary'),
    lastSync: document.getElementById('last-sync'),
    dirtyBar: document.getElementById('dirty-bar'),
    refreshBtn: document.getElementById('refresh-btn'),
    syncBtn: document.getElementById('sync-btn'),
    saveBtn: document.getElementById('save-btn'),
    discardBtn: document.getElementById('discard-btn'),
    devSearch: document.getElementById('dev-search'),
    filterTabs: document.getElementById('filter-tabs'),
    cntAll: document.getElementById('cnt-all'),
    cntWan2: document.getElementById('cnt-wan2'),

    cntOnline: document.getElementById('cnt-online'),
    deviceList: document.getElementById('device-list'),
    customMacInput: document.getElementById('custom-mac-input'),
    addMacBtn: document.getElementById('add-mac-btn'),
    optFollowStock: document.getElementById('opt-follow-stock'),
    optCleanBug: document.getElementById('opt-clean-bug'),
    optWan2Iface: document.getElementById('opt-wan2-iface'),
    optStrictUla: document.getElementById('opt-strict-ula'),
    advancedDetails: document.getElementById('advanced-details'),
    diagBtn: document.getElementById('diag-btn'),
    diagOutput: document.getElementById('diag-output'),
  };

  function apiBase() {
    if (sdk && typeof sdk.apiBase === 'function') {
      return sdk.apiBase() || '';
    }
    return '';
  }

  function apiRequest(relPath, opts) {
    var url = apiBase() + '/' + relPath.replace(/^\/+/, '');
    var fetchOpts = Object.assign({ credentials: 'same-origin' }, opts || {});
    return fetch(url, fetchOpts).then(function (resp) {
      return resp.text().then(function (txt) {
        var data = null;
        try {
          data = txt ? JSON.parse(txt) : null;
        } catch (_) {}
        if (!resp.ok) {
          var msg = (data && data.error) || txt || 'HTTP ' + resp.status;
          throw new Error(msg);
        }
        return data;
      });
    });
  }

  function toast(msg, tone) {
    if (sdk && typeof sdk.toast === 'function') {
      sdk.toast(msg, tone || 'ok');
    } else {
      el('message').textContent = msg;
      el('message').hidden = false;
      clearTimeout(toast.timer);
      toast.timer = setTimeout(() => (el('message').hidden = true), 3200);
    }
  }

  function syncHeight() {
    if (sdk && typeof sdk.syncHeight === 'function') {
      requestAnimationFrame(() => sdk.syncHeight());
    }
  }

  function cloneConfig(c) {
    return {
      manager: Object.assign({ mode: 'stock', ratio: 50, failover: false, probe: false }, c.manager, {
        ports: (c.manager.ports || []).slice(),
        deny6: (c.manager.deny6 || []).slice(),
        v4: Object.assign({}, c.manager.v4),
      }),
      follow_stock_bind: !!c.follow_stock_bind,
      clean_v6_bug: !!c.clean_v6_bug,
      wan2_iface_override: c.wan2_iface_override || '',
      wan2_devices: (c.wan2_devices || []).slice().sort(),
      wan1_devices: (c.wan1_devices || []).slice().sort(),
      extra_wan2_macs: (c.extra_wan2_macs || []).slice().sort(),
      strict_ula: c.strict_ula || '',
    };
  }

  function isDirty() {
    if (!state || !draft) return false;
    return JSON.stringify(cloneConfig(state.config)) !== JSON.stringify(cloneConfig(draft));
  }

  function updateDirtyBar() {
    if (state) tick();
    if (isDirty() && !state.sync.manager.Pending) {
      els.dirtyBar.classList.remove('hidden');
    } else {
      els.dirtyBar.classList.add('hidden');
    }
    syncHeight();
  }

  function formatBytes(n) {
    n = Number(n) || 0;
    if (n < 1024) return n + ' B';
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KiB';
    if (n < 1024 * 1024 * 1024) return (n / (1024 * 1024)).toFixed(2) + ' MiB';
    return (n / (1024 * 1024 * 1024)).toFixed(2) + ' GiB';
  }

  function formatTime(iso) {
    if (!iso) return '-';
    try {
      var d = new Date(iso);
      if (isNaN(d.getTime())) return iso;
      return d.toLocaleTimeString('zh-CN', { hour12: false });
    } catch (_) {
      return iso;
    }
  }

  function normalizeMac(raw) {
    var m = String(raw || '')
      .trim()
      .toLowerCase()
      .replace(/-/g, ':');
    if (!/^[0-9a-f]{2}(:[0-9a-f]{2}){5}$/.test(m)) return '';
    if (m === '00:00:00:00:00:00' || m === 'ff:ff:ff:ff:ff:ff') return '';
    return m;
  }

  function getDraftPolicy(mac) {
    if (!draft) return 'auto';
    if (draft.manager.deny6.includes(mac)) return 'block';
    if (draft.wan1_devices.indexOf(mac) >= 0) return 'wan1';
    if (draft.wan2_devices.indexOf(mac) >= 0 || draft.extra_wan2_macs.indexOf(mac) >= 0) return 'wan2';
    return 'auto';
  }

  // Strictly mutually exclusive policy assignment for a MAC.
  function setDraftPolicy(mac, mode) {
    if (!draft) return;
    draft.manager.deny6 = draft.manager.deny6.filter((x) => x !== mac);
    if (mode === 'block') draft.manager.deny6.push(mac);
    draft.wan1_devices = draft.wan1_devices.filter(function (x) {
      return x !== mac;
    });
    draft.wan2_devices = draft.wan2_devices.filter(function (x) {
      return x !== mac;
    });
    draft.extra_wan2_macs = draft.extra_wan2_macs.filter(function (x) {
      return x !== mac;
    });
    if (mode === 'wan1') {
      draft.wan1_devices.push(mac);
      draft.wan1_devices.sort();
    } else if (mode === 'wan2') {
      var isKnown = ((state && state.devices) || []).some(function (d) {
        return d.mac === mac && !d.is_custom_mac;
      });
      if (isKnown) {
        draft.wan2_devices.push(mac);
        draft.wan2_devices.sort();
      } else {
        draft.extra_wan2_macs.push(mac);
        draft.extra_wan2_macs.sort();
      }
    }
    renderDevices();
    updateDirtyBar();
  }

  function buildRenderedDevices() {
    var list = (state && state.devices ? state.devices : []).map(function (d) {
      return Object.assign({}, d);
    });
    var existing = {};
    list.forEach(function (d) {
      existing[d.mac] = d;
    });

    // Include newly added draft custom MACs immediately before saving.
    (draft
      ? [
          ...new Set([
            ...draft.extra_wan2_macs,
            ...draft.wan1_devices,
            ...draft.wan2_devices,
            ...draft.manager.deny6,
            ...Object.keys(draft.manager.v4),
          ]),
        ]
      : []
    ).forEach(function (mac) {
      if (!existing[mac]) {
        var added = {
          mac: mac,
          ip: '',
          name: '自定义 MAC 设备',
          online: false,
          interface: '',
          policy: 'wan2',
          is_custom_mac: true,
          stock_bound_wan2: false,
          overridden_by_wan1: false,
          effective_egress: 'wan2',
          mangle_counter: { packets: 0, bytes: 0 },
        };
        list.unshift(added);
        existing[mac] = added;
      }
    });

    list.forEach((d) => {
      d._draftPolicy = getDraftPolicy(d.mac);
    });
    return list;
  }

  function renderMetrics() {
    if (!state) return;
    var s = state.sync || {};
    var wan = s.wan || {};

    if (s.mock_mode) {
      els.mockBadge.classList.remove('hidden');
    } else {
      els.mockBadge.classList.add('hidden');
    }

    if (s.ok) {
      els.statusBadge.className = 'badge green';
      els.statusBadge.textContent = '运行中';
      els.errorBanner.classList.add('hidden');
    } else {
      els.statusBadge.className = 'badge red';
      els.statusBadge.textContent = '需检查';
      els.errorBanner.textContent = s.error || '双 WAN IPv6 状态异常';
      els.errorBanner.classList.remove('hidden');
    }

    els.mWan1.textContent = wan.wan1_iface ? wan.wan1_iface + ' · ' + wan.wan1_mark : '未探测';
    els.mWan1Sub.textContent = wan.wan1_table || '主宽带默认出口';

    els.mWan2.textContent = wan.wan2_iface ? wan.wan2_iface + ' · ' + wan.wan2_mark : '未探测';
    els.mWan2Sub.textContent = wan.wan2_ipv6_addr ? wan.wan2_ipv6_addr : '无公网 IPv6 地址';

    var w2Cnt = (s.effective_wan2_macs || []).length;
    var w1Cnt = (s.effective_wan1_macs || []).length;
    els.mW2Count.textContent = w2Cnt + ' 台' + (w1Cnt > 0 ? ' / 白名单 ' + w1Cnt : '');
    var tm = s.total_mangle || { packets: 0, bytes: 0 };
    els.mW2Traffic.textContent = tm.packets + ' 包 · ' + formatBytes(tm.bytes);

    if (s.v6_bug_rule_count > 0) {
      els.mBugState.textContent = '残留 ' + s.v6_bug_rule_count + ' 条';
      els.mBugSub.textContent = '建议开启自动清理 Bug 开关';
    } else {
      els.mBugState.textContent = '未发现异常';
      els.mBugSub.textContent =
        s.total_bug_cleaned > 0
          ? '累计自动清理 ' + s.total_bug_cleaned + ' 条裸规则'
          : 'V6LanBindWan 无误打标规则';
    }

    var nd = s.nat_dw6 || { packets: 0, bytes: 0 };
    var ns = s.nat_stock || { packets: 0, bytes: 0 };
    els.natSummary.textContent =
      'NAT66 伪装：插件兜底 ' +
      nd.packets +
      ' 包（' +
      formatBytes(nd.bytes) +
      '） · 原厂 ULA 伪装 ' +
      ns.packets +
      ' 包（' +
      formatBytes(ns.bytes) +
      '）';
    els.lastSync.textContent = '同步于 ' + formatTime(s.last_sync_at);
  }

  function renderSettings() {
    if (!draft) return;
    els.optFollowStock.checked = !!draft.follow_stock_bind;
    els.optCleanBug.checked = !!draft.clean_v6_bug;
    els.optWan2Iface.value = draft.wan2_iface_override || '';
    els.optStrictUla.value = draft.strict_ula || '';
  }

  let page = 1;
  const limit = 8,
    expanded = new Set();
  function node(tag, cls, text) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  }
  function applied(d, i) {
    const s = state.sync,
      m = s.manager,
      h = m.Hardware,
      r = m.Rules || {};
    if (!s.ok) return '';
    const port = /^eth([1-4])$/.exec(d.interface || '')?.[1];
    let out = m.Routes?.[i]?.[d.mac] || r.PortRoutes?.[i]?.[port] || r.Defaults?.[i];
    if (!out && state.config.manager.mode === 'stock') {
      if (i === 1 && (s.effective_wan2_macs || []).includes(d.mac)) out = 'wan2';
      else if (i === 0 && d.stock_bound_wan2) out = 'wan2';
      else if (h.Mode === '端口绑定' && port && r.BoundPorts?.includes(Number(port))) out = 'wan2';
    }
    return out === 'wan2' && m.PauseUntil ? 'paused' : out || '';
  }
  const routeName = { wan1: 'WAN1', wan2: 'WAN2', block: '阻断', paused: 'WAN2 暂停' };
  function renderRules() {
    const s = state.sync,
      m = s.manager,
      h = m.Hardware,
      r = m.Rules || {},
      c = state.config.manager;
    const ports = (nums) => nums?.map((n) => 'LAN' + n).join('、') || '端口待确认';
    const ips = r.BoundIPs?.length ? r.BoundIPs : Object.values(s.stock_wan2_ip_by_mac || {});
    const devices = state.devices || [];
    const stock =
      h.Mode === '设备绑定'
        ? '设备绑定' + (ips.length ? ' · ' + ips.length + ' 个 IP' : '')
        : h.Mode === '端口绑定'
          ? '端口绑定 · ' + ports(r.BoundPorts)
          : h.Mode === '负载均衡'
            ? '负载均衡' + (r.Ratio ? ' · WAN1 / WAN2 ' + r.Ratio : '')
            : h.Mode || '模式未知';
    const via = {
      stock: '原厂' + stock,
      device: '插件指定设备',
      port: '插件端口分流 · ' + ports(c.ports),
      balance: '插件按设备加权 · WAN2 ' + c.ratio + '%',
    };
    const disabled = h.Known && !h.Enabled;
    const status = disabled
      ? '总开关已关闭'
      : !s.ok
        ? '同步异常，规则待确认'
        : m.PauseUntil
          ? '公网转发已暂停'
          : m.Pending
            ? '试用中'
            : '';
    const title = c.mode === 'stock' && !h.Known ? '原厂模式未知' : via[c.mode];
    el('rule-title').textContent = [status, disabled ? '' : title].filter(Boolean).join(' · ');
    const body = el('rule-body');
    body.replaceChildren();
    function line(name, text) {
      const row = node('div', 'rule-item');
      row.append(node('small', '', name), node('span', '', text));
      body.append(row);
    }
    if (h.Known && h.Enabled && h.Port)
      line('上联口', 'LAN' + h.Port + (s.wan?.wan2_iface ? ' · ' + s.wan.wan2_iface : ''));
    if (c.mode !== 'stock' && h.Known && !disabled) line('原厂设置', stock);
    if (h.Mode === '设备绑定' && ips.length) line('原厂绑定 IP', ips.join('、'));
    if (!disabled && s.ok) {
      for (const i of [0, 1]) {
        const matches = devices.filter((d) => ['wan2', 'paused'].includes(applied(d, i)));
        const parts = [];
        if (r.Defaults?.[i]) parts.push('默认 ' + routeName[r.Defaults[i]]);
        for (const [port, rule] of Object.entries(r.PortRoutes?.[i] || {}))
          parts.push('LAN' + port + ' → ' + routeName[rule]);
        if (matches.length)
          parts.push(
            'WAN2 设备 ' +
              matches.map((d) => (d.ip && d.ip !== '0.0.0.0' ? d.ip : d.name || d.mac)).join('、'),
          );
        line(
          i ? 'IPv6' : 'IPv4',
          parts.join(' · ') || (c.mode === 'stock' ? '按原厂规则转发' : '未识别到 WAN2 设备'),
        );
      }
    }
    line(
      '规则来源',
      m.Pending ? '当前试用配置' : '最近同步的配置，不含未提交修改。设备命中情况不代表公网实测。',
    );
  }
  function autoRoute(d, i) {
    if (!isDirty() && state.sync.manager.Rules) {
      const current = applied(d, i);
      if (current) return current;
    }
    const m = draft.manager;
    if (m.mode === 'stock') return d.stock_bound_wan2 && (!i || draft.follow_stock_bind) ? 'wan2' : '';
    if (m.mode === 'device') return 'wan1';
    if (m.mode === 'balance') return isDirty() ? '' : state.sync.manager.Routes[i]?.[d.mac] || '';
    if (m.mode === 'port' && /^eth[1-4]$/.test(d.interface))
      return m.ports.includes(Number(d.interface.slice(-1))) ? 'wan2' : 'wan1';
    return '';
  }
  function renderDevices() {
    if (!draft) return;
    const list = buildRenderedDevices();
    const counts = { all: list.length, online: 0, manual: 0, wan2: 0 };
    const filtered = list.filter((d) => {
      d.sel = [draft.manager.v4[d.mac] || 'auto', d._draftPolicy];
      d.dest = d.sel.map((x, i) => (x === 'auto' ? autoRoute(d, i) : x));
      if (d.online) counts.online++;
      if (d.dest.includes('wan2')) counts.wan2++;
      const manual = d.sel.some((x) => x !== 'auto');
      if (manual) counts.manual++;
      const match =
        currentFilter === 'all' ||
        (currentFilter === 'online'
          ? d.online
          : currentFilter === 'manual'
            ? manual
            : d.dest.includes(currentFilter));
      return (
        match &&
        [d.name, d.ip, d.mac, d.interface].join(' ').toLowerCase().includes(searchQuery.trim().toLowerCase())
      );
    });
    for (const k in counts) el('cnt-' + k).textContent = counts[k];
    const pages = Math.max(1, Math.ceil(filtered.length / limit));
    page = Math.min(pages, Math.max(1, page));
    const from = (page - 1) * limit;
    el('range').textContent = filtered.length
      ? from + 1 + '–' + Math.min(from + limit, filtered.length) + ' / ' + filtered.length + ' 台设备'
      : '没有匹配的设备';
    el('page').textContent = page + ' / ' + pages;
    el('prev').disabled = page === 1;
    el('next').disabled = page === pages;
    const body = els.deviceList,
      focus = document.activeElement?.dataset.focus;
    const fragment = document.createDocumentFragment();
    if (!filtered.length) fragment.append(node('div', 'empty', '没有找到设备，请更换筛选条件或搜索内容。'));
    for (const d of filtered.slice(from, from + limit)) {
      const entry = node('div', 'entry'),
        row = node('div', 'gridrow'),
        id = node('button', 'identity');
      const ip = d.ip && d.ip !== '0.0.0.0' ? d.ip : '';
      const title = d.name && d.name !== ip && d.name !== '0.0.0.0' ? d.name : '';
      const tag = title || ip || '未命名设备';
      const info = node('span', 'info'),
        dot = node('i', 'dot ' + (d.online ? 'online' : 'offline'));
      const desc =
        title && ip ? ip : ip ? (d.stock_bound_wan2 ? '原厂绑定 WAN2' : d.online ? '在线' : '离线') : d.mac;
      info.append(node('b', '', tag), node('small', '', desc));
      id.append(dot, info);
      id.dataset.focus = d.mac + '-info';
      id.title = tag + ' · ' + (d.online ? '在线' : '离线');
      id.setAttribute('aria-label', id.title + '，查看详情');
      const details = node('div', 'meta');
      details.hidden = !expanded.has(d.mac);
      id.setAttribute('aria-expanded', !details.hidden);
      id.onclick = () => {
        details.hidden = !details.hidden;
        if (details.hidden) expanded.delete(d.mac);
        else expanded.add(d.mac);
        id.setAttribute('aria-expanded', !details.hidden);
        syncHeight();
      };
      const stats = d.mangle_counter;
      const fields = [
        d.online ? '在线' : '离线',
        'MAC ' + d.mac,
        d.interface,
        d.stock_bound_wan2 ? '原厂绑定 WAN2' : '',
        stats?.packets ? 'IPv6 标记 ' + stats.packets + ' 包 · ' + formatBytes(stats.bytes) : '',
      ];
      for (const f of fields) if (f) details.append(node('span', '', f));
      const port = /^eth[1-4]$/.test(d.interface) ? 'LAN' + d.interface.slice(-1) : d.interface || '—';
      row.append(id, node('span', 'port', port));
      const actions = node('div', 'dev-actions');
      for (const [i, family] of ['IPv4', 'IPv6'].entries()) {
        const label = node('label'),
          sel = node('select', d.dest[i]);
        const auto = d.sel[i] === 'auto' ? d.dest[i] : '';
        const autoText = auto ? '自动 · ' + (routeName[auto] || auto.toUpperCase()) : '自动';
        const labels = { auto: autoText, wan1: '固定 WAN1', wan2: '固定 WAN2', block: '阻断公网' };
        for (const k in labels) sel.add(new Option(labels[k], k));
        sel.value = d.sel[i];
        sel.dataset.focus = d.mac + '-' + i;
        sel.setAttribute('aria-label', tag + ' ' + family);
        const route = applied(d, i);
        if (route && state.sync.ok)
          details.append(node('span', '', family + ' 当前规则 ' + routeName[route]));
        sel.onchange = () => {
          if (i) setDraftPolicy(d.mac, sel.value);
          else {
            if (sel.value === 'auto') delete draft.manager.v4[d.mac];
            else draft.manager.v4[d.mac] = sel.value;
            renderDevices();
            updateDirtyBar();
          }
        };
        label.append(node('span', '', family), sel);
        actions.append(label);
      }
      row.append(actions);
      entry.append(row, details);
      fragment.append(entry);
    }
    body.replaceChildren(fragment);
    if (focus)
      Array.from(body.querySelectorAll('[data-focus]'))
        .find((n) => n.dataset.focus === focus)
        ?.focus({ preventScroll: true });
    syncHeight();
  }

  const el = (id) => document.getElementById(id);
  function showPage(name) {
    for (const btn of document.querySelectorAll('[data-page]')) {
      const active = btn.dataset.page === name;
      btn.setAttribute('aria-pressed', active);
      el(btn.dataset.page).hidden = !active;
    }
    syncHeight();
  }
  for (const btn of document.querySelectorAll('[data-page]')) btn.onclick = () => showPage(btn.dataset.page);
  el('mode-jump').onclick = () => showPage('settings');
  el('prev').onclick = () => {
    page--;
    renderDevices();
  };
  el('next').onclick = () => {
    page++;
    renderDevices();
  };
  el('add').onclick = () => {
    el('custom').hidden = !el('custom').hidden;
    el('add').setAttribute('aria-expanded', !el('custom').hidden);
    if (!el('custom').hidden) els.customMacInput.focus();
    syncHeight();
  };
  for (const n of document.querySelectorAll('details')) n.addEventListener('toggle', syncHeight);
  let target = false;
  for (let i = 1; i <= 4; i++) {
    el('uplink').add(new Option('LAN' + i, i));
    const l = document.createElement('label'),
      box = document.createElement('input');
    box.type = 'checkbox';
    box.value = i;
    box.onchange = () => {
      draft.manager.ports = Array.from(el('ports').querySelectorAll(':checked'), (n) => Number(n.value));
      updateDirtyBar();
    };
    l.append(box, ' LAN' + i);
    el('ports').append(l);
  }
  function manager() {
    const m = draft.manager,
      status = state.sync.manager,
      h = status.Hardware;
    const recovery = {
      off: 'WAN2 总开关已关闭。重开后请单独核对 IPv6。',
      waiting: 'WAN2 已开启，两个协议均未就绪。请检查接线和地址获取状态。',
      v6disabled:
        '已读到 WAN2 的 IPv6 开关关闭。如需恢复双栈，请在原厂网络 → IPv6 配置 → WAN2（次要）中启用 IPv6（WAN）。',
      v4only:
        status.IPv6Switch === 'on'
          ? 'WAN2 的 IPv6 开关已开启，尚未就绪，请检查地址、默认路由、NAT66 和探测结果。'
          : '仅 IPv4 就绪。原厂重开 WAN2 可能关闭 IPv6，请检查网络 → IPv6 配置 → WAN2（次要）→ IPv6（WAN），再核对地址和默认路由。',
      v6only: '仅 IPv6 就绪，请检查 WAN2 的 IPv4 地址和默认路由。',
      dual: 'WAN2 双栈检查通过，设备实际出口需单独验证。',
      unknown: '无法读取原厂状态。',
    }[status.Recovery];
    const changed = status.Changes?.length ? '与关闭前不同，请复核' + status.Changes.join('、') + '。' : '';
    el('recovery').textContent = changed + recovery;
    el('recovery').hidden = !changed && ['dual', 'unknown'].includes(status.Recovery);
    const rt = status.Runtime;
    el('stock-links').hidden = !rt?.Main;
    if (rt?.Main) {
      const role = (id, iface, up) => [id, iface, up ? '已连接' : '未连接'].filter(Boolean).join(' · ');
      el('stock-links').textContent =
        '原厂链路　WAN1 ' +
        role(rt.Main, rt.MainIface, rt.MainUp) +
        '　/　WAN2 ' +
        role(rt.Second, rt.SecondIface, rt.SecondUp);
    }
    // Always report the router's mode, independently of the policy draft.
    const modeTag = el('wan2-mode');
    const modeKnown = h.Known && h.Enabled && ['设备绑定', '端口绑定', '负载均衡', '故障转移', '未绑定'].includes(h.Mode);
    modeTag.textContent = modeKnown ? h.Mode : h.Known && !h.Enabled ? '已关闭' : '模式未知';
    modeTag.classList.toggle('inactive', !modeKnown);
    el('stock').textContent = !h.Known
      ? '原厂状态未知'
      : h.Enabled
        ? 'WAN2 · LAN' + h.Port + ' · ' + h.Mode
        : 'WAN2 已关闭';
    el('quality').replaceChildren(
      ...status.Links.map((q, i) => {
        const tile = document.createElement('div'),
          title = document.createElement('small'),
          line = document.createElement('b');
        title.textContent = 'WAN' + ((i % 2) + 1) + ' / IPv' + (i < 2 ? 4 : 6);
        line.textContent = q.Ready
          ? q.RTT
            ? q.RTT + ' ms'
            : q.Failures
              ? '探测失败 ' + q.Failures + ' 次'
              : '路由就绪'
          : '不可用';
        line.className = q.Ready ? '' : 'down';
        tile.append(title, line);
        if (q.Samples) tile.append('丢包 ' + q.Lost + '/' + q.Samples);
        return tile;
      }),
    );
    el('mode').value = m.mode;
    el('mode-jump').textContent =
      (m.mode !== state.config.manager.mode ? '草稿 · ' : '默认 · ') + el('mode').selectedOptions[0].text;
    el('follow').hidden = m.mode !== 'stock';
    el('fallback').hidden = m.mode === 'stock';
    el('probe-note').hidden = !m.probe;

    for (const [idx, id] of ['primary-state', 'secondary-state'].entries()) {
      el(id).replaceChildren(
        ...[0, 2].map((offset) => {
          const q = status.Links[idx + offset],
            family = offset ? 'IPv6' : 'IPv4';
          const label = q.Ready ? '就绪' : '未就绪';
          const n = node('span', q.Ready ? 'ok' : 'down', family + (q.Ready ? '' : ' 异常'));
          n.title = family + ' ' + label + (q.RTT ? ' · ' + q.RTT + ' ms' : '');
          n.setAttribute('aria-label', n.title);
          return n;
        }),
      );
    }
    el('ports').hidden = m.mode !== 'port';
    for (const box of el('ports').querySelectorAll('input')) {
      box.disabled = Number(box.value) === h.Port && !m.ports.includes(h.Port);
      box.checked = m.ports.includes(Number(box.value));
    }
    el('weight').hidden = m.mode !== 'balance';
    el('ratio').value = m.ratio;
    el('share').textContent = m.ratio + '%';
    el('hint').textContent = {
      stock: '保留原厂默认路线，可为单台设备指定出口。',
      device: '未指定设备默认走 WAN1。',
      port: '选中入口下的所有设备共享 WAN2，其他入口走 WAN1。',
      balance: '按 br0 的 IPv4 邻居表和 MAC 稳定分配双栈出口，未识别设备走 WAN1。权重不代表流量占比。',
    }[m.mode];
    el('probe').checked = m.probe;
    el('failover').checked = m.failover;
    el('failover').disabled = m.mode === 'stock';
    els.optFollowStock.disabled = m.mode !== 'stock';
    if (!target) {
      el('enabled').value = h.Enabled ? '1' : '0';
      el('uplink').value = h.Port || 1;
    }
    el('admin').href = 'http://' + location.hostname + '/#/net/net';
    el('admin').hidden = state.sync.mock_mode;
    if (state.sync.mock_mode) el('admin').removeAttribute('href');
    const on = el('enabled').value === '1',
      port = Number(el('uplink').value);
    el('uplink').disabled = !on;
    el('check').textContent = !h.Known
      ? '无法读取，需在原厂核实'
      : on && m.mode === 'port' && m.ports.includes(port)
        ? '冲突：此口已选为设备入口'
        : h.Enabled === on && (!on || port === h.Port)
          ? changed + recovery
          : '待在原厂页面' + (on ? '开启 WAN2 并选择 LAN' + port : '关闭 WAN2');
    tick();
  }
  let pauseBusy = false;
  el('pause').onclick = async () => {
    if (pauseBusy || !state) return;
    const pause = !state.sync.manager.PauseUntil;
    if (pause && !window.confirm('暂停 LAN 经 WAN2 的公网转发 10 分钟？使用联通的设备可能掉线。可随时恢复。'))
      return;
    pauseBusy = true;
    el('pause').disabled = true;
    try {
      const data = await apiRequest('api/pause', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ Pause: pause }),
      });
      applyState(data, true);
      toast(pause ? '已下发暂停规则' : '已撤销暂停规则', 'ok');
    } catch (err) {
      toast(err.message, 'err');
      await loadState(false, false);
    } finally {
      pauseBusy = false;
      tick();
    }
  };
  function tick(timer) {
    if (state) {
      const m = state.sync.manager,
        end = m.PauseUntil;
      el('pause').disabled =
        pauseBusy || !!m.Pending || (!end && (!state.sync.ok || m.Recovery !== 'dual' || isDirty()));
      el('secondary-label').textContent = end
        ? '转发暂停'
        : m.Hardware.Known && m.Hardware.Enabled
          ? '原厂模式' + (m.Hardware.Port ? ' · LAN' + m.Hardware.Port : '')
          : m.Hardware.Known
            ? '副线路'
            : '原厂模式';
      el('pause').textContent = end ? '立即恢复' : '暂停出站';
      el('flow').textContent = end
        ? 'WAN2 公网转发 · ' +
          (m.Error ? '规则异常，请检查' : Math.max(0, Math.ceil((end - Date.now()) / 1000)) + ' 秒后恢复')
        : 'WAN2 公网转发';
      if (!saving) els.saveBtn.disabled = !!end;
      if (!saving) els.saveBtn.textContent = end ? '需先恢复转发' : '试用策略';
    }
    const until = state?.sync.manager.Pending;
    el('trial').classList.toggle('hidden', !until);
    if (until && !saving && Math.floor(Date.now() / 1000) === until + 1 && !document.hidden && timer)
      loadState(false, false);
    el('workspace').inert = !state || !!until;
    if (until)
      el('remaining').textContent =
        '试用中 · ' + Math.max(0, until - Math.floor(Date.now() / 1000)) + ' 秒后恢复';
  }
  setInterval(() => tick(true), 1000);
  for (const id of ['uplink', 'enabled'])
    el(id).onchange = () => {
      target = true;
      manager();
    };
  for (const id of ['probe', 'failover', 'mode', 'ratio'])
    el(id).oninput = () => {
      draft.manager[id] =
        id === 'ratio' ? Number(el(id).value) : id === 'mode' ? el(id).value : el(id).checked;
      if (draft.manager.mode === 'stock') draft.manager.failover = false;
      manager();
      renderDevices();
      updateDirtyBar();
    };
  for (const id of ['keep', 'undo'])
    el(id).onclick = async () => {
      try {
        const data = await apiRequest('api/trial', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ Keep: id === 'keep', Pending: state.sync.manager.Pending }),
        });
        applyState(data, false);
        toast(id === 'keep' ? '已保存' : '已恢复', 'ok');
      } catch (e) {
        toast(e.message, 'err');
        loadState(false, false);
      }
    };
  function applyState(nextState, preserveDraft) {
    const dirty = isDirty() && !state?.sync.manager.Pending;
    state = nextState;
    if (!preserveDraft || !draft || !dirty || state.sync.manager.Pending) {
      draft = cloneConfig(nextState.config);
      renderSettings();
    }
    manager();
    renderMetrics();
    renderRules();
    if (!preserveDraft || !els.deviceList.contains(document.activeElement) || state.sync.manager.Pending)
      renderDevices();
    updateDirtyBar();
  }

  function loadState(refresh, showToast) {
    var path = refresh ? 'api/state?refresh=1' : 'api/state';
    return apiRequest(path)
      .then(function (data) {
        applyState(data, true);
        if (showToast) toast('状态已刷新', 'ok');
      })
      .catch(function (err) {
        els.statusBadge.className = 'badge red';
        els.statusBadge.textContent = '连接失败';
        el('wan2-mode').textContent = '读取失败';
        el('wan2-mode').classList.add('inactive');
        els.errorBanner.textContent = '读取插件状态失败：' + (err.message || err);
        els.errorBanner.classList.remove('hidden');
        if (showToast) toast('刷新失败：' + (err.message || err), 'err');
        syncHeight();
      });
  }

  function saveConfig() {
    if (!draft || saving) return;
    saving = true;
    els.saveBtn.disabled = true;
    els.saveBtn.textContent = '保存中...';
    apiRequest('api/config', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(draft),
    })
      .then(function (data) {
        applyState(data, false);
        el('trial').scrollIntoView?.({ block: 'nearest' });
        toast('请检查联网并确认保留', 'ok');
      })
      .catch(function (err) {
        toast('保存失败：' + (err.message || err), 'err');
        els.errorBanner.textContent = '保存失败：' + (err.message || err);
        els.errorBanner.classList.remove('hidden');
        syncHeight();
      })
      .finally(function () {
        saving = false;
        els.saveBtn.disabled = false;
        els.saveBtn.textContent = '试用策略';
      });
  }

  // Event bindings
  els.refreshBtn.addEventListener('click', function () {
    loadState(false, true);
  });

  els.syncBtn.addEventListener('click', function () {
    els.syncBtn.disabled = true;
    apiRequest('api/sync', { method: 'POST' })
      .then(function (data) {
        applyState(data, true);
        toast('已同步双栈规则', 'ok');
      })
      .catch(function (err) {
        toast('同步失败：' + (err.message || err), 'err');
      })
      .finally(function () {
        els.syncBtn.disabled = false;
      });
  });

  els.saveBtn.addEventListener('click', saveConfig);

  els.discardBtn.addEventListener('click', function () {
    if (!state) return;
    draft = cloneConfig(state.config);
    manager();
    renderSettings();
    renderDevices();
    updateDirtyBar();
    toast('已撤销未保存修改', 'ok');
  });

  els.devSearch.addEventListener('input', function () {
    page = 1;
    searchQuery = els.devSearch.value || '';
    renderDevices();
  });

  els.filterTabs.addEventListener('click', function (ev) {
    var btn = ev.target.closest('button[data-filter]');
    if (!btn) return;
    page = 1;
    currentFilter = btn.dataset.filter;
    Array.prototype.forEach.call(els.filterTabs.querySelectorAll('.tab'), function (t) {
      t.classList.toggle('active', t === btn);
      t.setAttribute('aria-pressed', t === btn);
    });
    renderDevices();
  });

  els.addMacBtn.addEventListener('click', function () {
    var mac = normalizeMac(els.customMacInput.value);
    if (!mac) {
      el('custom-error').textContent = '请检查 MAC 地址格式';
      return;
    }
    if (draft && draft.wan1_devices.indexOf(mac) >= 0) {
      toast('该 MAC 原在 WAN1 白名单中，已自动互斥切换为固定 WAN2', 'ok');
    }
    el('custom-error').textContent = '';
    el('custom').hidden = true;
    el('add').setAttribute('aria-expanded', 'false');
    els.devSearch.value = searchQuery = mac;
    els.filterTabs.querySelector('[data-filter=all]').click();
    setDraftPolicy(mac, 'wan2');
    els.customMacInput.value = '';
    els.devSearch.focus();
  });

  els.optFollowStock.addEventListener('change', function () {
    if (!draft) return;
    draft.follow_stock_bind = !!els.optFollowStock.checked;
    renderDevices();
    updateDirtyBar();
  });

  els.optCleanBug.addEventListener('change', function () {
    if (!draft) return;
    draft.clean_v6_bug = !!els.optCleanBug.checked;
    updateDirtyBar();
  });

  els.optWan2Iface.addEventListener('input', function () {
    if (!draft) return;
    draft.wan2_iface_override = els.optWan2Iface.value.trim();
    updateDirtyBar();
  });

  els.optStrictUla.addEventListener('input', function () {
    if (!draft) return;
    draft.strict_ula = els.optStrictUla.value.trim().toLowerCase();
    updateDirtyBar();
  });

  els.advancedDetails.addEventListener('toggle', function () {
    syncHeight();
  });

  els.diagBtn.addEventListener('click', function () {
    els.diagBtn.disabled = true;
    apiRequest('api/diagnostics')
      .then(function (data) {
        els.diagOutput.textContent = (data && data.text) || '(空)';
        els.diagOutput.classList.remove('hidden');
        syncHeight();
      })
      .catch(function (err) {
        toast('读取诊断信息失败：' + (err.message || err), 'err');
      })
      .finally(function () {
        els.diagBtn.disabled = false;
      });
  });

  loadState(false, false);
  pollTimer = setInterval(function () {
    if (
      !document.hidden &&
      !saving &&
      !pauseBusy &&
      (state?.sync.manager.Pending ||
        !document.activeElement?.matches('select:focus-visible,input:focus-visible'))
    ) {
      loadState(false, false);
    }
  }, 15000);
  window.addEventListener('beforeunload', function () {
    if (pollTimer) clearInterval(pollTimer);
  });
})();
