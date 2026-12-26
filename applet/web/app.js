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
    cntWan1: document.getElementById('cnt-wan1'),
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
    diagOutput: document.getElementById('diag-output')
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
        try { data = txt ? JSON.parse(txt) : null; } catch (_) {}
        if (!resp.ok) {
          var msg = (data && data.error) || txt || ('HTTP ' + resp.status);
          throw new Error(msg);
        }
        return data;
      });
    });
  }

  function toast(msg, tone) {
    if (sdk && typeof sdk.toast === 'function') {
      sdk.toast(msg, tone || 'ok');
    }
  }

  function syncHeight() {
    if (sdk && typeof sdk.syncHeight === 'function') {
      sdk.syncHeight();
    }
  }

  function cloneConfig(c) {
    return {
      follow_stock_bind: !!c.follow_stock_bind,
      clean_v6_bug: !!c.clean_v6_bug,
      wan2_iface_override: c.wan2_iface_override || '',
      wan2_devices: (c.wan2_devices || []).slice().sort(),
      wan1_devices: (c.wan1_devices || []).slice().sort(),
      extra_wan2_macs: (c.extra_wan2_macs || []).slice().sort(),
      strict_ula: c.strict_ula || ''
    };
  }

  function isDirty() {
    if (!state || !draft) return false;
    return JSON.stringify(cloneConfig(state.config)) !== JSON.stringify(cloneConfig(draft));
  }

  function updateDirtyBar() {
    if (isDirty()) {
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
    var m = String(raw || '').trim().toLowerCase().replace(/-/g, ':');
    if (!/^[0-9a-f]{2}(:[0-9a-f]{2}){5}$/.test(m)) return '';
    if (m === '00:00:00:00:00:00' || m === 'ff:ff:ff:ff:ff:ff') return '';
    return m;
  }

  function getDraftPolicy(mac) {
    if (!draft) return 'auto';
    if (draft.wan1_devices.indexOf(mac) >= 0) return 'wan1';
    if (draft.wan2_devices.indexOf(mac) >= 0 || draft.extra_wan2_macs.indexOf(mac) >= 0) return 'wan2';
    return 'auto';
  }

  // Strictly mutually exclusive policy assignment for a MAC.
  function setDraftPolicy(mac, mode) {
    if (!draft) return;
    draft.wan1_devices = draft.wan1_devices.filter(function (x) { return x !== mac; });
    draft.wan2_devices = draft.wan2_devices.filter(function (x) { return x !== mac; });
    draft.extra_wan2_macs = draft.extra_wan2_macs.filter(function (x) { return x !== mac; });
    if (mode === 'wan1') {
      draft.wan1_devices.push(mac);
      draft.wan1_devices.sort();
    } else if (mode === 'wan2') {
      var isKnown = (state && state.devices || []).some(function (d) { return d.mac === mac && !d.is_custom_mac; });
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
    list.forEach(function (d) { existing[d.mac] = d; });

    // Include newly added draft custom MACs immediately before saving.
    (draft ? draft.extra_wan2_macs : []).forEach(function (mac) {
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
          mangle_counter: { packets: 0, bytes: 0 }
        };
        list.unshift(added);
        existing[mac] = added;
      }
    });

    list.forEach(function (d) {
      var p = getDraftPolicy(d.mac);
      d._draftPolicy = p;
      var followStock = draft ? draft.follow_stock_bind : true;
      d._effective = (p === 'wan1')
        ? 'wan1'
        : (p === 'wan2' || (followStock && d.stock_bound_wan2) ? 'wan2' : 'wan1');
      d._overridden = (p === 'wan1' && d.stock_bound_wan2);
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

    els.mWan1.textContent = wan.wan1_iface ? (wan.wan1_iface + ' · ' + wan.wan1_mark) : '未探测';
    els.mWan1Sub.textContent = wan.wan1_table || '主宽带默认出口';

    els.mWan2.textContent = wan.wan2_iface ? (wan.wan2_iface + ' · ' + wan.wan2_mark) : '未探测';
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
      els.mBugState.textContent = '已防护（干净）';
      els.mBugSub.textContent = s.total_bug_cleaned > 0
        ? ('累计自动清理 ' + s.total_bug_cleaned + ' 条裸规则')
        : 'V6LanBindWan 无误打标规则';
    }

    var nd = s.nat_dw6 || { packets: 0, bytes: 0 };
    var ns = s.nat_stock || { packets: 0, bytes: 0 };
    els.natSummary.textContent = 'NAT66 伪装：插件兜底 ' + nd.packets + ' 包（' + formatBytes(nd.bytes) + '） · 原厂 ULA 伪装 ' + ns.packets + ' 包（' + formatBytes(ns.bytes) + '）';
    els.lastSync.textContent = '上次同步：' + formatTime(s.last_sync_at);
  }

  function renderSettings() {
    if (!draft) return;
    els.optFollowStock.checked = !!draft.follow_stock_bind;
    els.optCleanBug.checked = !!draft.clean_v6_bug;
    els.optWan2Iface.value = draft.wan2_iface_override || '';
    els.optStrictUla.value = draft.strict_ula || '';
  }

  function makeBadge(text, tone) {
    var span = document.createElement('span');
    span.className = 'badge ' + (tone || 'muted');
    span.textContent = text;
    return span;
  }

  function renderDevices() {
    var list = buildRenderedDevices();
    var cAll = list.length;
    var cWan2 = 0, cWan1 = 0, cOnline = 0;
    list.forEach(function (d) {
      if (d._effective === 'wan2') cWan2++;
      if (d._draftPolicy === 'wan1') cWan1++;
      if (d.online) cOnline++;
    });
    els.cntAll.textContent = String(cAll);
    els.cntWan2.textContent = String(cWan2);
    els.cntWan1.textContent = String(cWan1);
    els.cntOnline.textContent = String(cOnline);

    var q = searchQuery.trim().toLowerCase();
    var filtered = list.filter(function (d) {
      if (currentFilter === 'wan2' && d._effective !== 'wan2') return false;
      if (currentFilter === 'wan1' && d._draftPolicy !== 'wan1') return false;
      if (currentFilter === 'online' && !d.online) return false;
      if (q) {
        var hay = (d.name + ' ' + d.ip + ' ' + d.mac + ' ' + d.interface).toLowerCase();
        if (hay.indexOf(q) < 0) return false;
      }
      return true;
    });

    els.deviceList.innerHTML = '';
    if (filtered.length === 0) {
      var empty = document.createElement('div');
      empty.className = 'empty';
      empty.textContent = '当前筛选条件下暂无设备';
      els.deviceList.appendChild(empty);
      syncHeight();
      return;
    }

    filtered.forEach(function (d) {
      var row = document.createElement('div');
      row.className = 'device-row' +
        (d._effective === 'wan2' ? ' egress-wan2' : '') +
        (d._draftPolicy === 'wan1' ? ' policy-wan1' : '');

      var main = document.createElement('div');
      main.className = 'dev-main';

      var title = document.createElement('div');
      title.className = 'dev-title';

      var dot = document.createElement('span');
      dot.className = 'dot ' + (d.online ? 'online' : 'offline');
      title.appendChild(dot);

      var nameEl = document.createElement('span');
      nameEl.className = 'dev-name';
      nameEl.textContent = d.name || d.ip || d.mac;
      title.appendChild(nameEl);

      if (d.stock_bound_wan2) {
        title.appendChild(makeBadge('原厂绑定 WAN2', 'blue'));
      }
      if (d._overridden) {
        title.appendChild(makeBadge('已由 WAN1 白名单覆盖', 'amber'));
      } else if (d._effective === 'wan2') {
        title.appendChild(makeBadge('走 WAN2 IPv6', 'teal'));
      }
      if (d.is_custom_mac) {
        title.appendChild(makeBadge('自定义 MAC', 'violet'));
      }

      var meta = document.createElement('div');
      meta.className = 'dev-meta';
      var parts = [];
      if (d.ip) parts.push(d.ip);
      parts.push(d.mac);
      if (d.interface) parts.push(d.interface);
      if (d.mangle_counter && d.mangle_counter.packets > 0) {
        parts.push('已分流 ' + d.mangle_counter.packets + ' 包 · ' + formatBytes(d.mangle_counter.bytes));
      }
      parts.forEach(function (p) {
        var sp = document.createElement('span');
        sp.textContent = p;
        meta.appendChild(sp);
      });

      main.appendChild(title);
      main.appendChild(meta);

      var actions = document.createElement('div');
      actions.className = 'dev-actions';

      var seg = document.createElement('div');
      seg.className = 'seg';
      seg.setAttribute('role', 'group');
      seg.setAttribute('aria-label', (d.name || d.mac) + ' 出口模式');

      [
        { mode: 'auto', label: '跟随原厂' },
        { mode: 'wan1', label: '固定 WAN1' },
        { mode: 'wan2', label: '固定 WAN2' }
      ].forEach(function (opt) {
        var btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'seg-btn' + (d._draftPolicy === opt.mode ? ' active' : '');
        btn.dataset.mode = opt.mode;
        btn.textContent = opt.label;
        btn.addEventListener('click', function () {
          setDraftPolicy(d.mac, opt.mode);
        });
        seg.appendChild(btn);
      });

      actions.appendChild(seg);
      row.appendChild(main);
      row.appendChild(actions);
      els.deviceList.appendChild(row);
    });

    syncHeight();
  }

  function applyState(nextState, preserveDraft) {
    state = nextState;
    if (!preserveDraft || !draft || !isDirty()) {
      draft = cloneConfig(nextState.config);
      renderSettings();
    }
    renderMetrics();
    renderDevices();
    updateDirtyBar();
  }

  function loadState(refresh, showToast) {
    var path = refresh ? 'api/state?refresh=1' : 'api/state';
    return apiRequest(path).then(function (data) {
      applyState(data, !refresh);
      if (showToast) toast('状态已刷新', 'ok');
    }).catch(function (err) {
      els.statusBadge.className = 'badge red';
      els.statusBadge.textContent = '连接失败';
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
      body: JSON.stringify(draft)
    }).then(function (data) {
      applyState(data, false);
      toast('策略已保存并生效', 'ok');
    }).catch(function (err) {
      toast('保存失败：' + (err.message || err), 'err');
      els.errorBanner.textContent = '保存失败：' + (err.message || err);
      els.errorBanner.classList.remove('hidden');
      syncHeight();
    }).finally(function () {
      saving = false;
      els.saveBtn.disabled = false;
      els.saveBtn.textContent = '保存并立即生效';
    });
  }

  // Event bindings
  els.refreshBtn.addEventListener('click', function () {
    loadState(false, true);
  });

  els.syncBtn.addEventListener('click', function () {
    els.syncBtn.disabled = true;
    apiRequest('api/sync', { method: 'POST' }).then(function (data) {
      applyState(data, true);
      toast('已立即同步双 WAN IPv6 规则', 'ok');
    }).catch(function (err) {
      toast('同步失败：' + (err.message || err), 'err');
    }).finally(function () {
      els.syncBtn.disabled = false;
    });
  });

  els.saveBtn.addEventListener('click', saveConfig);

  els.discardBtn.addEventListener('click', function () {
    if (!state) return;
    draft = cloneConfig(state.config);
    renderSettings();
    renderDevices();
    updateDirtyBar();
    toast('已撤销未保存修改', 'ok');
  });

  els.devSearch.addEventListener('input', function () {
    searchQuery = els.devSearch.value || '';
    renderDevices();
  });

  els.filterTabs.addEventListener('click', function (ev) {
    var btn = ev.target.closest('button[data-filter]');
    if (!btn) return;
    currentFilter = btn.dataset.filter;
    Array.prototype.forEach.call(els.filterTabs.querySelectorAll('.tab'), function (t) {
      t.classList.toggle('active', t === btn);
    });
    renderDevices();
  });

  els.addMacBtn.addEventListener('click', function () {
    var mac = normalizeMac(els.customMacInput.value);
    if (!mac) {
      toast('请输入合法 MAC 地址（如 02:aa:bb:cc:dd:ee）', 'err');
      return;
    }
    if (draft && draft.wan1_devices.indexOf(mac) >= 0) {
      toast('该 MAC 原在 WAN1 白名单中，已自动互斥切换为固定 WAN2', 'ok');
    }
    setDraftPolicy(mac, 'wan2');
    els.customMacInput.value = '';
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
    apiRequest('api/diagnostics').then(function (data) {
      els.diagOutput.textContent = (data && data.text) || '(空)';
      els.diagOutput.classList.remove('hidden');
      syncHeight();
    }).catch(function (err) {
      toast('读取诊断信息失败：' + (err.message || err), 'err');
    }).finally(function () {
      els.diagBtn.disabled = false;
    });
  });

  loadState(false, false);
  pollTimer = setInterval(function () {
    if (!document.hidden && !saving) {
      loadState(false, false);
    }
  }, 15000);
  window.addEventListener('beforeunload', function () {
    if (pollTimer) clearInterval(pollTimer);
  });
})();
