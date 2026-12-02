/* ==========================================================================
   WebScreen console.js — device center + shared console shell.
   Diagnostics and settings are mounted by diagnostics.js / settings.js through
   the hash router (#/devices, #/diagnostics, #/settings).
   ========================================================================== */
(function () {
  'use strict';

  const WS = window.WS;
  const state = {
    devices: [], devicesLoaded: false, devicesLoading: false, deviceError: null,
    events: [], eventsError: null, status: null, statusError: null, authEnabled: false,
    ignored: new Set(), showIgnored: false, search: '', filter: 'all', sort: 'name',
    selectedSerial: null, settings: WS.settings.get(), route: 'devices', activeModule: null,
    infoCache: new Map(), infoInFlight: new Map(), infoUnsupported: false,
    devicePollTimer: null, statusPollTimer: null, cards: new Map(), skeletonShown: false
  };
  const dom = {};
  function $(id) { return document.getElementById(id); }

  function cacheDom() {
    ['appShell', 'serviceDot', 'serviceStateText', 'versionText', 'cmdTitle', 'cmdSub', 'cmdRefresh',
      'themeBtn', 'langSelect', 'logoutBtn', 'view-devices', 'view-diagnostics', 'view-settings',
      'serviceWarnings', 'statTotal', 'statOnline', 'statStreaming', 'statUsb', 'statWifi',
      'deviceCount',
      'deviceSearch', 'filterChips', 'toggleIgnoredBtn', 'toggleIgnoredLabel', 'sortSelect',
      'deviceGrid', 'deviceState', 'deviceEvents', 'eventsCopyBtn', 'ignoredPanel', 'ignoredList',
      'deviceDetail', 'detailName', 'detailSerial', 'detailBody', 'detailClose', 'consoleBackdrop',
      'diagRoot', 'settingsRoot', 'navRail', 'rescanBtn', 'pairBtn', 'addWirelessBtn',
      'cmdService', 'cmdServiceDot', 'cmdServiceText'
    ].forEach(function (id) { dom[id] = $(id); });
  }

  function setText(el, value) {
    if (!el) return;
    const next = String(value === undefined || value === null ? '' : value);
    if (el.textContent !== next) el.textContent = next;
  }
  function iconButton(iconName, labelKey, onClick) {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'btn btn--icon btn--sm btn--subtle';
    btn.innerHTML = WS.icon(iconName);
    const label = i18n.t(labelKey);
    btn.setAttribute('title', label);
    btn.setAttribute('aria-label', label);
    if (onClick) btn.addEventListener('click', onClick);
    return btn;
  }
  function badge(text, cls) {
    const span = document.createElement('span');
    span.className = 'badge' + (cls ? ' ' + cls : '');
    span.textContent = text;
    return span;
  }
  function infoBar(kind, title, message, actions) {
    const bar = document.createElement('div');
    bar.className = 'info-bar info-bar--' + kind;
    bar.innerHTML = WS.icon(kind === 'danger' || kind === 'warning' ? 'warning' : 'info');
    const body = document.createElement('div');
    body.className = 'info-bar__body';
    if (title) body.appendChild(WS.el('div', { class: 'info-bar__title', text: title }));
    if (message) body.appendChild(WS.el('div', { text: message }));
    bar.appendChild(body);
    (actions || []).forEach(function (action) {
      const row = document.createElement('div');
      row.className = 'info-bar__actions';
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'btn btn--sm';
      btn.textContent = action.label;
      btn.addEventListener('click', action.onClick);
      row.appendChild(btn);
      bar.appendChild(row);
    });
    return bar;
  }
  function errorMessage(err) {
    if (!err) return i18n.t('unknown_error');
    if (err.notImplemented) return i18n.t('not_implemented');
    return err.message || String(err);
  }
  function toastError(prefixKey, err) {
    WS.toast((prefixKey ? i18n.t(prefixKey) + ': ' : '') + errorMessage(err), 'error');
  }
  function routeName() {
    const hash = (location.hash || '').replace(/^#\/?/, '');
    return (hash === 'diagnostics' || hash === 'settings') ? hash : 'devices';
  }
  function isDesktop() { return window.innerWidth >= 1280; }

  /* -------------------------------------------------------------- status */
  async function fetchStatus(quiet) {
    try {
      const data = await WS.api('/api/status', { timeoutMs: 8000 });
      state.status = data;
      state.statusError = null;
      if (data && typeof data.auth_enabled === 'boolean') setAuthEnabled(data.auth_enabled);
      renderStatus();
      return data;
    } catch (e) {
      state.statusError = e;
      renderStatus();
      if (!quiet) WS.addLog('warning', 'status', errorMessage(e));
      return null;
    }
  }
  function stateLabel(name) {
    const key = 'st_' + String(name || 'STOPPED');
    const label = i18n.t(key);
    return label === key ? String(name || '') : label;
  }
  function renderStatus() {
    const s = state.status;
    let serviceDotClass = 'status-dot';
    if (s) {
      if (s.state === 'RUNNING') serviceDotClass += ' status-dot--online';
      else if (s.state === 'DEGRADED' || s.state === 'RECOVERING' || s.state === 'STARTING') serviceDotClass += ' status-dot--warning status-dot--pulse';
      else serviceDotClass += ' status-dot--danger';
    } else serviceDotClass += ' status-dot--danger';
    if (dom.serviceDot) dom.serviceDot.className = serviceDotClass;
    if (dom.cmdServiceDot) dom.cmdServiceDot.className = serviceDotClass;
    if (dom.cmdService) dom.cmdService.hidden = !s;
    if (s) {
      setText(dom.serviceStateText, stateLabel(s.state) + (s.version ? ' · v' + s.version : ''));
      setText(dom.cmdServiceText, stateLabel(s.state));
      setText(dom.versionText, 'WebScreen v' + (s.version || '?') + ' · ' +
        (s.mode === 'local-root' ? i18n.t('mode_local_root') : i18n.t('mode_nas')));
      if (s.devices) {
        setText(dom.statTotal, s.devices.total);
        setText(dom.statOnline, s.devices.online);
        setText(dom.statStreaming, s.devices.streaming);
        setText(dom.statUsb, s.devices.usb);
        setText(dom.statWifi, s.devices.wifi);
      }
    } else if (state.statusError) setText(dom.serviceStateText, i18n.t('unknown'));

    const container = dom.serviceWarnings;
    if (!container) return;
    WS.clear(container);
    if (s && s.warnings && s.warnings.length) {
      s.warnings.forEach(function (warning) { container.appendChild(infoBar('warning', i18n.t('warnings'), warning, [])); });
    }
    if (s && ['RUNNING', 'DEGRADED', 'RECOVERING', 'STARTING'].indexOf(s.state) < 0) {
      container.appendChild(infoBar('danger', i18n.t('service_state') + ': ' + stateLabel(s.state),
        s.state_message || '', [{ label: i18n.t('retry'), onClick: function () { fetchStatus(); } }]));
    }
    if (state.statusError && !s) {
      container.appendChild(infoBar('danger', i18n.t('load_devices_failed_desc'), errorMessage(state.statusError),
        [{ label: i18n.t('retry'), onClick: function () { refreshAll(); } }]));
    }
  }
  function setAuthEnabled(enabled) {
    state.authEnabled = !!enabled;
    if (dom.logoutBtn) dom.logoutBtn.hidden = !state.authEnabled;
  }

  /* -------------------------------------------------------------- events */
  async function fetchEvents() {
    try {
      const data = await WS.api('/api/adb/events?limit=60', { timeoutMs: 8000 });
      state.events = (data && Array.isArray(data.events)) ? data.events : [];
      state.eventsError = null;
      renderEvents();
      if (state.selectedSerial) renderDetail();
    } catch (e) {
      state.eventsError = e;
      WS.addLog('warning', 'events', errorMessage(e));
    }
  }
  function renderEvents() {
    const list = dom.deviceEvents;
    if (!list) return;
    WS.clear(list);
    if (!state.events.length) {
      const li = document.createElement('li');
      li.className = 'field__hint';
      li.textContent = i18n.t('no_events');
      list.appendChild(li);
      return;
    }
    state.events.slice(0, 30).forEach(function (ev) {
      if (!ev) return;
      const li = document.createElement('li');
      li.style.cssText = 'display:flex;gap:8px;align-items:flex-start;font-size:12px;line-height:1.45';
      const dot = document.createElement('span');
      dot.className = 'status-dot ' + (ev.level === 'error' ? 'status-dot--danger'
        : ev.level === 'warn' || ev.level === 'warning' ? 'status-dot--warning' : 'status-dot--idle');
      dot.style.marginTop = '5px';
      const time = document.createElement('span');
      time.className = 'muted nowrap';
      time.style.cssText = 'font-size:10.5px;font-family:var(--font-mono)';
      time.textContent = WS.fmt.time(ev.time, { short: true });
      const message = document.createElement('span');
      message.className = 'grow';
      message.style.wordBreak = 'break-word';
      message.textContent = ev.message || '';
      li.appendChild(dot);
      li.appendChild(time);
      li.appendChild(message);
      list.appendChild(li);
    });
  }

  /* ------------------------------------------------------------- devices */
  function normalizeADBDevice(d) {
    if (!d) return null;
    const status = String(d.status || '').toUpperCase();
    const online = status === 'ONLINE' || status === 'CONNECTING' || d.raw_state === 'device' || d.status === 'device';
    const address = d.address || (String(d.serial || '').indexOf(':') > 0 ? d.serial : '');
    let ip = '', port = '';
    if (address && address.indexOf(':') > 0) {
      const idx = address.lastIndexOf(':');
      ip = address.slice(0, idx);
      port = address.slice(idx + 1);
    }
    return {
      serial: String(d.serial || ''), hardwareID: d.hardware_id || '',
      name: String(d.name || d.auto_name || d.serial || ''), autoName: String(d.auto_name || ''),
      model: String(d.model || ''), transport: String(d.transport || (ip ? 'WiFi' : 'USB')),
      address: address, wifiAddr: d.wifi_addr || '', status: status || 'UNKNOWN',
      rawState: d.raw_state || '', online: online, streaming: !!d.streaming,
      lastSeen: d.last_seen || '', ip: ip, port: String(port || '0'),
      deviceType: 'android', source: 'adb'
    };
  }
  function normalizeLegacyDevice(d) {
    if (!d) return null;
    const id = String(d.device_id || d.id || '');
    if (!id) return null;
    const status = String(d.status || '').toLowerCase();
    const stateName = String(d.state || '').toUpperCase();
    const online = status === 'connected' || status === 'device' || stateName === 'ONLINE';
    let ip = String(d.ip || '');
    let port = d.port === undefined || d.port === null ? '0' : String(d.port);
    if (!ip && id.indexOf(':') > 0) {
      const idx = id.lastIndexOf(':');
      ip = id.slice(0, idx);
      port = id.slice(idx + 1);
    }
    return {
      serial: id, hardwareID: '', name: String(d.name || d.model || id), autoName: String(d.model || ''),
      model: String(d.model || ''), transport: String(d.connection || (ip ? 'WiFi' : 'USB')),
      address: ip ? (ip + (port && port !== '0' ? ':' + port : '')) : '', wifiAddr: '',
      status: online ? 'ONLINE' : (status === 'unauthorized' ? 'UNAUTHORIZED' : 'OFFLINE'),
      rawState: stateName || status, online: online, streaming: !!d.streaming, lastSeen: '',
      ip: ip, port: port, deviceType: String(d.device_type || 'android'), source: 'legacy'
    };
  }
  async function fetchDevices() {
    if (state.devicesLoading) return;
    state.devicesLoading = true;
    let list = [];
    let adbError = null;
    try {
      try {
        const adb = await WS.api('/api/adb/devices', { timeoutMs: 9000 });
        list = ((adb && adb.devices) || []).map(normalizeADBDevice).filter(function (d) { return d && d.serial; });
        if (!Array.isArray(list)) list = [];
      } catch (e) { adbError = e; }
      if (!list.length) {
        const legacy = await WS.api('/api/device/list', { timeoutMs: 9000 });
        list = ((legacy && legacy.devices) || []).map(normalizeLegacyDevice).filter(function (d) { return d && d.serial; });
        if (!Array.isArray(list)) list = [];
      }
      state.devices = list;
      state.devicesLoaded = true;
      state.deviceError = null;
      list.forEach(function (dev) { ensureDeviceConfig(dev); requestDeviceInfo(dev); });
      renderDevices();
      if (state.selectedSerial) {
        const still = list.filter(function (d) { return d.serial === state.selectedSerial; })[0];
        if (still) renderDetail(); else closeDetail();
      }
    } catch (e) {
      state.deviceError = adbError || e;
      state.devicesLoaded = true;
      renderDevices();
      WS.addLog('warning', 'devices', errorMessage(state.deviceError));
    } finally {
      state.devicesLoading = false;
    }
  }

  /* ------------------------------------------------------- device config */
  function defaultDriverConfig() {
    const s = WS.settings.get();
    return {
      video_codec: s.defaultCodec || 'h264',
      video_bit_rate: s.defaultBitrate || '8000000',
      max_fps: s.defaultFps || '60',
      audio: s.defaultAudio === false ? 'false' : 'true',
      control: 'true'
    };
  }
  function localConfigs() {
    const stored = WS.storeGet('device_configs', {});
    return stored && typeof stored === 'object' ? stored : {};
  }
  function ensureDeviceConfig(dev) {
    const configs = localConfigs();
    let cfg = configs[dev.serial];
    if (!cfg || typeof cfg !== 'object') {
      cfg = {
        device_type: dev.deviceType || 'android', device_id: dev.serial,
        device_ip: dev.ip || '0', device_port: String(dev.port || '0'),
        av_sync: false, use_local_timestamp: false, quality_mode: 'auto',
        driver_config: defaultDriverConfig()
      };
    }
    if (!cfg.driver_config || typeof cfg.driver_config !== 'object') cfg.driver_config = defaultDriverConfig();
    cfg.device_type = dev.deviceType || cfg.device_type || 'android';
    cfg.device_id = dev.serial;
    if (dev.ip) cfg.device_ip = String(dev.ip);
    if (dev.port !== undefined && dev.port !== null && String(dev.port) !== '') cfg.device_port = String(dev.port);
    else if (cfg.device_port === undefined || cfg.device_port === null) cfg.device_port = '0';
    else cfg.device_port = String(cfg.device_port);
    if (dev.name) cfg.device_name = String(dev.name);
    if (!cfg.device_ip) cfg.device_ip = '0';
    configs[dev.serial] = cfg;
    WS.storeSet('device_configs', configs);
    return cfg;
  }

  /* ---------------------------------------------------- automatic quality */
  function parseResolution(resolution) {
    const m = String(resolution || '').match(/(\d+)\s*[x×]\s*(\d+)/);
    return m ? Math.max(Number(m[1]), Number(m[2])) : 0;
  }
  function roundTargetSize(value) {
    const steps = [720, 1080, 1440, 1920, 2160];
    for (let i = 0; i < steps.length; i++) if (value <= steps[i]) return steps[i];
    return steps[steps.length - 1];
  }
  function computeAutoQuality(dev) {
    const s = WS.settings.get();
    const tier = s.qualityTier || 'auto';
    if (tier === 'compat' || s.compatMode) {
      return { video_codec: 'h264', max_size: '1280', max_fps: '30', video_bit_rate: '4000000' };
    }
    if (tier === 'smooth') {
      return { video_codec: s.defaultCodec || 'h264', max_size: '1280', max_fps: '30', video_bit_rate: '4000000' };
    }
    const info = state.infoCache.get(dev.serial);
    const deviceLong = parseResolution(info && info.data && info.data.resolution);
    const dpr = window.devicePixelRatio || 1;
    const viewportLong = Math.max(window.innerWidth, window.innerHeight) * dpr;
    if (tier === 'hd') {
      const size = deviceLong ? Math.min(deviceLong, 1920) : 1920;
      return { video_codec: s.defaultCodec || 'h264', max_size: String(size), max_fps: '60', video_bit_rate: '12000000' };
    }
    let target = Math.round(viewportLong);
    if (deviceLong) target = Math.min(target, deviceLong);
    target = Math.max(720, roundTargetSize(target));
    if (deviceLong) target = Math.min(target, deviceLong);
    const bitrate = target >= 1920 ? '12000000' : target >= 1440 ? '10000000' : target >= 1080 ? '8000000' : '4000000';
    return {
      video_codec: s.defaultCodec || 'h264', max_size: String(target),
      max_fps: target >= 1080 ? '60' : '30', video_bit_rate: bitrate
    };
  }
  async function ensureDeviceInfo(dev) {
    const cached = state.infoCache.get(dev.serial);
    if (cached) return cached.data;
    if (!dev.online || state.infoUnsupported) return null;
    if (state.infoInFlight.has(dev.serial)) {
      try { return await state.infoInFlight.get(dev.serial); } catch (e) { return null; }
    }
    const promise = WS.api('/api/device/ops/info?device_id=' + encodeURIComponent(dev.serial), { timeoutMs: 5000 })
      .then(function (info) { state.infoCache.set(dev.serial, { data: info, at: Date.now() }); return info; })
      .catch(function (e) { if (e && e.notImplemented) state.infoUnsupported = true; return null; })
      .finally(function () { state.infoInFlight.delete(dev.serial); });
    state.infoInFlight.set(dev.serial, promise);
    return promise;
  }
  async function startStream(serial) {
    const dev = state.devices.filter(function (d) { return d.serial === serial; })[0];
    if (!dev) { WS.toast(i18n.t('device_unavailable'), 'error'); return; }
    if (!dev.online) {
      WS.toast(dev.status === 'UNAUTHORIZED' ? i18n.t('device_unauthorized') : i18n.t('device_offline'), 'warning');
      return;
    }
    const cfg = ensureDeviceConfig(dev);
    if (cfg.quality_mode !== 'manual') {
      await ensureDeviceInfo(dev);
      cfg.driver_config = Object.assign({}, cfg.driver_config, computeAutoQuality(dev));
    }
    const finalConfig = {
      device_name: cfg.device_name || dev.name || dev.serial,
      device_type: cfg.device_type || 'android',
      device_id: String(dev.serial),
      device_ip: String(cfg.device_ip || '0'),
      device_port: String(cfg.device_port || '0'), // never a number (audit FE-01)
      av_sync: !!cfg.av_sync,
      use_local_timestamp: !!cfg.use_local_timestamp,
      driver_config: Object.assign({}, cfg.driver_config || {})
    };
    Object.keys(finalConfig.driver_config).forEach(function (key) {
      const value = finalConfig.driver_config[key];
      if (value === undefined || value === null) delete finalConfig.driver_config[key];
      else finalConfig.driver_config[key] = String(value);
    });
    cfg.driver_config = finalConfig.driver_config;
    WS.storeSet('device_configs', localConfigs());
    WS.sessionSet('device_configs_now', finalConfig);
    const id = [finalConfig.device_type, finalConfig.device_id, finalConfig.device_ip, finalConfig.device_port].join('_');
    WS.addLog('info', 'ui', 'starting stream for ' + finalConfig.device_id + ' (' + finalConfig.device_ip + ':' + finalConfig.device_port + ')');
    location.assign(WS.url('screen/' + encodeURIComponent(id)));
  }

  /* -------------------------------------------------------- device cards */
  function deviceMatches(dev) {
    if (state.ignored.has(dev.serial) && !state.showIgnored) return false;
    if (state.filter === 'online' && !dev.online) return false;
    if (state.filter === 'usb' && dev.transport !== 'USB') return false;
    if (state.filter === 'wifi' && dev.transport !== 'WiFi') return false;
    if (state.search) {
      const needle = state.search.toLowerCase();
      const haystack = [dev.name, dev.autoName, dev.model, dev.serial, dev.address, dev.transport].join(' ').toLowerCase();
      if (haystack.indexOf(needle) < 0) return false;
    }
    return true;
  }
  function sortDevices(list) {
    return list.slice().sort(function (a, b) {
      if (state.sort === 'status') {
        const rank = function (d) { return d.online ? 0 : d.status === 'UNAUTHORIZED' ? 1 : 2; };
        if (rank(a) !== rank(b)) return rank(a) - rank(b);
      } else if (state.sort === 'recent') {
        const at = function (d) { const t = Date.parse(d.lastSeen || ''); return isFinite(t) ? t : 0; };
        if (at(a) !== at(b)) return at(b) - at(a);
      } else if (state.sort === 'transport') {
        if (a.transport !== b.transport) return a.transport.localeCompare(b.transport);
      }
      return (a.name || a.serial || '').toLowerCase().localeCompare((b.name || b.serial || '').toLowerCase());
    });
  }
  function visibleDevices() { return sortDevices(state.devices.filter(deviceMatches)); }

  function createCard(dev) {
    const card = document.createElement('article');
    card.className = 'device-card';
    card.tabIndex = 0;
    card.setAttribute('role', 'group');
    card.dataset.serial = dev.serial;
    const head = document.createElement('div');
    head.className = 'device-card__head';
    const dot = document.createElement('span');
    dot.className = 'status-dot';
    const name = document.createElement('div');
    name.className = 'device-card__name grow';
    const badges = document.createElement('div');
    badges.className = 'device-card__badges';
    const avatar = document.createElement('span');
    avatar.className = 'device-card__avatar';
    avatar.innerHTML = WS.icon('phone');
    avatar.appendChild(dot);
    head.appendChild(avatar);
    head.appendChild(name);
    head.appendChild(badges);
    const meta = document.createElement('div');
    meta.className = 'device-card__meta';
    const metaModel = document.createElement('span');
    const metaInfo = document.createElement('span');
    meta.appendChild(metaModel);
    meta.appendChild(metaInfo);
    const serial = document.createElement('div');
    serial.className = 'device-card__serial';
    const foot = document.createElement('div');
    foot.className = 'device-card__foot';
    const streamBtn = document.createElement('button');
    streamBtn.type = 'button';
    streamBtn.className = 'btn btn--sm btn--primary grow';
    streamBtn.innerHTML = WS.icon('play') + '<span></span>';
    const streamLabel = streamBtn.querySelector('span');
    const configBtn = iconButton('settings', 'configure', function () { openConfigDialog(dev.serial); });
    const renameBtn = iconButton('edit', 'rename', function () { openRenameDialog(dev.serial); });
    const powerBtn = iconButton('unplug', 'disconnect', function () {
      const current = state.devices.filter(function (d) { return d.serial === dev.serial; })[0] || dev;
      if (current.online) disconnectDevice(current); else reconnectDevice(current);
    });
    const removeBtn = iconButton('trash', 'remove_device', function () { removeDevice(dev.serial); });
    foot.appendChild(streamBtn);
    foot.appendChild(configBtn);
    foot.appendChild(renameBtn);
    foot.appendChild(powerBtn);
    foot.appendChild(removeBtn);
    card.appendChild(head);
    card.appendChild(meta);
    card.appendChild(serial);
    card.appendChild(foot);
    card.addEventListener('click', function (ev) {
      if (ev.target.closest('button')) return;
      selectDevice(dev.serial);
    });
    card.addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter' || ev.key === ' ') {
        if (ev.target.closest('button')) return;
        ev.preventDefault();
        selectDevice(dev.serial);
      }
    });
    streamBtn.addEventListener('click', function (ev) { ev.stopPropagation(); startStream(dev.serial); });
    const refs = { card, dot, name, badges, metaModel, metaInfo, serial, streamBtn, streamLabel, configBtn, renameBtn, powerBtn, removeBtn,
      avatarUse: avatar.querySelector('use') };
    state.cards.set(dev.serial, { node: card, refs: refs });
    return { node: card, refs: refs };
  }
  function transportLabel(transport) {
    if (transport === 'USB') return i18n.t('device_usb');
    if (transport === 'WiFi') return i18n.t('device_wifi');
    return transport || i18n.t('unknown');
  }
  function updateCard(entry, dev) {
    const refs = entry.refs;
    let dotClass = 'status-dot';
    if (dev.online) dotClass += ' status-dot--online';
    else if (dev.status === 'UNAUTHORIZED') dotClass += ' status-dot--warning';
    else dotClass += ' status-dot--danger';
    if (refs.dot.className !== dotClass) refs.dot.className = dotClass;
    if (refs.avatarUse) {
      const avatarIcon = dev.deviceType === 'linux' ? 'monitor' : 'phone';
      refs.avatarUse.setAttribute('href', 'static/icons.svg#i-' + avatarIcon);
    }
    setText(refs.name, dev.name || dev.serial);
    setText(refs.serial, dev.serial + (dev.address && dev.address !== dev.serial ? ' · ' + dev.address : ''));
    // Avoid repeating the model when it is already used as the card title.
    const model = dev.model || dev.autoName || '';
    setText(refs.metaModel, model && model !== (dev.name || '') ? model : '');
    const info = state.infoCache.get(dev.serial);
    let infoText = '';
    if (info && info.data) {
      const d = info.data;
      const bits = [];
      if (d.resolution) bits.push(d.resolution);
      if (d.android_version) bits.push('Android ' + d.android_version);
      if (typeof d.battery === 'number') bits.push(d.battery + '%');
      infoText = bits.join(' · ');
    }
    setText(refs.metaInfo, infoText);
    WS.clear(refs.badges);
    refs.badges.appendChild(badge(transportLabel(dev.transport)));
    if (dev.streaming) refs.badges.appendChild(badge(i18n.t('device_streaming'), 'badge--accent'));
    if (dev.status === 'UNAUTHORIZED') refs.badges.appendChild(badge(i18n.t('device_unauthorized'), 'badge--warning'));
    else if (!dev.online) refs.badges.appendChild(badge(i18n.t('device_offline'), 'badge--danger'));
    if (state.ignored.has(dev.serial)) refs.badges.appendChild(badge(i18n.t('ignore'), 'badge--info'));
    refs.streamBtn.disabled = !dev.online;
    setText(refs.streamLabel, i18n.t('start_stream'));
    refs.streamBtn.title = dev.online ? i18n.t('start_stream') : i18n.t('device_offline');
    const powerIcon = refs.powerBtn.querySelector('use');
    if (powerIcon) powerIcon.setAttribute('href', dev.online ? 'static/icons.svg#i-unplug' : 'static/icons.svg#i-plug');
    const powerLabel = dev.online ? i18n.t('disconnect') : i18n.t('reconnect');
    refs.powerBtn.title = powerLabel;
    refs.powerBtn.setAttribute('aria-label', powerLabel);
    refs.card.classList.toggle('is-selected', state.selectedSerial === dev.serial);
    refs.card.setAttribute('aria-label', (dev.name || dev.serial) + ', ' + (dev.online ? i18n.t('device_online') : i18n.t('device_offline')));
  }
  function renderDevices() {
    const grid = dom.deviceGrid;
    if (!grid) return;
    if (!state.devicesLoaded && !state.skeletonShown) {
      state.skeletonShown = true;
      setText(dom.deviceCount, '—');
      WS.clear(grid);
      for (let i = 0; i < 6; i++) {
        const sk = document.createElement('div');
        sk.className = 'skeleton';
        sk.style.height = '104px';
        grid.appendChild(sk);
      }
      return;
    }
    if (!state.devicesLoaded) return;
    if (state.skeletonShown) { state.skeletonShown = false; WS.clear(grid); }
    const visible = visibleDevices();
    const total = state.devices.length;
    setText(dom.deviceCount, visible.length === total ? total : visible.length + ' / ' + total);
    const visibleSerials = new Set(visible.map(function (d) { return d.serial; }));
    state.cards.forEach(function (entry, serial) {
      if (!visibleSerials.has(serial)) {
        if (entry.node.parentNode) entry.node.parentNode.removeChild(entry.node);
        state.cards.delete(serial);
      }
    });
    visible.forEach(function (dev) {
      let entry = state.cards.get(dev.serial);
      if (!entry) entry = createCard(dev);
      updateCard(entry, dev);
      grid.appendChild(entry.node);
    });
    renderDeviceState(visible);
    renderIgnoredPanel();
  }
  function renderDeviceState(visible) {
    const container = dom.deviceState;
    if (!container) return;
    WS.clear(container);
    if (!state.devicesLoaded) return;
    if (state.deviceError && !state.devices.length) {
      container.appendChild(infoBar('danger', i18n.t('load_devices_failed'),
        i18n.t('load_devices_failed_desc') + ' (' + errorMessage(state.deviceError) + ')',
        [{ label: i18n.t('retry'), onClick: function () { refreshAll(); } }]));
      return;
    }
    if (state.deviceError && state.devices.length) {
      container.appendChild(infoBar('warning', i18n.t('refresh_failed'), errorMessage(state.deviceError),
        [{ label: i18n.t('retry'), onClick: function () { refreshAll(); } }]));
    }
    if (!visible.length) {
      const box = document.createElement('div');
      box.className = 'state';
      box.innerHTML = WS.icon('devices', 'icon--32');
      if (!state.devices.length) {
        box.appendChild(WS.el('div', { class: 'state__title', text: i18n.t('no_devices') }));
        box.appendChild(WS.el('div', { class: 'state__desc', text: i18n.t('no_devices_desc') }));
        const actions = document.createElement('div');
        actions.className = 'state__actions';
        const rescan = WS.el('button', { class: 'btn btn--primary', attrs: { type: 'button' }, text: i18n.t('rescan_usb') });
        rescan.addEventListener('click', rescanUSB);
        const add = WS.el('button', { class: 'btn', attrs: { type: 'button' }, text: i18n.t('add_wireless') });
        add.addEventListener('click', function () { openAddWirelessDialog(); });
        actions.appendChild(rescan);
        actions.appendChild(add);
        box.appendChild(actions);
      } else {
        box.appendChild(WS.el('div', { class: 'state__title', text: i18n.t('no_devices_filtered') }));
        box.appendChild(WS.el('div', { class: 'state__desc', text: i18n.t('no_devices_filtered_desc') }));
      }
      container.appendChild(box);
    }
  }
  function renderIgnoredPanel() {
    if (!dom.toggleIgnoredBtn) return;
    dom.toggleIgnoredBtn.hidden = state.ignored.size === 0;
    setText(dom.toggleIgnoredLabel, i18n.t('hide_ignored') + ' (' + state.ignored.size + ')');
    dom.toggleIgnoredBtn.setAttribute('aria-pressed', state.showIgnored ? 'true' : 'false');
    if (!dom.ignoredPanel) return;
    dom.ignoredPanel.hidden = !state.showIgnored;
    if (!dom.ignoredList) return;
    WS.clear(dom.ignoredList);
    if (!state.ignored.size) {
      dom.ignoredList.appendChild(WS.el('div', { class: 'field__hint', text: i18n.t('ignored_empty') }));
      return;
    }
    state.ignored.forEach(function (serial) {
      const row = document.createElement('div');
      row.className = 'row';
      row.style.padding = '4px 0';
      const name = WS.el('div', { class: 'grow mono truncate', text: serial });
      const btn = WS.el('button', { class: 'btn btn--sm', attrs: { type: 'button' }, text: i18n.t('unignore') });
      btn.addEventListener('click', function () {
        state.ignored.delete(serial);
        saveIgnored();
        renderDevices();
      });
      row.appendChild(name);
      row.appendChild(btn);
      dom.ignoredList.appendChild(row);
    });
  }
  function saveIgnored() { WS.storeSet('ignored_devices', Array.from(state.ignored)); }
  function toggleIgnore(serial) {
    if (state.ignored.has(serial)) state.ignored.delete(serial); else state.ignored.add(serial);
    saveIgnored();
    renderDevices();
    if (state.selectedSerial) renderDetail();
  }

  /* ------------------------------------------------------- detail panel */
  function selectDevice(serial) {
    state.selectedSerial = serial;
    renderDevices();
    renderDetail();
    openDetailPanel();
  }
  function openDetailPanel() {
    dom.deviceDetail.setAttribute('aria-hidden', 'false');
    dom.appShell.classList.add('show-detail');
    dom.appShell.classList.toggle('has-detail', isDesktop());
    dom.consoleBackdrop.classList.add('show-detail', 'is-open');
  }
  function closeDetail() {
    state.selectedSerial = null;
    dom.deviceDetail.setAttribute('aria-hidden', 'true');
    dom.appShell.classList.remove('show-detail', 'has-detail');
    dom.consoleBackdrop.classList.remove('show-detail', 'is-open');
    state.cards.forEach(function (entry) { entry.refs.card.classList.remove('is-selected'); });
  }
  function kv(parent, label, value) {
    const dt = document.createElement('dt');
    dt.textContent = label;
    const dd = document.createElement('dd');
    dd.textContent = value === undefined || value === null || value === '' ? '—' : String(value);
    parent.appendChild(dt);
    parent.appendChild(dd);
  }
  function renderDetail() {
    const serial = state.selectedSerial;
    if (!serial) return;
    const dev = state.devices.filter(function (d) { return d.serial === serial; })[0];
    if (!dev) return;
    setText(dom.detailName, dev.name || dev.serial);
    setText(dom.detailSerial, dev.serial);
    const body = dom.detailBody;
    WS.clear(body);

    const actions = document.createElement('div');
    actions.className = 'detail-actions';
    const streamBtn = WS.el('button', { class: 'btn btn--primary', attrs: { type: 'button' }, text: i18n.t('start_stream') });
    streamBtn.disabled = !dev.online;
    streamBtn.addEventListener('click', function () { startStream(dev.serial); });
    const cfgBtn = WS.el('button', { class: 'btn', attrs: { type: 'button' }, text: i18n.t('configure') });
    cfgBtn.addEventListener('click', function () { openConfigDialog(dev.serial); });
    const renameBtn = WS.el('button', { class: 'btn', attrs: { type: 'button' }, text: i18n.t('rename') });
    renameBtn.addEventListener('click', function () { openRenameDialog(dev.serial); });
    const ignoreBtn = WS.el('button', { class: 'btn', attrs: { type: 'button' }, text: state.ignored.has(serial) ? i18n.t('unignore') : i18n.t('ignore') });
    ignoreBtn.addEventListener('click', function () { toggleIgnore(serial); });
    actions.appendChild(streamBtn);
    actions.appendChild(cfgBtn);
    actions.appendChild(renameBtn);
    actions.appendChild(ignoreBtn);
    body.appendChild(actions);

    const badges = document.createElement('div');
    badges.className = 'row row--wrap';
    badges.appendChild(badge(transportLabel(dev.transport)));
    badges.appendChild(badge(dev.online ? i18n.t('device_online') : i18n.t('device_offline'), dev.online ? 'badge--success' : 'badge--danger'));
    if (dev.streaming) badges.appendChild(badge(i18n.t('device_streaming'), 'badge--accent'));
    if (dev.status === 'UNAUTHORIZED') badges.appendChild(badge(i18n.t('device_unauthorized'), 'badge--warning'));
    body.appendChild(badges);

    const section1 = document.createElement('div');
    section1.appendChild(WS.el('div', { class: 'detail-section__title', text: i18n.t('device_info') }));
    const dl = document.createElement('dl');
    dl.className = 'kv';
    kv(dl, i18n.t('model'), dev.model || dev.autoName);
    kv(dl, i18n.t('serial'), dev.serial);
    kv(dl, i18n.t('address'), dev.address);
    kv(dl, i18n.t('last_seen'), dev.lastSeen ? WS.fmt.time(dev.lastSeen) : '');
    const info = state.infoCache.get(dev.serial);
    if (info && info.data) {
      const d = info.data;
      if (d.android_version) kv(dl, i18n.t('android_version'), d.android_version + (d.sdk ? ' (SDK ' + d.sdk + ')' : ''));
      if (d.resolution) kv(dl, i18n.t('resolution'), d.resolution);
      if (typeof d.battery === 'number') kv(dl, i18n.t('battery'), d.battery + '%' + (d.charging ? ' (' + i18n.t('charging') + ')' : ''));
      if (Array.isArray(d.encoders)) kv(dl, i18n.t('encoder_count'), d.encoders.length);
    }
    section1.appendChild(dl);
    if (state.infoUnsupported) section1.appendChild(WS.el('div', { class: 'field__hint', text: i18n.t('device_info_unavailable') }));
    body.appendChild(section1);

    const cfg = ensureDeviceConfig(dev);
    const section2 = document.createElement('div');
    section2.appendChild(WS.el('div', { class: 'detail-section__title', text: i18n.t('configuration') }));
    const dl2 = document.createElement('dl');
    dl2.className = 'kv';
    const driver = cfg.driver_config || {};
    kv(dl2, i18n.t('quality'), cfg.quality_mode === 'manual' ? i18n.t('manual') : i18n.t('quality_auto'));
    kv(dl2, i18n.t('video_codec'), driver.video_codec || 'h264');
    kv(dl2, i18n.t('video_encoder'), driver.video_encoder || i18n.t('auto'));
    kv(dl2, i18n.t('video_bit_rate'), driver.video_bit_rate || i18n.t('auto'));
    kv(dl2, i18n.t('max_fps'), driver.max_fps || i18n.t('auto'));
    kv(dl2, i18n.t('max_size'), driver.max_size || i18n.t('auto'));
    kv(dl2, i18n.t('audio'), String(driver.audio) === 'false' ? i18n.t('disable') : i18n.t('enable'));
    section2.appendChild(dl2);
    body.appendChild(section2);

    if (dev.source === 'adb') {
      const section3 = document.createElement('div');
      section3.appendChild(WS.el('div', { class: 'detail-section__title', text: i18n.t('connection') }));
      const row = document.createElement('div');
      row.className = 'row row--wrap';
      if (dev.online) {
        const disconnect = WS.el('button', { class: 'btn btn--sm', attrs: { type: 'button' }, text: i18n.t('disconnect') });
        disconnect.addEventListener('click', function () { disconnectDevice(dev); });
        row.appendChild(disconnect);
      } else {
        const reconnect = WS.el('button', { class: 'btn btn--sm', attrs: { type: 'button' }, text: i18n.t('reconnect') });
        reconnect.addEventListener('click', function () { reconnectDevice(dev); });
        row.appendChild(reconnect);
      }
      const remove = WS.el('button', { class: 'btn btn--sm btn--danger', attrs: { type: 'button' }, text: i18n.t('remove_device') });
      remove.addEventListener('click', function () { removeDevice(dev.serial); });
      row.appendChild(remove);
      section3.appendChild(row);
      body.appendChild(section3);
    }

    const related = state.events.filter(function (ev) {
      if (!ev || !ev.message) return false;
      return ev.message.indexOf(dev.serial) >= 0 || (dev.name && ev.message.indexOf(dev.name) >= 0);
    }).slice(0, 8);
    if (related.length) {
      const section4 = document.createElement('div');
      section4.appendChild(WS.el('div', { class: 'detail-section__title', text: i18n.t('device_events') }));
      const list = document.createElement('ul');
      list.style.cssText = 'list-style:none;display:flex;flex-direction:column;gap:4px;font-size:11.5px;line-height:1.45';
      related.forEach(function (ev) {
        const li = document.createElement('li');
        li.appendChild(WS.el('span', { class: 'muted', text: WS.fmt.time(ev.time, { short: true }) + '  ' }));
        li.appendChild(WS.el('span', { text: ev.message }));
        list.appendChild(li);
      });
      section4.appendChild(list);
      body.appendChild(section4);
    }
  }

  /* ------------------------------------------------------------- device ops */
  async function requestDeviceInfo(dev) {
    if (!dev.online || state.infoUnsupported) return;
    if (state.infoInFlight.has(dev.serial)) return;
    const cached = state.infoCache.get(dev.serial);
    if (cached && Date.now() - cached.at < 5 * 60 * 1000) return;
    try {
      await ensureDeviceInfo(dev);
      const entry = state.cards.get(dev.serial);
      if (entry) {
        const current = state.devices.filter(function (d) { return d.serial === dev.serial; })[0] || dev;
        updateCard(entry, current);
      }
      if (state.selectedSerial === dev.serial) renderDetail();
    } catch (e) {
      WS.addLog('warning', 'device', 'info ' + dev.serial + ': ' + errorMessage(e));
    }
  }
  async function adbPost(path, body, successKey) {
    try {
      await WS.api(path, { method: 'POST', body: body, timeoutMs: 20000 });
      WS.toast(i18n.t(successKey), 'success');
      await fetchDevices();
      return true;
    } catch (e) {
      toastError('request_failed', e);
      return false;
    }
  }
  function deviceBySerial(serial) {
    return state.devices.filter(function (d) { return d.serial === serial; })[0] || null;
  }
  function openRenameDialog(serial) {
    const dev = deviceBySerial(serial);
    if (!dev) return;
    WS.prompt({
      title: i18n.t('rename'), sub: i18n.t('rename_hint'), label: i18n.t('rename_device'),
      value: dev.name && dev.name !== dev.autoName ? dev.name : '', maxlength: 64,
      hint: i18n.t('rename_empty_to_auto'), confirmLabel: i18n.t('save')
    }).then(function (name) {
      if (name === null) return;
      adbPost('/api/adb/device/name', { serial: serial, name: name }, 'device_renamed').then(function (ok) {
        if (ok) {
          const configs = localConfigs();
          if (configs[serial]) { configs[serial].device_name = name || ''; WS.storeSet('device_configs', configs); }
        }
      });
    });
  }
  function openRemoveDialog(serial) {
    const dev = deviceBySerial(serial);
    WS.confirm({
      title: i18n.t('remove_device'),
      message: i18n.t('confirm_remove_device', { name: dev ? (dev.name || serial) : serial }),
      confirmLabel: i18n.t('remove'), danger: true
    }).then(function (ok) {
      if (!ok) return;
      WS.api('/api/adb/device/remove', { method: 'POST', body: { serial: serial } })
        .then(function () { WS.toast(i18n.t('device_removed'), 'success'); closeDetail(); fetchDevices(); })
        .catch(function (e) { toastError('request_failed', e); });
    });
  }
  function removeDevice(serial) { openRemoveDialog(serial); }
  function disconnectDevice(dev) { adbPost('/api/adb/device/disconnect', { serial: dev.serial }, 'device_disconnected'); }
  function reconnectDevice(dev) { adbPost('/api/adb/device/reconnect', { serial: dev.serial }, 'reconnecting'); }
  async function rescanUSB() {
    WS.setBusy(dom.rescanBtn, true);
    try {
      await WS.api('/api/adb/usb/rescan', { method: 'POST', timeoutMs: 30000 });
      WS.toast(i18n.t('rescan_done'), 'success');
      await fetchDevices();
    } catch (e) { toastError('request_failed', e); }
    finally { WS.setBusy(dom.rescanBtn, false); }
  }

  /* ---------------------------------------------------------- pair / add */
  function validateIP(value) { return !!value && /^[a-zA-Z0-9.-]+$/.test(value); }
  function addressDialog(opts) {
    const body = document.createElement('div');
    body.className = 'stack';
    const ipField = document.createElement('div');
    ipField.className = 'field';
    ipField.appendChild(WS.el('label', { attrs: { for: 'dlg-ip' }, text: i18n.t('ip_address') }));
    const ipInput = WS.el('input', { class: 'input', attrs: { id: 'dlg-ip', type: 'text', inputmode: 'decimal', placeholder: '192.168.1.100', autocomplete: 'off' } });
    ipInput.value = opts.ip || '';
    ipField.appendChild(ipInput);
    body.appendChild(ipField);
    const portField = document.createElement('div');
    portField.className = 'field';
    portField.appendChild(WS.el('label', { attrs: { for: 'dlg-port' }, text: opts.needCode ? i18n.t('port_wireless') : i18n.t('port_default') }));
    let portInput = null;
    let codeInput = null;
    if (opts.needCode) {
      portInput = WS.el('input', { class: 'input', attrs: { id: 'dlg-port', type: 'text', inputmode: 'numeric', placeholder: opts.port || '38123' } });
      portInput.value = opts.port || '';
      portField.appendChild(portInput);
      body.appendChild(portField);
      const codeField = document.createElement('div');
      codeField.className = 'field';
      codeField.appendChild(WS.el('label', { attrs: { for: 'dlg-code' }, text: i18n.t('pair_code') }));
      codeInput = WS.el('input', { class: 'input', attrs: { id: 'dlg-code', type: 'text', inputmode: 'numeric', maxlength: '6', placeholder: '123456', autocomplete: 'one-time-code' } });
      codeField.appendChild(codeInput);
      body.appendChild(codeField);
    } else {
      portInput = WS.el('input', { class: 'input', attrs: { id: 'dlg-port', type: 'text', inputmode: 'numeric', placeholder: '5555' } });
      portInput.value = opts.port || '5555';
      portField.appendChild(portInput);
      body.appendChild(portField);
      body.appendChild(WS.el('div', { class: 'field__hint', text: i18n.t('port_hint') }));
    }
    const error = WS.el('div', { class: 'field__error hidden' });
    body.appendChild(error);
    const handle = WS.dialog({
      title: opts.title, sub: opts.sub, body: body,
      actions: [
        { label: i18n.t('cancel') },
        {
          label: opts.confirmLabel || i18n.t('confirm'), primary: true,
          onClick: function () {
            const ip = ipInput.value.trim();
            const port = portInput.value.trim();
            error.classList.add('hidden');
            if (!validateIP(ip)) { error.textContent = i18n.t('ip_address') + '?'; error.classList.remove('hidden'); ipInput.focus(); return false; }
            if (!/^\d+$/.test(port) || Number(port) < 1 || Number(port) > 65535) {
              error.textContent = i18n.t('port_default') + '?'; error.classList.remove('hidden'); portInput.focus(); return false;
            }
            if (opts.needCode) {
              const code = codeInput.value.trim();
              if (!/^\d{6}$/.test(code)) { error.textContent = i18n.t('pair_code') + '?'; error.classList.remove('hidden'); codeInput.focus(); return false; }
              WS.api('/api/device/pair', { method: 'POST', body: { device_type: 'android', ip: ip, port: port, code: code }, timeoutMs: 30000 })
                .then(function () {
                  WS.toast(i18n.t('pair_success'), 'success');
                  WS.closeDialog(handle.dialog);
                  setTimeout(function () { openAddWirelessDialog({ ip: ip }); }, 300);
                })
                .catch(function (e) { error.textContent = errorMessage(e); error.classList.remove('hidden'); });
              return false;
            }
            WS.api('/api/adb/device/wifi', { method: 'POST', body: { address: ip + ':' + port }, timeoutMs: 30000 })
              .then(function () {
                WS.toast(i18n.t('wireless_added'), 'success');
                WS.closeDialog(handle.dialog);
                fetchDevices();
              })
              .catch(function (e) { error.textContent = errorMessage(e); error.classList.remove('hidden'); });
            return false;
          }
        }
      ]
    });
    setTimeout(function () { ipInput.focus(); }, 50);
  }
  function openAddWirelessDialog(prefill) {
    addressDialog({
      title: i18n.t('add_wireless'), sub: i18n.t('port_hint'), confirmLabel: i18n.t('connect'),
      ip: prefill && prefill.ip ? prefill.ip : '', port: (prefill && prefill.port) || '5555'
    });
  }
  function openPairDialog() {
    addressDialog({ title: i18n.t('wireless_pair_title'), sub: i18n.t('pair_hint'), confirmLabel: i18n.t('pair'), needCode: true });
  }

  /* ---------------------------------------------------- config dialog */
  function normalizeSchema(schema) {
    if (Array.isArray(schema)) return schema.filter(Boolean);
    if (schema && typeof schema === 'object') {
      return Object.keys(schema).map(function (key) { return Object.assign({ name: key }, schema[key]); });
    }
    return [];
  }
  function schemaURL(dev) {
    let type = dev.deviceType || 'android';
    if (type === 'xvfb') type = 'linux';
    return '/api/device/configDescription?device_type=' + encodeURIComponent(type) +
      '&device_id=' + encodeURIComponent(dev.serial);
  }
  // Presets for the numeric/text config fields. Each preset is offered through a
  // combo box: click ▾ to expand, or keep typing a custom value.
  function deviceResolution(serial) {
    const dev = (state.devices || []).filter(function (d) { return d && d.serial === serial; })[0];
    let res = (dev && dev.resolution) || '';
    // The device list from ADB has no resolution; the ops/info call does.
    const cached = state.infoCache && state.infoCache.get ? state.infoCache.get(serial) : null;
    if (cached && cached.data && cached.data.resolution) res = cached.data.resolution;
    const m = String(res || '').match(/(\d+)\s*[x×]\s*(\d+)/);
    return m ? { w: Number(m[1]), h: Number(m[2]) } : null;
  }

  function paramPresets(param, serial) {
    function simple(list) {
      return list.map(function (v) { return { value: v, label: v }; });
    }
    switch (param.name) {
      case 'video_bit_rate': return simple(['1M', '2M', '4M', '8M', '12M', '16M', '24M']);
      case 'max_fps': return simple(['15', '30', '45', '60', '90', '120']);
      case 'new_display_dpi': return simple(['120', '160', '240', '320', '420', '480']);
      case 'video_codec_options': return simple(['profile=1', 'profile=4', 'profile=8', 'level=102', 'max-bframes=0']);
      case 'resolution':
        return ['540x960', '720x1280', '1080x1920', '1080x2400', '1440x3200'].map(function (v) {
          return { value: v, label: v.replace('x', '×') };
        });
      case 'max_size': {
        // "最大尺寸" caps the longest edge. Show the presets as the resulting
        // 宽×高 for the selected device so the row reads like a resolution,
        // while the value itself stays the scrcpy max_size number.
        const r = deviceResolution(serial);
        if (!r) {
          return [{ value: '0', label: i18n.t('original_unlimited') }]
            .concat(['720', '1024', '1280', '1440', '1920', '2560'].map(function (v) {
              return { value: v, label: v + 'px' };
            }));
        }
        const long = Math.max(r.w, r.h);
        const short = Math.min(r.w, r.h);
        const out = [{ value: '0', label: i18n.t('original_unlimited') }];
        [0.8, 2 / 3, 0.5, 1 / 3].forEach(function (ratio) {
          const L = Math.round(long * ratio);
          const S = Math.round(short * ratio);
          const pair = (r.w <= r.h ? S + '×' + L : L + '×' + S);
          out.push({ value: String(L), label: pair });
        });
        return out;
      }
      default: return null;
    }
  }

  const CFG_OPTION_LABELS = {
    capture_mode: { standard: 'capture_standard', root: 'capture_root', auto: 'capture_auto' },
    video_codec: { h264: null, h265: null }
  };

  function cfgDescription(param) {
    const key = param.name + '_desc';
    const translated = i18n.t(key);
    return translated === key ? (param.description || '') : translated;
  }

  function makeField(param, currentValue, serial) {
    const field = document.createElement('div');
    field.className = 'field';
    if (param.type !== 'boolean') {
      const label = document.createElement('label');
      label.textContent = i18n.t(param.name) + (param.required ? ' *' : '');
      const labelDesc = cfgDescription(param);
      if (labelDesc) label.title = labelDesc;
      field.appendChild(label);
    }
    let input;
    if (param.type === 'boolean') {
      const row = document.createElement('div');
      row.className = 'row';
      const sw = document.createElement('input');
      sw.type = 'checkbox';
      sw.className = 'switch';
      sw.id = 'cfg-' + param.name;
      sw.checked = currentValue === true || currentValue === 'true' || (currentValue === undefined && param.default === true);
      const text = WS.el('span', { text: i18n.t(param.name) });
      text.style.fontSize = '12px';
      row.appendChild(sw);
      row.appendChild(text);
      field.appendChild(row);
      input = sw;
    } else if (Array.isArray(param.options) && param.options.length) {
      input = document.createElement('select');
      input.className = 'select';
      input.id = 'cfg-' + param.name;
      const auto = document.createElement('option');
      auto.value = '';
      auto.textContent = i18n.t('use_default');
      input.appendChild(auto);
      const labelMap = CFG_OPTION_LABELS[param.name] || null;
      param.options.forEach(function (opt) {
        const o = document.createElement('option');
        o.value = String(opt);
        const key = labelMap ? labelMap[String(opt)] : null;
        o.textContent = key ? i18n.t(key) : String(opt);
        input.appendChild(o);
      });
      input.value = currentValue === undefined || currentValue === null
        ? (param.default === undefined || param.default === null ? '' : String(param.default))
        : String(currentValue);
      field.appendChild(input);
    } else {
      input = document.createElement('input');
      input.className = 'input';
      input.id = 'cfg-' + param.name;
      input.type = param.type === 'integer' ? 'number' : 'text';
      if (param.type === 'integer') input.inputMode = 'numeric';
      const value = currentValue === undefined || currentValue === null ? param.default : currentValue;
      input.value = value === undefined || value === null ? '' : String(value);
      if (param.default !== undefined && param.default !== null) input.placeholder = String(param.default);
      const presets = paramPresets(param, serial);
      if (presets && presets.length) {
        field.appendChild(WS.combo(input, presets));
      } else {
        field.appendChild(input);
      }
    }
    const descText = cfgDescription(param);
    if (descText) {
      const hint = document.createElement('div');
      hint.className = 'field__hint';
      const presets = paramPresets(param, serial);
      hint.textContent = presets && presets.length ? descText + ' · ' + i18n.t('preset_hint') : descText;
      field.appendChild(hint);
    }
    return field;
  }
  function openConfigDialog(serial) {
    const dev = deviceBySerial(serial);
    if (!dev) return;
    const cfg = ensureDeviceConfig(dev);
    const body = document.createElement('div');
    body.className = 'stack';
    const loading = document.createElement('div');
    loading.className = 'row';
    loading.style.padding = '18px 0';
    loading.innerHTML = '<div class="spinner"></div><span class="text-2"></span>';
    loading.querySelector('span').textContent = i18n.t('config_loading');
    body.appendChild(loading);
    let schemaLoaded = false;
    let dynamicParams = [];
    let universalParams = [];
    let dynamicSchema = [];
    let universalSchema = [];
    let inputs = {};
    const handle = WS.dialog({
      title: i18n.t('configure_device'),
      sub: (cfg.device_name || dev.serial) + ' · ' + i18n.t('configure_subtitle'),
      body: body, wide: true,
      actions: [
        { label: i18n.t('cancel') },
        {
          label: i18n.t('save_settings'), primary: true,
          onClick: function () {
            if (!schemaLoaded) return false;
            if (!save()) return false;
            WS.closeDialog(handle.dialog);
            return false;
          }
        }
      ]
    });
    const saveBtn = handle.foot.lastChild;

    async function loadSchema() {
      schemaLoaded = false;
      if (saveBtn) saveBtn.setAttribute('disabled', 'disabled');
      WS.clear(body);
      body.appendChild(loading);
      loading.classList.remove('hidden');
      try {
        const results = await Promise.allSettled([
          WS.api(schemaURL(dev), { timeoutMs: 15000 }),
          WS.api('/api/device/configDescription?device_type=universal', { timeoutMs: 15000 })
        ]);
        if (results[0].status === 'rejected') throw results[0].reason;
        dynamicSchema = normalizeSchema(results[0].value);
        if (results[1].status === 'fulfilled') universalSchema = normalizeSchema(results[1].value);
        // Resolution is only known from ops/info; fetch it before rendering so
        // the "最大尺寸" presets show real 宽×高 values.
        await ensureDeviceInfo(dev).catch(function () { return null; });
        renderForm();
        schemaLoaded = true;
        if (saveBtn) saveBtn.removeAttribute('disabled');
      } catch (e) {
        WS.clear(body);
        body.appendChild(infoBar('danger', i18n.t('config_load_failed'), errorMessage(e), [
          { label: i18n.t('retry'), onClick: function () { loadSchema(); } }
        ]));
        if (saveBtn) saveBtn.setAttribute('disabled', 'disabled');
      }
    }
    function renderForm() {
      WS.clear(body);
      dynamicParams = [];
      universalParams = [];
      inputs = {};
      const driverSection = document.createElement('section');
      driverSection.className = 'settings-section';
      driverSection.appendChild(WS.el('div', { class: 'settings-section__title', text: i18n.t('video_section') + ' · ' + i18n.t('audio_section') }));
      const driverGrid = document.createElement('div');
      driverGrid.style.cssText = 'display:grid;grid-template-columns:repeat(auto-fit,minmax(200px,1fr));gap:10px';
      dynamicSchema.forEach(function (param) {
        if (!param || !param.name) return;
        const current = cfg.driver_config ? cfg.driver_config[param.name] : undefined;
        const field = makeField(param, current, serial);
        inputs['driver:' + param.name] = field.querySelector('input, select');
        dynamicParams.push(param);
        driverGrid.appendChild(field);
      });
      if (!dynamicSchema.length) driverGrid.appendChild(WS.el('div', { class: 'field__hint', text: i18n.t('not_available') }));
      driverSection.appendChild(driverGrid);
      body.appendChild(driverSection);
      if (universalSchema.length) {
        const uniSection = document.createElement('section');
        uniSection.className = 'settings-section';
        uniSection.appendChild(WS.el('div', { class: 'settings-section__title', text: i18n.t('advanced_section') }));
        const uniGrid = document.createElement('div');
        uniGrid.style.cssText = 'display:grid;grid-template-columns:repeat(auto-fit,minmax(200px,1fr));gap:10px';
        universalSchema.forEach(function (param) {
          if (!param || !param.name) return;
          if (param.name === 'websocket_instead_of_webrtc') return;
          const field = makeField(param, cfg[param.name], serial);
          inputs['uni:' + param.name] = field.querySelector('input, select');
          universalParams.push(param);
          uniGrid.appendChild(field);
        });
        uniSection.appendChild(uniGrid);
        body.appendChild(uniSection);
      }
      const footer = document.createElement('div');
      footer.className = 'row';
      const resetBtn = WS.el('button', { class: 'btn btn--sm', attrs: { type: 'button' }, text: i18n.t('reset_defaults') });
      resetBtn.addEventListener('click', function () {
        if (!schemaLoaded) return;
        dynamicParams.concat(universalParams).forEach(function (param) {
          const prefix = dynamicParams.indexOf(param) >= 0 ? 'driver:' : 'uni:';
          const input = inputs[prefix + param.name];
          if (!input) return;
          if (param.type === 'boolean') input.checked = param.default === true;
          else input.value = param.default === undefined || param.default === null ? '' : String(param.default);
        });
      });
      footer.appendChild(resetBtn);
      body.appendChild(footer);
    }
    function fieldValue(param, prefix) {
      const input = inputs[prefix + ':' + param.name];
      if (!input) return undefined;
      if (param.type === 'boolean') return input.checked ? 'true' : 'false';
      return String(input.value || '').trim();
    }
    function setFieldError(key, message) {
      const input = inputs[key];
      if (!input) return;
      input.style.borderColor = 'var(--danger)';
      input.focus();
      const hint = document.createElement('div');
      hint.className = 'field__error';
      hint.textContent = message;
      input.parentNode.appendChild(hint);
    }
    function save() {
      body.querySelectorAll('.field__error').forEach(function (el) { el.remove(); });
      body.querySelectorAll('.input, .select').forEach(function (el) { el.style.borderColor = ''; });
      const driver = Object.assign({}, cfg.driver_config || {});
      let valid = true;
      dynamicParams.forEach(function (param) {
        const value = fieldValue(param, 'driver');
        if (param.type === 'boolean') { driver[param.name] = value; return; }
        if (value) driver[param.name] = value; else delete driver[param.name];
        if (param.name === 'video_bit_rate' && value && !/^\d+(\.\d+)?[MmKk]?$/.test(value)) {
          setFieldError('driver:' + param.name, i18n.t('bitrate_invalid')); valid = false;
        }
        if (param.name === 'max_fps' && value && (!/^\d+$/.test(value) || Number(value) < 1 || Number(value) > 240)) {
          setFieldError('driver:' + param.name, i18n.t('fps_invalid')); valid = false;
        }
        if (param.name === 'max_size' && value && (!/^\d+$/.test(value) || Number(value) > 8192)) {
          setFieldError('driver:' + param.name, i18n.t('max_size_invalid')); valid = false;
        }
      });
      if (!valid) return false;
      driver.control = driver.control === undefined ? 'true' : driver.control;
      driver.audio = driver.audio === undefined ? 'true' : driver.audio;
      cfg.driver_config = driver;
      cfg.quality_mode = 'manual';
      universalParams.forEach(function (param) {
        const value = fieldValue(param, 'uni');
        if (param.type === 'boolean') cfg[param.name] = value === 'true';
        else if (value) cfg[param.name] = value;
        else delete cfg[param.name];
      });
      const configs = localConfigs();
      configs[serial] = cfg;
      WS.storeSet('device_configs', configs);
      WS.toast(i18n.t('config_saved'), 'success');
      if (state.selectedSerial === serial) renderDetail();
      return true;
    }
    loadSchema();
  }

  /* ----------------------------------------------------------- polling */
  function settingsRefreshMs() {
    const base = Number(WS.settings.get().refreshInterval) || 5000;
    return document.visibilityState === 'hidden' ? Math.max(10000, base * 3) : Math.max(2000, base);
  }
  async function refreshAll() {
    await Promise.allSettled([fetchStatus(), fetchDevices(), fetchEvents()]);
  }
  function scheduleDevicePoll() {
    stopDevicePoll();
    if (state.route !== 'devices') return;
    state.devicePollTimer = setTimeout(async function () {
      if (state.route !== 'devices') return;
      await Promise.allSettled([fetchStatus(true), fetchDevices(), fetchEvents()]);
      scheduleDevicePoll();
    }, settingsRefreshMs());
  }
  function stopDevicePoll() {
    if (state.devicePollTimer) { clearTimeout(state.devicePollTimer); state.devicePollTimer = null; }
  }
  function startStatusPoll() {
    async function tick() {
      await fetchStatus(true);
      state.statusPollTimer = setTimeout(tick, document.visibilityState === 'hidden' ? 30000 : 12000);
    }
    tick();
  }

  /* ---------------------------------------------------------- routing */
  function routeMeta(route) {
    if (route === 'diagnostics') return { title: 'diag_title', sub: 'diag_sub' };
    if (route === 'settings') return { title: 'settings_title', sub: 'settings_sub' };
    return { title: 'devices_title', sub: 'devices_sub' };
  }
  function viewIdFor(route) {
    return route === 'diagnostics' ? 'view-diagnostics' : route === 'settings' ? 'view-settings' : 'view-devices';
  }
  function applyRoute() {
    const route = routeName();
    state.route = route;
    ['devices', 'diagnostics', 'settings'].forEach(function (name) {
      const view = $(viewIdFor(name));
      if (view) view.hidden = name !== route;
    });
    document.querySelectorAll('#navRail .nav-item').forEach(function (a) {
      if (a.dataset.route === route) a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
    });
    const meta = routeMeta(route);
    setText(dom.cmdTitle, i18n.t(meta.title));
    setText(dom.cmdSub, i18n.t(meta.sub));
    document.title = i18n.t(meta.title) + ' · WebScreen';
    dom.cmdRefresh.hidden = route === 'settings';
    stopDevicePoll();
    if (state.activeModule && state.activeModule.unmount) {
      try { state.activeModule.unmount(); } catch (e) { WS.addLog('warning', 'ui', errorMessage(e)); }
    }
    state.activeModule = null;
    if (route === 'devices') {
      fetchDevices();
      fetchEvents();
      fetchStatus(true);
      scheduleDevicePoll();
      if (state.selectedSerial) renderDetail();
    } else if (route === 'diagnostics') {
      closeDetail();
      if (window.WSDiagnostics) {
        state.activeModule = window.WSDiagnostics;
        window.WSDiagnostics.mount(dom.diagRoot);
      }
    } else if (route === 'settings') {
      closeDetail();
      if (window.WSSettings) {
        state.activeModule = window.WSSettings;
        window.WSSettings.mount(dom.settingsRoot);
      }
    }
  }

  /* ------------------------------------------------------- shell actions */
  function updateThemeButton() {
    const mode = WS.theme.current();
    const iconName = mode === 'dark' ? 'moon' : mode === 'light' ? 'sun' : 'theme-auto';
    if (dom.themeBtn) {
      dom.themeBtn.innerHTML = WS.icon(iconName);
      const label = i18n.t('theme') + ': ' + i18n.t('theme_' + mode);
      dom.themeBtn.setAttribute('title', label);
      dom.themeBtn.setAttribute('aria-label', label);
    }
  }
  function cycleTheme() {
    const order = ['system', 'light', 'dark'];
    const current = WS.theme.current();
    WS.theme.set(order[(order.indexOf(current) + 1) % order.length]);
    updateThemeButton();
  }
  async function checkAuth() {
    try {
      const info = await WS.api('/api/auth/info', { timeoutMs: 6000, allow401: true });
      setAuthEnabled(!!(info && info.enabled));
    } catch (e) { /* public endpoint; ignore */ }
  }
  function logout() {
    WS.api('/api/auth/logout', { method: 'POST', allow401: true })
      .catch(function () { /* best effort */ })
      .finally(function () { location.replace(WS.url('unlock')); });
  }
  function bindShell() {
    dom.cmdRefresh.addEventListener('click', function () {
      if (state.route === 'diagnostics' && window.WSDiagnostics) window.WSDiagnostics.refresh();
      else if (state.route === 'settings' && window.WSSettings) window.WSSettings.refresh();
      else refreshAll();
    });
    dom.themeBtn.addEventListener('click', cycleTheme);
    dom.langSelect.value = i18n.lang;
    dom.langSelect.addEventListener('change', function () { i18n.setLang(dom.langSelect.value); });
    dom.logoutBtn.addEventListener('click', function () {
      WS.confirm({ title: i18n.t('logout'), message: i18n.t('logout_desc'), confirmLabel: i18n.t('logout') })
        .then(function (ok) { if (ok) logout(); });
    });
    window.addEventListener('hashchange', applyRoute);
    window.addEventListener('resize', WS.debounce(function () {
      dom.appShell.classList.toggle('has-detail', !!state.selectedSerial && isDesktop());
    }, 120));
    window.addEventListener('ws:langchange', function () {
      dom.langSelect.value = i18n.lang;
      applyRoute();
      updateThemeButton();
    });
    window.addEventListener('ws:themechange', updateThemeButton);
    window.addEventListener('ws:authchange', function (ev) {
      if (ev && ev.detail) setAuthEnabled(!!ev.detail.enabled);
    });
    document.addEventListener('visibilitychange', function () {
      if (state.route === 'devices') {
        stopDevicePoll();
        if (document.visibilityState === 'visible') {
          fetchStatus(true);
          fetchDevices();
          fetchEvents();
        }
        scheduleDevicePoll();
      }
    });
    dom.deviceSearch.addEventListener('input', WS.debounce(function () {
      state.search = dom.deviceSearch.value.trim();
      renderDevices();
    }, 160));
    dom.filterChips.querySelectorAll('[data-filter]').forEach(function (chip) {
      chip.addEventListener('click', function () {
        state.filter = chip.dataset.filter;
        dom.filterChips.querySelectorAll('[data-filter]').forEach(function (c) {
          c.setAttribute('aria-pressed', c === chip ? 'true' : 'false');
        });
        renderDevices();
      });
    });
    dom.sortSelect.addEventListener('change', function () {
      state.sort = dom.sortSelect.value;
      renderDevices();
    });
    dom.toggleIgnoredBtn.addEventListener('click', function () {
      state.showIgnored = !state.showIgnored;
      renderDevices();
    });
    dom.detailClose.addEventListener('click', closeDetail);
    dom.consoleBackdrop.addEventListener('click', closeDetail);
    dom.rescanBtn.addEventListener('click', rescanUSB);
    dom.pairBtn.addEventListener('click', openPairDialog);
    dom.addWirelessBtn.addEventListener('click', function () { openAddWirelessDialog(); });
    dom.eventsCopyBtn.addEventListener('click', async function () {
      const text = state.events.map(function (ev) {
        return (ev.time || '') + ' [' + (ev.level || 'info') + '] ' + (ev.message || '');
      }).join('\n');
      const ok = await WS.copyText(text);
      WS.toast(ok ? i18n.t('copied') : i18n.t('copy_failed'), ok ? 'success' : 'error');
    });
  }

  function boot() {
    cacheDom();
    state.ignored = new Set((WS.storeGet('ignored_devices', []) || []).filter(Boolean));
    bindShell();
    updateThemeButton();
    checkAuth();
    startStatusPoll();
    applyRoute();
    WS.addLog('info', 'ui', 'console ready');
  }

  window.WSConsole = {
    refresh: refreshAll, startStream: startStream, selectDevice: selectDevice,
    getDevices: function () { return state.devices.slice(); },
    showDeviceDetail: selectDevice, route: function () { return state.route; }
  };

  document.addEventListener('DOMContentLoaded', boot);
})();
