/* ==========================================================================
   WebScreen screen.js — remote workbench (/screen/:id).
   Responsibilities:
   - URL is the single source of truth for the device identity; streaming
     parameters are recovered from sessionStorage (console hand-off) or the
     per-device localStorage configuration (new tab / reload — audit FE-33);
   - owns the StreamSession lifecycle, control-governance UI, quality drawer,
     screenshots, clipboard, zoom, fullscreen and toolbar auto-hide;
   - all untrusted text (device name, serial, server messages) is inserted with
     textContent, never innerHTML concatenation (audit FE-02).
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const WS = window.WS;
  const MAX_RECONNECT = 8;
  const CONTROL_POLL_VISIBLE_MS = 15000;
  const CONTROL_POLL_HIDDEN_MS = 30000;
  const HEARTBEAT_MS = 15000;

  const state = {
    parsed: null,
    config: null,
    settings: WS.settings.get(),
    modulesReady: false,
    deviceName: '',
    deviceInfo: null,
    lastSessionState: { state: 'connecting' },
    lastStats: null,
    statsPosted: 'pending',
    caps: null,
    mediaMeta: null,
    control: null,
    controlSupported: true,
    videoLive: false,
    controlFetches: 0,
    controlTimer: null,
    heartbeatTimer: null,
    wasController: false,
    zoom: 1,
    autoHideTimer: null,
    fullscreen: false,
    configSchemaLoaded: false
  };

  let session = null;

  /* --------------------------------------------------------------- refs */
  function $(id) { return document.getElementById(id); }
  const dom = {};

  function cacheDom() {
    [
      'wb', 'wbFab', 'wbFabMenu', 'wbFabContent', 'wbFabClose', 'deviceName', 'deviceSub', 'connChip', 'connDot', 'connText',
      'latencyChip', 'latencyText', 'qualityChip', 'qualityText', 'controlChip',
      'controlChipText', 'btnRetry', 'stage', 'stageViewport',
      'remoteVideo', 'remoteAudio', 'stagePlaceholder', 'placeholderSpinner', 'placeholderTitle',
      'placeholderDesc', 'placeholderRetry', 'connOverlay', 'overlaySpinner', 'overlayTitle',
      'overlayDesc', 'overlayRetry', 'hud', 'hudFps', 'hudFpsValue', 'hudBitrate',
      'hudBitrateValue', 'hudRtt', 'hudRttValue', 'stageControls', 'btnZoomOut', 'zoomLabel',
      'btnZoomIn', 'btnZoomFit', 'actionbar', 'btnScreenshot', 'btnClipboard',
      'btnVirtualKeyboard', 'btnFullscreenBottom', 'btnDrawerBottom', 'drawer', 'drawerBackdrop', 'optTransport',
      'drawerClose', 'drawerTabSettings', 'drawerTabFiles', 'drawerPaneSettings', 'drawerPaneFiles',
      'filesRoot', 'btnScreenState',
      'controlStateText', 'controlTakeBtn', 'controlReleaseBtn',
      'controlModeSelect', 'controlHint', 'qCaptureMode', 'captureModeHint', 'captureModeProbe',
      'qCodec', 'qEncoder', 'qBitrate', 'qFps', 'qMaxSize',
      'qAudio', 'qLowLatency', 'qCompat', 'qApply', 'qualityPresets', 'mRtt', 'mJitter',
      'mLoss', 'mFps', 'mBitrate', 'mRes', 'mFrames', 'mFreeze', 'mAudio', 'statsNote',
      'btnUhidMouse', 'btnUhidKeyboard', 'btnUhidGamepad', 'btnScreenOff', 'btnWakeLock',
      'wakeLockHint', 'optAutoHide', 'optHud'
    ].forEach(function (id) { dom[id] = $(id); });
  }

  /* ------------------------------------------------------------- routing */
  // When served through the fnOS unified gateway the page lives below
  // /app/<appname>/, so the deployment base must be stripped before parsing.
  function stripBasePath(pathname) {
    const base = window.__WS_BASE__ || '/';
    if (base !== '/' && pathname.indexOf(base) === 0) {
      return '/' + pathname.slice(base.length);
    }
    return pathname;
  }

  function parseScreenId() {
    const path = decodeURIComponent(stripBasePath(location.pathname || ''));
    const raw = path.replace(/^\/screen\//, '').replace(/\/+$/, '');
    const parts = raw.split('_');
    if (parts.length >= 4) {
      return {
        deviceType: parts[0],
        deviceID: parts.slice(1, parts.length - 2).join('_'),
        deviceIP: parts[parts.length - 2],
        devicePort: String(parts[parts.length - 1]),
        raw: raw
      };
    }
    return { deviceType: '', deviceID: raw, deviceIP: '', devicePort: '', raw: raw, legacy: true };
  }

  function localConfigs() {
    const stored = WS.storeGet('device_configs', {});
    return stored && typeof stored === 'object' ? stored : {};
  }

  /** Resolve the stream configuration; URL identity always wins. */
  function resolveConfig(parsed) {
    if (!parsed || !parsed.deviceID) return null;
    const candidates = [];
    const handoff = WS.sessionGet('device_configs_now', null);
    if (handoff && typeof handoff === 'object') candidates.push(handoff);
    const configs = localConfigs();
    if (configs[parsed.deviceID]) candidates.push(configs[parsed.deviceID]);
    Object.keys(configs).forEach(function (key) {
      const cfg = configs[key];
      if (cfg && String(cfg.device_id) === String(parsed.deviceID)) candidates.push(cfg);
    });

    let source = null;
    for (let i = 0; i < candidates.length; i++) {
      const cfg = candidates[i];
      if (!cfg) continue;
      const idMatches = !parsed.deviceID || !cfg.device_id || String(cfg.device_id) === String(parsed.deviceID);
      const typeMatches = !parsed.deviceType || !cfg.device_type || String(cfg.device_type) === String(parsed.deviceType);
      if (idMatches && typeMatches) { source = cfg; break; }
    }
    if (!source) return null;
    if (parsed.legacy) {
      parsed.deviceType = source.device_type || parsed.deviceType || 'android';
      parsed.deviceIP = source.device_ip || parsed.deviceIP;
      parsed.devicePort = String(source.device_port === undefined ? parsed.devicePort : source.device_port);
    }
    const merged = Object.assign({}, source, {
      device_type: parsed.deviceType || source.device_type || 'android',
      device_id: parsed.deviceID,
      device_ip: parsed.deviceIP || source.device_ip || '0',
      device_port: String(parsed.devicePort || source.device_port || '0'),
      driver_config: Object.assign({}, source.driver_config || {})
    });
    const normalize = window.normalizeStreamConfig || function (cfg) { return cfg; };
    return normalize(merged);
  }

  function saveLocalConfig(cfg) {
    const configs = localConfigs();
    configs[cfg.device_id] = Object.assign({}, cfg, { saved_at: new Date().toISOString() });
    WS.storeSet('device_configs', configs);
  }

  /* -------------------------------------------------------------- boot */
  function boot() {
    cacheDom();
    state.settings = WS.settings.get();
    state.parsed = parseScreenId();
    state.config = resolveConfig(state.parsed);
    window.streamCtx = state.parsed ? {
      deviceType: state.parsed.deviceType,
      deviceID: state.parsed.deviceID,
      deviceIP: state.parsed.deviceIP,
      devicePort: String(state.parsed.devicePort || '0')
    } : null;

    applySettingsToUi();
    bindStaticUi();
    bindVisibility();
    window.addEventListener('ws:langchange', localizeDynamic);
    document.addEventListener('fullscreenchange', onFullscreenChange);
    document.addEventListener('webkitfullscreenchange', onFullscreenChange);

    if (!state.config) {
      // Deep links (/screen/<id>) normally carry no stream settings. Recover a
      // usable config from the service instead of dead-ending on "no config",
      // so bookmarks, refreshes after storage clears and shared links work.
      setConnState('connecting', i18n.t('conn_connecting'));
      hydrateConfigFromServer().then(function (cfg) {
        if (!cfg) { showConfigError(); return; }
        state.config = cfg;
        startWithConfig();
      }).catch(function () { showConfigError(); });
      return;
    }
    startWithConfig();
  }

  async function hydrateConfigFromServer() {
    if (!state.parsed || !state.parsed.deviceID) return null;
    const data = await WS.api('/api/device/list', { timeoutMs: 8000 });
    const list = data && Array.isArray(data.devices) ? data.devices : [];
    const wanted = String(state.parsed.deviceID);
    const dev = list.filter(function (d) {
      return d && (String(d.device_id) === wanted || String(d.serial) === wanted);
    })[0];
    if (!dev) return null;
    if (state.parsed.legacy) {
      state.parsed.deviceType = dev.device_type || 'android';
      state.parsed.deviceIP = dev.ip || state.parsed.deviceIP || '';
      state.parsed.devicePort = String(dev.port === undefined || dev.port === null ? '' : dev.port);
    }
    const s = state.settings || {};
    const cfg = {
      device_name: dev.name || dev.auto_name || '',
      device_type: dev.device_type || state.parsed.deviceType || 'android',
      device_id: String(dev.device_id || dev.serial || wanted),
      device_ip: String(dev.ip || state.parsed.deviceIP || '0'),
      device_port: String(dev.port === undefined || dev.port === null || dev.port === ''
        ? (state.parsed.devicePort || '0') : dev.port),
      av_sync: false,
      use_local_timestamp: false,
      driver_config: {
        video_codec: s.defaultCodec || 'h264',
        video_bit_rate: s.defaultBitrate || '8000000',
        max_fps: s.defaultFps || '60',
        audio: s.defaultAudio === false ? 'false' : 'true',
        control: 'true'
      }
    };
    const normalize = window.normalizeStreamConfig || function (v) { return v; };
    return normalize(cfg);
  }

  function startWithConfig() {
    saveLocalConfig(state.config);
    setDeviceTitle(state.config.device_name || state.parsed.deviceID || 'WebScreen');
    dom.deviceSub.textContent = [state.config.device_type, state.parsed.deviceID,
      (state.parsed.deviceIP || '') + (state.parsed.devicePort && state.parsed.devicePort !== '0' ? ':' + state.parsed.devicePort : '')
    ].filter(Boolean).join(' · ');

    loadDeviceInfo();
    loadConfigSchema();
    setupQualityCombos();
    refreshCaptureMode(false);
    startSession();
    loadControlState(true);
    state.controlTimer = setInterval(function () { loadControlState(false); },
      document.visibilityState === 'hidden' ? CONTROL_POLL_HIDDEN_MS : CONTROL_POLL_VISIBLE_MS);
    window.addEventListener('pagehide', teardownAll);
    window.addEventListener('pageshow', function (ev) { if (ev.persisted) location.reload(); });
  }

  function applySettingsToUi() {
    const s = state.settings;
    dom.qLowLatency.checked = s.lowLatency !== false;
    dom.qCompat.checked = !!s.compatMode;
    dom.optAutoHide.checked = s.autoHideToolbars !== false;
    dom.optHud.checked = s.showHud !== false;
    dom.hud.classList.toggle('is-visible', s.showHud !== false);
    dom.qBitrate.value = s.defaultBitrate || '';
    dom.qFps.value = s.defaultFps || '';
    if (window.WSKeepAwake) {
      const st = window.WSKeepAwake.state();
      dom.btnWakeLock.setAttribute('aria-pressed', st.active ? 'true' : 'false');
      dom.wakeLockHint.textContent = st.supported ? i18n.t('wake_lock_active') : i18n.t('wake_lock_unsupported');
    }
  }

  function setDeviceTitle(name) {
    state.deviceName = String(name || '').trim();
    dom.deviceName.textContent = state.deviceName || i18n.t('app_title');
    document.title = (state.deviceName || 'WebScreen') + ' · WebScreen';
  }

  /* ------------------------------------------------------- config errors */
  function showConfigError() {
    dom.stagePlaceholder.hidden = false;
    dom.placeholderSpinner.classList.add('hidden');
    dom.placeholderTitle.textContent = i18n.t('no_device_config');
    dom.placeholderDesc.textContent = i18n.t('no_device_config_desc') + ' ' + i18n.t('direct_open_hint');
    dom.placeholderRetry.hidden = true;
    const back = WS.el('a', { class: 'btn btn--primary', attrs: { href: '/console' }, text: i18n.t('back_to_devices') });
    dom.placeholderRetry.parentNode.insertBefore(back, dom.placeholderRetry);
    setConnState('failed', i18n.t('no_device_config'));
    lockInput(true);
  }

  /* ---------------------------------------------------------- session */
  function startSession() {
    session = new window.StreamSession({
      config: state.config,
      video: dom.remoteVideo,
      audio: dom.remoteAudio,
      transport: (state.settings && state.settings.transport) || 'auto',
      onTransportNotice: function (transport, reason) {
        if (window.WS) WS.addLog('warning', 'transport', 'fallback to ' + transport + ': ' + (reason || ''));
        if (window.WSToast) window.WSToast(i18n.t('ws_fallback_notice'), 'info');
        state.transport = transport;
      },
      onState: onSessionState,
      onTrack: function () {
        applyZoom();
      },
      onMeta: onMeta,
      onConnected: function (info) {
        dom.connOverlay.hidden = true;
        if (state.videoLive) dom.stagePlaceholder.hidden = true;
        else showWaitingForVideo();
        dom.btnRetry.hidden = true;
        restoreToolbars();
        if (info && info.recovered) loadControlState(true);
        if (state.mediaMeta) updateQualityChip();
      },
      onStats: onStats,
      onStatsPosted: function (posted) {
        state.statsPosted = posted;
        updateStatsNote();
      },
      onServerError: function (message) {
        WS.addLog('error', 'webrtc', (message.stage || '') + ': ' + (message.message || ''));
      }
    });
    session.lowLatency = state.settings.lowLatency !== false;
    session.start();
  }

  function onSessionState(info) {
    state.lastSessionState = info;
    setConnState(info.state, info.message, info);
  }

  // A media track can arrive seconds before the first encoded frame. Keep the
  // staging card visible until the video element really has pixels, otherwise
  // users stare at the browser's default 300×150 black video box.
  function showWaitingForVideo() {
    dom.stagePlaceholder.hidden = false;
    dom.placeholderSpinner.classList.remove('hidden');
    dom.placeholderTitle.textContent = i18n.t('conn_waiting_video');
    dom.placeholderDesc.textContent = i18n.t('conn_waiting_video_desc');
    dom.placeholderRetry.hidden = true;
  }

  function markVideoLive() {
    if (state.videoLive) return;
    const v = dom.remoteVideo;
    if (!v || !v.videoWidth || !v.videoHeight) return;
    state.videoLive = true;
    v.classList.add('is-live');
    if (dom.connOverlay.hidden) dom.stagePlaceholder.hidden = true;
    applyZoom();
  }

  function setConnState(kind, message, info) {
    info = info || {};
    const dot = dom.connDot;
    dot.className = 'status-dot';
    dom.connText.textContent = message || i18n.t('conn_connecting');
    let chipClass = 'wb-chip wb-chip--state';
    let dotClass = 'status-dot';

    if (kind === 'connected') {
      dotClass += ' status-dot--online';
      chipClass += ' wb-chip--ok';
    } else if (kind === 'reconnecting') {
      dotClass += ' status-dot--warning status-dot--pulse';
      chipClass += ' wb-chip--warning';
    } else if (kind === 'failed' || kind === 'closed') {
      dotClass += ' status-dot--danger';
      chipClass += ' wb-chip--danger';
    } else {
      dotClass += ' status-dot--warning status-dot--pulse';
    }

    if (kind === 'reconnecting' && info.attempt) {
      const seconds = Math.max(0, Math.ceil((info.remainingMs || 0) / 1000));
      dom.connText.textContent = i18n.t('conn_reconnecting_in', {
        s: seconds, n: info.attempt, max: info.maxAttempts || MAX_RECONNECT
      });
    }
    dot.className = dotClass;
    dom.connChip.className = chipClass;
    dom.btnRetry.hidden = !(kind === 'reconnecting' || kind === 'failed');

    const recovering = kind === 'reconnecting';
    const failed = kind === 'failed';
    const showOverlay = recovering || failed;
    dom.connOverlay.hidden = !showOverlay;
    if (showOverlay) {
      dom.stagePlaceholder.hidden = true;
      dom.overlaySpinner.classList.toggle('hidden', failed);
      dom.overlayTitle.textContent = failed ? i18n.t('conn_failed') : i18n.t('conn_reconnecting', { n: info.attempt || 1 });
      const seconds = Math.max(0, Math.ceil((info.remainingMs || 0) / 1000));
      dom.overlayDesc.textContent = (failed
        ? (message || i18n.t('conn_failed'))
        : i18n.t('conn_reconnecting_in', { s: seconds, n: info.attempt || 1, max: info.maxAttempts || MAX_RECONNECT }) +
        (info.reason ? ' · ' + info.reason : '')) + ' ' + i18n.t('retry_later');
      dom.overlayRetry.hidden = false;
    }
    if (kind === 'connecting') {
      dom.stagePlaceholder.hidden = false;
      dom.placeholderSpinner.classList.remove('hidden');
      dom.placeholderTitle.textContent = i18n.t('conn_connecting');
      dom.placeholderDesc.textContent = '';
      dom.placeholderRetry.hidden = true;
    }
    if (kind === 'connected') {
      if (state.videoLive) dom.stagePlaceholder.hidden = true;
      else showWaitingForVideo();
      scheduleAutoHide();
    } else {
      restoreToolbars(true);
    }
  }

  /* -------------------------------------------------------- capabilities */
  function onMeta(mediaMeta, caps) {
    state.caps = caps || {};
    state.mediaMeta = mediaMeta || null;
    if (!state.modulesReady) initModules(state.caps);
    applyControlAvailability();
    // Some devices ignore the requested codec (H.265 → H.264 fallback). Surface
    // the actual media meta instead of pretending the request worked.
    updateQualityChip();
    if (mediaMeta && mediaMeta.width && mediaMeta.height) {
      dom.qualityText.textContent = i18n.t('resolution_fps', {
        w: mediaMeta.width, h: mediaMeta.height, fps: mediaMeta.fps || 0
      });
      dom.qualityChip.hidden = false;
    }
    const codec = (mediaMeta && mediaMeta.video_codec) || (caps && caps.video_codec);
    if (codec) WS.addLog('info', 'webrtc', 'codec negotiated: ' + codec);
    if (session && session.receipt) {
      loadControlState(true);
      if (session.lowLatency !== false) session.setLatencyMode(true);
    }
    applyZoom();
  }

  function initModules(caps) {
    state.modulesReady = true;
    const options = {
      canControl: !!caps.can_control,
      canUhid: !!caps.can_uhid,
      canClipboard: !!caps.can_clipboard,
      canAudio: !!caps.can_audio,
      isAndroid: !!caps.is_android,
      isLinux: !!caps.is_linux,
      keepAwake: state.settings.keepAwake !== false
    };
    (window.__WS_MODULES__ || []).forEach(function (mod) {
      if (mod.requiresLinux && !caps.is_linux) return;
      try { mod.init(options); } catch (e) { WS.addLog('warning', 'ui', 'module ' + mod.name + ' init failed: ' + e.message); }
    });
    if (!caps.can_control) {
      WS.toast(i18n.t('device_no_control'), 'warning', { duration: 5000 });
      lockInput(true);
    }
  }

  /* -------------------------------------------------- control governance */
  async function controlRequest(path, body) {
    if (!session || !session.deviceIdentifier) return { ok: false, reason: 'no-session' };
    try {
      const result = await WS.api(path, { method: body ? 'POST' : 'GET', body: body, timeoutMs: 8000 });
      return { ok: true, data: result };
    } catch (e) {
      if (e.status === 501) return { ok: false, reason: 'unimplemented', error: e };
      if (e.status === 404) return { ok: false, reason: 'not-found', error: e };
      if (e.status === 409) return { ok: false, reason: 'busy', error: e };
      return { ok: false, reason: 'error', error: e };
    }
  }

  async function loadControlState(initial) {
    if (!session || !session.deviceIdentifier || !state.controlSupported) return;
    const identifier = session.deviceIdentifier;
    const receipt = session.receipt;
    const url = '/api/control/state?device_identifier=' + encodeURIComponent(identifier) +
      '&receipt=' + encodeURIComponent(String(receipt));
    const result = await controlRequest(url);
    if (result.ok && result.data) {
      applyControlState(result.data);
          state.controlFetches = 0;
      return;
    }
    if (result.reason === 'unimplemented' || (result.reason === 'not-found' && (state.controlFetches || 0) > 2)) {
      state.controlSupported = false;
      state.control = null;
      renderControlUnavailable();
      applyControlAvailability();
      return;
    }
    if (result.reason === 'not-found') {
      // The server may register the session a beat after metainfo; retry twice.
      state.controlFetches = (state.controlFetches || 0) + 1;
      if (initial) setTimeout(function () { loadControlState(true); }, 1200);
      return;
    }
    if (result.reason === 'error' && result.error) {
      WS.addLog('warning', 'control', WS.errorText(result.error));
    }
  }

  function controlModeLabel(mode) {
    if (mode === 'single') return i18n.t('control_single');
    if (mode === 'readonly') return i18n.t('control_readonly');
    return i18n.t('control_multi');
  }

  function applyControlState(control) {
    const previous = state.control;
    state.control = control;
    const canSend = !!control.can_control && !(state.caps && state.caps.can_control === false);
    window.WSInput = window.WSInput || {};
    window.WSInput.canSend = canSend;
    lockInput(!canSend);
    updateControlUi(control);
    manageHeartbeat(control);
    if (previous && previous.is_controller && !control.is_controller && control.mode === 'single') {
      WS.toast(i18n.t('control_preempted'), 'warning', { duration: 6000 });
      WS.addLog('warning', 'control', 'preempted by another client');
    }
    state.wasController = !!control.is_controller;
  }

  function updateControlUi(control) {
    if (!control) return;
    const mode = control.mode || 'multi';
    dom.controlChip.hidden = false;
    const summary = controlModeLabel(mode);
    let extra = '';
    if (mode === 'readonly') extra = i18n.t('control_readonly_reason');
    else if (mode === 'single') extra = control.is_controller ? i18n.t('control_you') : i18n.t('control_other');
    if (!control.can_control && control.reason) extra = control.reason;
    dom.controlChipText.textContent = extra ? summary + ' · ' + extra : summary;
    dom.controlChip.className = 'wb-chip ' + (control.can_control ? 'wb-chip--ok' : 'wb-chip--warning');

    dom.controlStateText.textContent = summary + (extra ? ' · ' + extra : '');
    dom.controlModeSelect.value = mode;
    dom.controlTakeBtn.hidden = !(mode === 'single' && !control.is_controller);
    dom.controlReleaseBtn.hidden = !(mode === 'single' && control.is_controller);
    dom.controlHint.textContent = i18n.t('control_hint');
  }

  function renderControlUnavailable() {
    dom.controlChip.hidden = true;
    dom.controlStateText.textContent = i18n.t('control_unavailable');
    dom.controlTakeBtn.hidden = true;
    dom.controlReleaseBtn.hidden = true;
    dom.controlModeSelect.disabled = true;
    dom.controlHint.textContent = i18n.t('control_unavailable');
  }

  function manageHeartbeat(control) {
    const need = control.mode === 'single' && control.is_controller;
    if (state.heartbeatTimer) { clearInterval(state.heartbeatTimer); state.heartbeatTimer = null; }
    if (!need) return;
    const interval = document.visibilityState === 'hidden' ? 30000 : HEARTBEAT_MS;
    state.heartbeatTimer = setInterval(sendHeartbeat, interval);
  }

  async function sendHeartbeat() {
    if (!session || !session.deviceIdentifier || !state.control) return;
    if (!(state.control.mode === 'single' && state.control.is_controller)) return;
    const result = await controlRequest('/api/control/heartbeat', {
      device_identifier: session.deviceIdentifier,
      receipt: session.receipt
    });
    if (result.ok) {
      state.control.expires_at = result.data && result.data.expires_at ? result.data.expires_at : state.control.expires_at;
      return;
    }
    if (result.reason === 'not-found' || result.reason === 'busy') {
      WS.toast(i18n.t('control_heartbeat_failed'), 'warning');
      loadControlState(false);
    } else if (result.reason === 'error') {
      WS.addLog('warning', 'control', 'heartbeat: ' + WS.errorText(result.error));
    }
  }

  async function takeControl() {
    if (!session || !session.deviceIdentifier) return;
    WS.setBusy(dom.controlTakeBtn, true);
    const result = await controlRequest('/api/control/take', {
      device_identifier: session.deviceIdentifier,
      receipt: session.receipt,
      force: false
    });
    WS.setBusy(dom.controlTakeBtn, false);
    if (result.ok) {
      WS.toast(i18n.t('control_acquired'), 'success');
      await loadControlState(true);
    } else if (result.reason === 'busy') {
      WS.toast(i18n.t('control_busy'), 'warning');
    } else if (result.reason === 'not-found') {
      WS.toast(i18n.t('control_session_missing'), 'warning');
    } else {
      WS.toast(i18n.t('control_unavailable'), 'warning');
    }
  }

  async function releaseControl() {
    if (!session || !session.deviceIdentifier) return;
    WS.setBusy(dom.controlReleaseBtn, true);
    const result = await controlRequest('/api/control/release', {
      device_identifier: session.deviceIdentifier,
      receipt: session.receipt
    });
    WS.setBusy(dom.controlReleaseBtn, false);
    if (result.ok) {
      WS.toast(i18n.t('control_released'), 'info');
      await loadControlState(true);
    } else if (result.reason === 'not-found') {
      WS.toast(i18n.t('control_session_missing'), 'warning');
    } else {
      WS.toast(i18n.t('control_unavailable'), 'warning');
    }
  }

  async function changeControlMode(mode) {
    if (!session || !session.deviceIdentifier) return;
    const result = await controlRequest('/api/control/mode', {
      device_identifier: session.deviceIdentifier,
      mode: mode
    });
    if (result.ok) {
      WS.toast(i18n.t('control_mode_changed'), 'success');
      await loadControlState(true);
    } else {
      WS.toast(i18n.t('control_unavailable'), 'warning');
      if (state.control) dom.controlModeSelect.value = state.control.mode || 'multi';
    }
  }

  /** Enable/disable every input surface (video keeps playing). */
  function lockInput(locked) {
    const inputButtons = dom.actionbar.querySelectorAll('[data-key-action]');
    inputButtons.forEach(function (btn) { btn.disabled = locked; });
    [dom.btnClipboard, dom.btnVirtualKeyboard, dom.btnUhidMouse, dom.btnUhidKeyboard, dom.btnUhidGamepad]
      .forEach(function (btn) { if (btn) btn.disabled = locked; });
    const inputModules = ['touch', 'keyboard', 'scroll', 'buttons', 'clipboard', 'linux_mouse',
      'uhid_mouse', 'uhid_keyboard', 'uhid_gamepad'];
    (window.__WS_MODULES__ || []).forEach(function (mod) {
      if (inputModules.indexOf(mod.name) < 0) return;
      if (mod.setEnabled) { try { mod.setEnabled(!locked); } catch (e) { /* ignore */ } }
    });
    if (locked) {
      (window.__WS_MODULES__ || []).forEach(function (mod) {
        if (mod.releaseAll && inputModules.indexOf(mod.name) >= 0) {
          try { mod.releaseAll(); } catch (e) { /* ignore */ }
        }
      });
    }
    document.body.classList.toggle('input-locked', !!locked);
    dom.actionbar.setAttribute('aria-disabled', locked ? 'true' : 'false');
  }

  function applyControlAvailability() {
    if (state.control) {
      applyControlState(state.control);
      return;
    }
    // No governance endpoint (legacy/501): fall back to the control channel cap.
    const canSend = !(state.caps && state.caps.can_control === false);
    window.WSInput = window.WSInput || {};
    window.WSInput.canSend = canSend;
    lockInput(!canSend);
  }

  /* -------------------------------------------------------------- stats */
  function onStats(payload) {
    state.lastStats = payload.stats;
    const s = payload.stats;
    if (!s) return;
    dom.latencyText.textContent = s.rtt_ms ? i18n.t('latency') + ' ' + WS.fmt.ms(s.rtt_ms) : '—';
    dom.latencyChip.hidden = !s.rtt_ms;
    dom.hudFpsValue.textContent = s.fps ? WS.fmt.number(s.fps, 0) : '—';
    dom.hudBitrateValue.textContent = s.bitrate_kbps ? WS.fmt.bitrate(s.bitrate_kbps) : '—';
    dom.hudRttValue.textContent = s.rtt_ms ? WS.fmt.ms(s.rtt_ms) : '—';
    dom.mRtt.textContent = s.rtt_ms ? WS.fmt.ms(s.rtt_ms) : '—';
    dom.mJitter.textContent = s.jitter_ms ? WS.fmt.ms(s.jitter_ms) : '—';
    dom.mLoss.textContent = WS.fmt.pct(s.packet_loss_percent);
    dom.mFps.textContent = s.fps ? WS.fmt.number(s.fps, 0) : '—';
    dom.mBitrate.textContent = s.bitrate_kbps ? WS.fmt.bitrate(s.bitrate_kbps) : '—';
    dom.mRes.textContent = s.video_width && s.video_height ? (s.video_width + '×' + s.video_height) : '—';
    dom.mFrames.textContent = s.frames_decoded ? String(s.frames_decoded) : '—';
    dom.mFreeze.textContent = s.freeze_count !== undefined ? String(s.freeze_count) : '—';
    dom.mAudio.textContent = s.audio_bitrate_kbps ? WS.fmt.bitrate(s.audio_bitrate_kbps) : '—';
    if (s.fps && s.fps > 0) markVideoLive();
    updateQualityChip();
    updateStatsNote();
  }

  function updateQualityChip() {
    const s = state.lastStats;
    if (s && s.video_width && s.video_height) {
      dom.qualityText.textContent = s.video_width + '×' + s.video_height + (s.fps ? ' @ ' + WS.fmt.number(s.fps, 0) : '');
      dom.qualityChip.hidden = false;
      return;
    }
    if (state.mediaMeta && state.mediaMeta.width && state.mediaMeta.height) {
      dom.qualityText.textContent = i18n.t('resolution_fps', {
        w: state.mediaMeta.width, h: state.mediaMeta.height, fps: state.mediaMeta.fps || 0
      });
      dom.qualityChip.hidden = false;
      return;
    }
    // Before the first decoded frame media_meta can report 0×0 (SPS timing);
    // fall back to the device resolution from /api/device/ops/info.
    const info = state.deviceInfo;
    if (info && info.resolution) {
      dom.qualityText.textContent = String(info.resolution);
      dom.qualityChip.hidden = false;
    }
  }

  function updateStatsNote() {
    const base = i18n.t('browser_stats_note');
    const status = state.statsPosted === 'ok' ? i18n.t('stats_post_ok')
      : state.statsPosted === 'failed' ? i18n.t('stats_post_failed')
        : state.statsPosted === 'gone' ? i18n.t('no_session') : i18n.t('stats_not_posted');
    dom.statsNote.textContent = base + ' · ' + status;
    if (WS.settings.get().showHud === false) dom.hud.classList.remove('is-visible');
  }

  /* --------------------------------------------------------- device ops */
  // HTTP device operations (doc/api.md §4) are the primary path for the action
  // bar and screenshots; UHID/touch/keyboard stay on the DataChannel.
  const deviceOps = {
    supported: true,
    deviceID: function () { return (window.streamCtx && window.streamCtx.deviceID) || ''; },
    available: function () { return this.supported && !!this.deviceID(); },
    _post: async function (path, body) {
      if (!this.available()) return false;
      try {
        await WS.api(path, { method: 'POST', body: body, timeoutMs: 8000 });
        return true;
      } catch (e) {
        if (e && (e.status === 501 || e.status === 404)) {
          this.supported = false;
          WS.addLog('info', 'deviceops', 'device operations API unavailable (HTTP ' + e.status + '), using the control channel');
        } else if (e && e.status === 401) {
          WS.redirectToUnlock();
        } else {
          WS.addLog('warning', 'deviceops', path + ': ' + WS.errorText(e));
        }
        return false;
      }
    },
    key: function (name) {
      return this._post('/api/device/ops/key', { device_id: this.deviceID(), key: name });
    },
    volume: function (action, level) {
      const body = { device_id: this.deviceID(), action: action };
      if (level !== undefined) body.level = level;
      return this._post('/api/device/ops/volume', body);
    },
    rotate: function (orientation) {
      return this._post('/api/device/ops/rotate', { device_id: this.deviceID(), orientation: orientation || 'natural' });
    },
    screenState: function (on) {
      return this._post('/api/device/ops/screen-state', { device_id: this.deviceID(), on: !!on });
    }
  };
  window.WSDeviceOps = deviceOps;

  let screenStateOn = true;
  async function toggleScreenState() {
    const target = !screenStateOn;
    const ok = await deviceOps.screenState(target);
    if (!ok) {
      WS.toast(deviceOps.supported ? i18n.t('screen_state_failed') : i18n.t('not_implemented'), 'warning');
      return;
    }
    screenStateOn = target;
    dom.btnScreenState.classList.toggle('is-active', !target);
    dom.btnScreenState.setAttribute('aria-pressed', target ? 'false' : 'true');
    const label = dom.btnScreenState.querySelector('span');
    if (label) label.textContent = i18n.t(target ? 'screen_state_off' : 'screen_state_on');
    WS.toast(i18n.t(target ? 'screen_state_off_ok' : 'screen_state_on_ok'), 'info');
  }

  /* -------------------------------------------------------------- drawer */
  function normalizeTransport(value) {
    switch (value) {
      case 'auto': case 'linked': case 'split': case 'noaudio': return value;
      case 'lowlatency': return 'noaudio';
      default: return 'auto';
    }
  }

  function syncTransportSelect() {
    if (!dom.optTransport) return;
    dom.optTransport.value = normalizeTransport((state.settings || {}).transport);
  }

  function bindTransportSelect() {
    if (!dom.optTransport) return;
    syncTransportSelect();
    dom.optTransport.addEventListener('change', function () {
      const value = normalizeTransport(dom.optTransport.value);
      state.settings = WS.settings.set({ transport: value });
      const map = { auto: 'transport_auto3', linked: 'transport_linked', split: 'transport_split', noaudio: 'transport_noaudio' };
      if (window.WSToast) window.WSToast(i18n.t(map[value] || 'transport_auto3') + ' — ' + i18n.t('transport_applies_next'), 'info');
    });
  }

  /* ------------------------------------------------ floating control menu */
  function clampFabTop(top) {
    return Math.max(56, Math.min((window.innerHeight || 600) - 56, top));
  }

  function applyFabPosition() {
    if (!dom.wbFab) return;
    const s = state.settings || {};
    const side = s.fabSide === 'left' ? 'left' : 'right';
    const pct = (typeof s.fabTopPct === 'number' && s.fabTopPct > 0) ? s.fabTopPct : 0.5;
    const top = clampFabTop(Math.round((window.innerHeight || 600) * pct));
    dom.wbFab.style.top = top + 'px';
    dom.wbFab.style.transform = 'translateY(-50%)';
    if (side === 'right') {
      dom.wbFab.style.right = '10px';
      dom.wbFab.style.left = 'auto';
    } else {
      dom.wbFab.style.left = '10px';
      dom.wbFab.style.right = 'auto';
    }
  }

  function positionFabMenu() {
    const panel = dom.wbFabMenu;
    if (!panel || !dom.wbFab) return;
    const fab = dom.wbFab.getBoundingClientRect();
    const side = fab.left < (window.innerWidth || 800) / 2 ? 'left' : 'right';
    panel.classList.toggle('align-left', side === 'left');
    // The circle is hidden while the menu is open, so the panel expands from
    // the circle's own position ("the circle becomes the panel").
    const edge = 10;
    if (side === 'right') {
      panel.style.right = edge + 'px';
      panel.style.left = 'auto';
    } else {
      panel.style.left = edge + 'px';
      panel.style.right = 'auto';
    }
    const h = panel.offsetHeight || Math.min((window.innerHeight || 800) * 0.88, 620);
    const top = Math.max(8, Math.min((window.innerHeight || 800) - h - 8, Math.round(fab.top + fab.height / 2 - h / 2)));
    panel.style.top = top + 'px';
  }

  function openFabMenu() {
    const menu = dom.wbFabMenu;
    if (!menu || menu.classList.contains('is-open')) return;
    if (state.fullscreen) {
      if (fsControlsTimer) { clearTimeout(fsControlsTimer); fsControlsTimer = null; }
      dom.wb.classList.add('fs-controls-visible');
    }
    if (dom.wb) {
      dom.wb.classList.remove('fab-menu-closing');
      dom.wb.classList.add('fab-menu-open');
    }
    menu.classList.add('is-open');
    menu.setAttribute('aria-hidden', 'false');
    if (dom.wbFab) dom.wbFab.setAttribute('aria-expanded', 'true');
    // Position after the class flip so the panel has its real size.
    positionFabMenu();
  }

  let fabCloseTimer = null;
  function closeFabMenu() {
    const menu = dom.wbFabMenu;
    if (!menu) return;
    const wasOpen = menu.classList.contains('is-open');
    if (!wasOpen) return;
    menu.classList.remove('is-open');
    menu.setAttribute('aria-hidden', 'true');
    if (dom.wbFab) dom.wbFab.setAttribute('aria-expanded', 'false');
    // Keep the circle hidden until the panel has shrunk back, so the two are
    // never visible at the same time.
    if (dom.wb) {
      dom.wb.classList.remove('fab-menu-open');
      dom.wb.classList.add('fab-menu-closing');
      if (fabCloseTimer) clearTimeout(fabCloseTimer);
      fabCloseTimer = setTimeout(function () {
        dom.wb.classList.remove('fab-menu-closing');
        fabCloseTimer = null;
      }, 220);
    }
    if (state.fullscreen && wasOpen) showFsControls();
  }

  function toggleFabMenu() {
    if (!dom.wbFabMenu) return;
    if (dom.wbFabMenu.classList.contains('is-open')) closeFabMenu(); else openFabMenu();
  }

  function setupFabDrag() {
    if (!dom.wbFab) return;
    let drag = null;
    dom.wbFab.addEventListener('pointerdown', function (ev) {
      if (ev.button !== undefined && ev.button !== 0) return;
      drag = { x: ev.clientX, y: ev.clientY, moved: false };
      dom.wbFab.classList.add('is-dragging');
      closeFabMenu();
      try { dom.wbFab.setPointerCapture(ev.pointerId); } catch (e) { /* ignore */ }
    });
    dom.wbFab.addEventListener('pointermove', function (ev) {
      if (!drag) return;
      const dx = ev.clientX - drag.x;
      const dy = ev.clientY - drag.y;
      if (!drag.moved && Math.sqrt(dx * dx + dy * dy) > 6) drag.moved = true;
      if (!drag.moved) return;
      dom.wbFab.style.top = clampFabTop(ev.clientY) + 'px';
    });
    dom.wbFab.addEventListener('pointerup', function (ev) {
      if (!drag) return;
      const moved = drag.moved;
      drag = null;
      dom.wbFab.classList.remove('is-dragging');
      if (!moved) {
        toggleFabMenu();
        // Touch tap: the synthesized click is dispatched *after* the menu has
        // expanded, so its target becomes the menu button that now sits under
        // the finger - which instantly closed the menu again. Swallow exactly
        // that one click (it belongs to the tap that opened the menu).
        if (ev.pointerType !== 'mouse' && dom.wbFabMenu && dom.wbFabMenu.classList.contains('is-open')) {
          let removed = false;
          const swallow = function (clickEv) {
            if (removed) return;
            removed = true;
            document.removeEventListener('click', swallow, true);
            clickEv.stopPropagation();
            if (clickEv.cancelable) clickEv.preventDefault();
          };
          document.addEventListener('click', swallow, true);
          setTimeout(function () {
            if (removed) return;
            removed = true;
            document.removeEventListener('click', swallow, true);
          }, 400);
        }
        return;
      }
      // Snap to the nearest vertical edge and remember the position.
      const side = ev.clientX < (window.innerWidth || 800) / 2 ? 'left' : 'right';
      const top = clampFabTop(ev.clientY);
      state.settings = WS.settings.set({ fabSide: side, fabTopPct: top / (window.innerHeight || 600) });
      applyFabPosition();
    });
    dom.wbFab.addEventListener('pointercancel', function () {
      drag = null;
      dom.wbFab.classList.remove('is-dragging');
    });
    // Keyboard/AT activation (pointer taps are handled above).
    dom.wbFab.addEventListener('click', function (ev) {
      if (ev.detail === 0) toggleFabMenu();
    });
    window.addEventListener('resize', function () {
      applyFabPosition();
      if (dom.wbFabMenu && dom.wbFabMenu.classList.contains('is-open')) positionFabMenu();
    });
  }

  function openDrawer() {
    closeFabMenu();
    dom.drawer.classList.add('is-open');
    dom.drawer.setAttribute('aria-hidden', 'false');
    dom.drawerBackdrop.classList.add('is-open');
    dom.hud.classList.remove('is-visible');
    restoreToolbars(true);
    if (!state.configSchemaLoaded) loadConfigSchema(true);
    refreshCaptureMode(false);
    dom.drawerClose.focus();
  }

  function closeDrawer() {
    if (window.WSFiles) { try { window.WSFiles.unmount(); } catch (e) { /* ignore */ } }
    dom.drawer.classList.remove('is-open');
    dom.drawer.setAttribute('aria-hidden', 'true');
    dom.drawerBackdrop.classList.remove('is-open');
    if (state.settings.showHud !== false) dom.hud.classList.add('is-visible');
    scheduleAutoHide();
  }

  function toggleDrawer() {
    if (dom.drawer.classList.contains('is-open')) closeDrawer(); else openDrawer();
  }


  function switchDrawerTab(tab) {
    const files = tab === 'files';
    dom.drawerTabSettings.setAttribute('aria-selected', files ? 'false' : 'true');
    dom.drawerTabFiles.setAttribute('aria-selected', files ? 'true' : 'false');
    dom.drawerPaneSettings.hidden = files;
    dom.drawerPaneFiles.hidden = !files;
    if (files) {
      if (window.WSFiles) {
        window.WSFiles.mount(dom.filesRoot, { deviceID: window.streamCtx ? window.streamCtx.deviceID : '' });
      }
    } else if (window.WSFiles) {
      window.WSFiles.unmount();
    }
  }

  /* ------------------------------------------------------- quality apply */
  function schemaForDevice() {
    const type = (state.config.device_type === 'xvfb') ? 'linux' : state.config.device_type;
    return '/api/device/configDescription?device_type=' + encodeURIComponent(type) +
      '&device_id=' + encodeURIComponent(state.config.device_id || '');
  }

  async function loadConfigSchema(force) {
    if (state.configSchemaLoaded && !force) return;
    try {
      const schema = await WS.api(schemaForDevice(), { timeoutMs: 15000 });
      const list = Array.isArray(schema) ? schema : [];
      const encoderParam = list.filter(function (p) { return p && p.name === 'video_encoder'; })[0];
      const options = encoderParam && Array.isArray(encoderParam.options) ? encoderParam.options : [];
      WS.clear(dom.qEncoder);
      dom.qEncoder.appendChild(WS.el('option', { attrs: { value: '' }, text: i18n.t('auto') }));
      options.forEach(function (opt) {
        dom.qEncoder.appendChild(WS.el('option', { attrs: { value: String(opt) }, text: String(opt) }));
      });
      state.configSchemaLoaded = true;
      syncQualityForm();
    } catch (e) {
      WS.addLog('warning', 'config', 'schema load failed: ' + WS.errorText(e));
    }
  }

  function syncQualityForm() {
    const driver = (state.config && state.config.driver_config) || {};
    dom.qCodec.value = String(driver.video_codec || 'h264').toLowerCase() === 'h265' ? 'h265' : 'h264';
    if (driver.video_encoder) {
      let found = false;
      Array.prototype.forEach.call(dom.qEncoder.options, function (opt) {
        if (opt.value === String(driver.video_encoder)) found = true;
      });
      if (!found) dom.qEncoder.appendChild(WS.el('option', { attrs: { value: String(driver.video_encoder) }, text: String(driver.video_encoder) }));
      dom.qEncoder.value = String(driver.video_encoder);
    } else {
      dom.qEncoder.value = '';
    }
    dom.qBitrate.value = driver.video_bit_rate !== undefined ? String(driver.video_bit_rate) : state.settings.defaultBitrate;
    dom.qFps.value = driver.max_fps !== undefined ? String(driver.max_fps) : state.settings.defaultFps;
    dom.qMaxSize.value = driver.max_size !== undefined ? String(driver.max_size) : '';
    if (dom.qCaptureMode) {
      const mode = String(driver.capture_mode || 'auto').toLowerCase();
      dom.qCaptureMode.value = (mode === 'root' || mode === 'auto') ? mode : 'standard';
    }
    dom.qAudio.checked = driver.audio === undefined ? true : String(driver.audio) !== 'false';
    dom.qLowLatency.checked = state.settings.lowLatency !== false;
    dom.qCompat.checked = !!state.settings.compatMode;
    updatePresetChips();
  }

  // ---------------------------------------------------- quality combos
  function wrapQualityCombo(input, options) {
    if (!input || input.dataset.comboReady === '1' || !options || !options.length) return;
    input.dataset.comboReady = '1';
    const parent = input.parentNode;
    const wrap = WS.combo(input, options);
    parent.appendChild(wrap);
  }

  function qualityResolutionPresets(serial) {
    return WS.api('/api/device/ops/info?device_id=' + encodeURIComponent(serial), { timeoutMs: 6000 })
      .then(function (info) {
        const m = String((info && info.resolution) || '').match(/(\d+)\s*[x×]\s*(\d+)/);
        if (!m) return null;
        const w = Number(m[1]), h = Number(m[2]);
        const long = Math.max(w, h), short = Math.min(w, h);
        const out = [{ value: '0', label: i18n.t('original_unlimited') }];
        [0.8, 2 / 3, 0.5, 1 / 3].forEach(function (ratio) {
          const L = Math.round(long * ratio), S = Math.round(short * ratio);
          out.push({ value: String(L), label: (w <= h ? S + '×' + L : L + '×' + S) });
        });
        return out;
      })
      .catch(function () { return null; });
  }

  function setupQualityCombos() {
    wrapQualityCombo(dom.qBitrate, ['1M', '2M', '4M', '8M', '12M', '16M', '24M'].map(function (v) {
      return { value: v, label: v };
    }));
    wrapQualityCombo(dom.qFps, ['15', '30', '45', '60', '90', '120'].map(function (v) {
      return { value: v, label: v + ' fps' };
    }));
    const serial = (state.parsed && state.parsed.deviceID) || (state.config && state.config.device_id) || '';
    const fallback = [{ value: '0', label: i18n.t('original_unlimited') }]
      .concat(['720', '1024', '1280', '1440', '1920', '2560'].map(function (v) {
        return { value: v, label: v + 'px' };
      }));
    if (!serial) { wrapQualityCombo(dom.qMaxSize, fallback); return; }
    qualityResolutionPresets(serial).then(function (presets) {
      wrapQualityCombo(dom.qMaxSize, presets && presets.length ? presets : fallback);
    });
  }

  function updatePresetChips() {
    const bitrate = dom.qBitrate.value;
    const maxSize = dom.qMaxSize.value;
    const fps = dom.qFps.value;
    let preset = '';
    if (String(maxSize) === '1280' && String(fps) === '30' && String(bitrate).indexOf('4000') === 0) preset = 'smooth';
    else if (String(maxSize) === '1920' && String(fps) === '60' && String(bitrate).indexOf('8000') === 0) preset = 'standard';
    else if (String(maxSize) === '0' && String(fps) === '60' && String(bitrate).indexOf('12000') === 0) preset = 'hd';
    dom.qualityPresets.querySelectorAll('[data-preset]').forEach(function (btn) {
      btn.setAttribute('aria-pressed', btn.dataset.preset === preset ? 'true' : 'false');
    });
  }

  /* ------------------------------------------- root capture capability */
  async function refreshCaptureMode(force) {
    if (!dom.captureModeHint) return;
    const deviceID = (state.config && state.config.device_id) || (state.parsed && state.parsed.deviceID) || '';
    try {
      const info = force
        ? await WS.api('/api/device/capture-mode', {
            method: 'POST', body: JSON.stringify({ device_id: deviceID }), timeoutMs: 20000
          })
        : await WS.api('/api/device/capture-mode?device_id=' + encodeURIComponent(deviceID), { timeoutMs: 20000 });
      const current = dom.qCaptureMode ? dom.qCaptureMode.value : 'auto';
      const currentLabel = i18n.t(current === 'root' ? 'capture_root' : current === 'auto' ? 'capture_auto' : 'capture_standard');
      const parts = [
        info.root_available ? i18n.t('capture_root_ok') : i18n.t('capture_root_no'),
        info.system_uid_available ? i18n.t('capture_secure_ok') : i18n.t('capture_secure_no'),
        i18n.t('capture_current') + ': ' + currentLabel
      ];
      if (!info.system_uid_available && info.reason) {
        parts.push(i18n.t('capture_reason') + ': ' + info.reason);
      }
      dom.captureModeHint.textContent = parts.join(' · ');
      dom.captureModeHint.dataset.secure = info.system_uid_available ? '1' : '0';
    } catch (e) {
      dom.captureModeHint.textContent = i18n.t('capture_secure_no') + ': ' + WS.errorText(e);
    }
  }

  function applyPreset(preset) {
    if (preset === 'smooth') { dom.qMaxSize.value = '1280'; dom.qFps.value = '30'; dom.qBitrate.value = '4000000'; dom.qCodec.value = 'h264'; }
    else if (preset === 'standard') { dom.qMaxSize.value = '1920'; dom.qFps.value = '60'; dom.qBitrate.value = '8000000'; dom.qCodec.value = 'h264'; }
    else if (preset === 'hd') { dom.qMaxSize.value = '0'; dom.qFps.value = '60'; dom.qBitrate.value = '12000000'; dom.qCodec.value = 'h264'; }
    updatePresetChips();
  }

  function applyQuality() {
    if (!session) return;
    const bitrate = String(dom.qBitrate.value || '').trim();
    if (!/^\d+(\.\d+)?[MmKk]?$/.test(bitrate) || (parseFloat(bitrate) <= 0)) {
      WS.toast(i18n.t('bitrate_invalid'), 'error');
      dom.qBitrate.focus();
      return;
    }
    const fps = String(dom.qFps.value || '').trim();
    if (fps && (!/^\d+$/.test(fps) || Number(fps) < 1 || Number(fps) > 240)) {
      WS.toast(i18n.t('fps_invalid'), 'error');
      dom.qFps.focus();
      return;
    }
    const maxSize = String(dom.qMaxSize.value || '').trim();
    if (maxSize && (!/^\d+$/.test(maxSize) || Number(maxSize) > 8192)) {
      WS.toast(i18n.t('max_size_invalid'), 'error');
      dom.qMaxSize.focus();
      return;
    }
    const compat = dom.qCompat.checked;
    const codec = compat ? 'h264' : dom.qCodec.value;
    const driver = {
      video_codec: codec,
      video_bit_rate: bitrate,
      audio: dom.qAudio.checked ? 'true' : 'false',
      control: 'true'
    };
    if (dom.qCaptureMode) driver.capture_mode = dom.qCaptureMode.value;
    if (fps) driver.max_fps = fps; else delete driver.max_fps;
    if (maxSize) driver.max_size = maxSize;
    if (dom.qEncoder.value) driver.video_encoder = dom.qEncoder.value;

    state.settings = WS.settings.set({
      lowLatency: dom.qLowLatency.checked,
      compatMode: compat,
      defaultBitrate: bitrate,
      defaultFps: fps || state.settings.defaultFps,
      defaultCodec: codec,
      defaultAudio: dom.qAudio.checked
    });
    state.config.driver_config = Object.assign({}, state.config.driver_config, driver);
    state.config.quality_mode = 'manual';
    saveLocalConfig(state.config);
    if (session) {
      session.lowLatency = dom.qLowLatency.checked;
      session.setLatencyMode(dom.qLowLatency.checked);
      session.applyConfig(driver, {});
    }
    WS.toast(i18n.t('quality_applied'), 'info');
  }

  /* ---------------------------------------------------------- screenshots */
  async function takeScreenshot() {
    if (!state.parsed) return;
    WS.setBusy(dom.btnScreenshot, true);
    try {
      const res = await fetch(WS.url('api/device/ops/screenshot'), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Accept': 'image/png' },
        credentials: 'same-origin',
        body: JSON.stringify({ device_id: state.parsed.deviceID })
      });
      if (res.status === 401) { WS.redirectToUnlock(); return; }
      if (res.status === 501) { WS.toast(i18n.t('screenshot_not_supported'), 'warning'); return; }
      if (!res.ok) {
        let msg = 'HTTP ' + res.status;
        try { const j = await res.json(); msg = j.error || j.message || msg; } catch (e) { /* ignore */ }
        throw new Error(msg);
      }
      const blob = await res.blob();
      if (blob.size === 0) throw new Error('empty response');
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      const ts = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
      a.href = url;
      a.download = 'webscreen-' + state.parsed.deviceID + '-' + ts + '.png';
      document.body.appendChild(a);
      a.click();
      setTimeout(function () { URL.revokeObjectURL(url); a.remove(); }, 1000);
      WS.toast(i18n.t('screenshot_taken'), 'success');
    } catch (e) {
      WS.toast(i18n.t('screenshot_failed') + ': ' + (e && e.message ? e.message : e), 'error');
    } finally {
      WS.setBusy(dom.btnScreenshot, false);
    }
  }

  /* ----------------------------------------------------------- fullscreen */
  function fullscreenElement() {
    return document.fullscreenElement || document.webkitFullscreenElement || null;
  }

  function toggleFullscreen() {
    const wb = dom.wb;
    if (fullscreenElement()) {
      const exit = document.exitFullscreen || document.webkitExitFullscreen;
      if (exit) exit.call(document);
      return;
    }
    const req = wb.requestFullscreen || wb.webkitRequestFullscreen;
    const fallback = dom.remoteVideo.webkitEnterFullscreen;
    if (req) {
      const promise = req.call(wb);
      if (promise && typeof promise.catch === 'function') {
        promise.catch(function () {
          if (fallback) { try { fallback.call(dom.remoteVideo); return; } catch (e) { /* ignore */ } }
          WS.toast(i18n.t('fullscreen_failed'), 'warning');
        });
      }
    } else if (fallback) {
      try { fallback.call(dom.remoteVideo); } catch (e) { WS.toast(i18n.t('fullscreen_failed'), 'warning'); }
    } else {
      WS.toast(i18n.t('fullscreen_failed'), 'warning');
    }
  }

  let fsControlsTimer = null;
  function showFsControls() {
    if (!state.fullscreen) return;
    dom.wb.classList.add('fs-controls-visible');
    if (fsControlsTimer) clearTimeout(fsControlsTimer);
    fsControlsTimer = setTimeout(function () {
      if (dom.wb.classList.contains('fs-controls-visible')) {
        closeFabMenu();
        dom.wb.classList.remove('fs-controls-visible');
      }
    }, 3200);
  }
  function hideFsControls() {
    if (fsControlsTimer) { clearTimeout(fsControlsTimer); fsControlsTimer = null; }
    closeFabMenu();
    dom.wb.classList.remove('fs-controls-visible');
  }

  function onFullscreenChange() {
    state.fullscreen = !!fullscreenElement();
    dom.wb.classList.toggle('is-player-fullscreen', state.fullscreen);
    if (state.fullscreen) {
      // Player-like: absolutely no chrome until the user taps the picture.
      if (typeof closeDrawer === 'function') closeDrawer();
      hideFsControls();
    } else {
      hideFsControls();
      dom.wb.classList.remove('is-player-fullscreen');
    }
    const label = i18n.t(state.fullscreen ? 'fullscreen_off' : 'fullscreen_on');
    [dom.btnFullscreenBottom].forEach(function (btn) {
      const use = btn.querySelector('use');
      if (use) use.setAttribute('href', state.fullscreen ? 'static/icons.svg#i-fullscreen-exit' : 'static/icons.svg#i-fullscreen');
      btn.setAttribute('title', label);
      btn.setAttribute('aria-label', label);
    });
    setTimeout(applyZoom, 60);
  }

  /* --------------------------------------------------------------- zoom */
  function fitSize() {
    const v = dom.remoteVideo;
    if (!v.videoWidth || !v.videoHeight) return null;
    const rect = dom.stageViewport.getBoundingClientRect();
    return P.fitVideoSize(rect.width, rect.height, v.videoWidth, v.videoHeight);
  }

  function applyZoom() {
    const v = dom.remoteVideo;
    const fit = fitSize();
    if (!fit) return;
    if (state.zoom === 1) {
      v.style.width = '';
      v.style.height = '';
      v.style.maxWidth = '';
      v.style.maxHeight = '';
      dom.stage.classList.remove('is-zoomed');
    } else {
      v.style.maxWidth = 'none';
      v.style.maxHeight = 'none';
      v.style.width = Math.max(1, Math.round(fit.width * state.zoom)) + 'px';
      v.style.height = Math.max(1, Math.round(fit.height * state.zoom)) + 'px';
      dom.stage.classList.add('is-zoomed');
    }
    dom.zoomLabel.textContent = Math.round(state.zoom * 100) + '%';
    dom.stageControls.classList.add('is-visible');
  }

  function setZoom(next) {
    state.zoom = Math.max(0.5, Math.min(3, Math.round(next * 100) / 100));
    applyZoom();
  }

  /* --------------------------------------------------- auto-hide toolbars */
  function toolbarAutoHideEnabled() {
    return WS.settings.get().autoHideToolbars !== false;
  }

  function restoreToolbars(keep) {
    dom.wb.classList.remove('is-immersive');
    if (!keep) scheduleAutoHide();
  }

  function scheduleAutoHide() {
    if (state.autoHideTimer) { clearTimeout(state.autoHideTimer); state.autoHideTimer = null; }
    if (!toolbarAutoHideEnabled()) return;
    if (!session || !session.connected) return;
    if (dom.drawer.classList.contains('is-open')) return;
    state.autoHideTimer = setTimeout(function () {
      if (!session || !session.connected) return;
      if (dom.drawer.classList.contains('is-open')) return;
      dom.wb.classList.add('is-immersive');
    }, 4000);
  }

  function onActivity() {
    if (dom.wb.classList.contains('is-immersive')) {
      dom.wb.classList.remove('is-immersive');
    }
    if (session && session.connected) scheduleAutoHide();
  }

  /* -------------------------------------------------------------- misc */
  function bindStaticUi() {
    dom.overlayRetry.addEventListener('click', function () { if (session) session.retryNow(); });
    dom.placeholderRetry.addEventListener('click', function () { if (session) session.retryNow(); });
    dom.btnRetry.addEventListener('click', function () { if (session) session.retryNow(); });
    dom.btnFullscreenBottom.addEventListener('click', toggleFullscreen);
    dom.btnDrawerBottom.addEventListener('click', toggleDrawer);
    setupFabDrag();
    bindTransportSelect();
    if (dom.stage) {
      dom.stage.addEventListener('click', function (ev) {
        if (!state.fullscreen) return;
        if (ev.target.closest('.wb-fab, .wb-fabmenu, .btn, .stage-placeholder, .conn-overlay')) return;
        // A tap (not a drag: the global tap guard swallows click after a swipe)
        // reveals the tiny floating control button for a few seconds.
        if (dom.wb.classList.contains('fs-controls-visible')) {
          hideFsControls();
        } else {
          showFsControls();
        }
      });
    }
    if (dom.wbFabClose) dom.wbFabClose.addEventListener('click', closeFabMenu);
    if (dom.wbFabMenu) {
      // click outside closes; taps on an action close it so the picture is
      // unobstructed again (scrolling does not reach here thanks to tap guard)
      document.addEventListener('click', function (ev) {
        if (!dom.wbFabMenu.classList.contains('is-open')) return;
        if (dom.wbFabMenu.contains(ev.target) || (dom.wbFab && dom.wbFab.contains(ev.target))) return;
        closeFabMenu();
      }, true);
      document.addEventListener('keydown', function (ev) {
        if (ev.key === 'Escape') closeFabMenu();
      });
      if (dom.actionbar) {
        dom.actionbar.addEventListener('click', function (ev) {
          if (ev.target.closest('.action-btn')) closeFabMenu();
        });
      }
    }
    dom.drawerClose.addEventListener('click', closeDrawer);
    dom.drawerTabSettings.addEventListener('click', function () { switchDrawerTab('settings'); });
    dom.drawerTabFiles.addEventListener('click', function () { switchDrawerTab('files'); });
    dom.btnScreenState.addEventListener('click', toggleScreenState);
    dom.drawerBackdrop.addEventListener('click', closeDrawer);
    dom.btnScreenshot.addEventListener('click', takeScreenshot);
    // NOTE: btnClipboard and btnVirtualKeyboard are owned by their capability
    // modules (capabilities/clipboard.js, capabilities/uhid_keyboard.js), which
    // bind their own click handlers at init. Binding them here as well made one
    // click run the handler twice: the virtual keyboard is a *toggle*, so it
    // opened and immediately closed again ("clicking the keyboard does nothing")
    // and the clipboard opened two stacked dialogs.
    dom.btnZoomIn.addEventListener('click', function () { setZoom(state.zoom + 0.25); });
    dom.btnZoomOut.addEventListener('click', function () { setZoom(state.zoom - 0.25); });
    dom.btnZoomFit.addEventListener('click', function () { setZoom(1); });
    dom.zoomLabel.addEventListener('click', function () { setZoom(1); });

    dom.qualityPresets.querySelectorAll('[data-preset]').forEach(function (btn) {
      btn.addEventListener('click', function () { applyPreset(btn.dataset.preset); });
    });
    dom.qApply.addEventListener('click', applyQuality);
    if (dom.captureModeProbe) {
      dom.captureModeProbe.addEventListener('click', function () { refreshCaptureMode(true); });
    }
    if (dom.qCaptureMode) {
      dom.qCaptureMode.addEventListener('change', function () {
        if (!session) { WS.toast(i18n.t('capture_mode_desc'), 'info'); return; }
        applyQuality();
        refreshCaptureMode(false);
      });
    }
    dom.controlTakeBtn.addEventListener('click', takeControl);
    dom.controlReleaseBtn.addEventListener('click', releaseControl);
    dom.controlModeSelect.addEventListener('change', function () { changeControlMode(dom.controlModeSelect.value); });

    dom.btnWakeLock.addEventListener('click', function () {
      const target = dom.btnWakeLock.getAttribute('aria-pressed') !== 'true';
      if (!window.WSKeepAwake) return;
      window.WSKeepAwake.setEnabled(target);
      dom.btnWakeLock.setAttribute('aria-pressed', target ? 'true' : 'false');
      WS.settings.set({ keepAwake: target });
    });
    dom.optAutoHide.addEventListener('change', function () {
      WS.settings.set({ autoHideToolbars: dom.optAutoHide.checked });
      if (dom.optAutoHide.checked) scheduleAutoHide(); else dom.wb.classList.remove('is-immersive');
    });
    dom.optHud.addEventListener('change', function () {
      WS.settings.set({ showHud: dom.optHud.checked });
      dom.hud.classList.toggle('is-visible', dom.optHud.checked);
    });
    dom.qLowLatency.addEventListener('change', function () {
      state.settings = WS.settings.set({ lowLatency: dom.qLowLatency.checked });
      if (session) { session.lowLatency = dom.qLowLatency.checked; session.setLatencyMode(dom.qLowLatency.checked); }
    });
    dom.qCompat.addEventListener('change', function () {
      if (dom.qCompat.checked) dom.qCodec.value = 'h264';
    });
    dom.qBitrate.addEventListener('input', updatePresetChips);
    dom.qFps.addEventListener('input', updatePresetChips);
    dom.qMaxSize.addEventListener('input', updatePresetChips);

    document.addEventListener('keydown', function (ev) {
      if (ev.key === 'Escape' && dom.drawer.classList.contains('is-open')) { closeDrawer(); }
    });
    ['pointermove', 'pointerdown', 'wheel', 'touchstart'].forEach(function (evt) {
      dom.wb.addEventListener(evt, onActivity, { passive: true });
    });
    window.addEventListener('resize', WS.debounce(applyZoom, 120));
    if (window.ResizeObserver) {
      const ro = new ResizeObserver(WS.debounce(applyZoom, 100));
      ro.observe(dom.stageViewport);
      // Belt and braces: the zoom also depends on videoWidth/Height.
      ro.observe(dom.remoteVideo);
    }
    dom.remoteVideo.addEventListener('loadedmetadata', applyZoom);
    dom.remoteVideo.addEventListener('resize', applyZoom);
    ['loadeddata', 'playing', 'resize'].forEach(function (evt) {
      dom.remoteVideo.addEventListener(evt, markVideoLive);
    });
  }

  function bindVisibility() {
    document.addEventListener('visibilitychange', function () {
      if (!state.control) return;
      manageHeartbeat(state.control);
    });
  }

  function localizeDynamic() {
    setDeviceTitle(state.deviceName);
    if (state.lastSessionState) setConnState(state.lastSessionState.state, state.lastSessionState.message, state.lastSessionState);
    if (state.control) updateControlUi(state.control);
    updateQualityChip();
    updateStatsNote();
    onFullscreenChange();
    dom.zoomLabel.textContent = Math.round(state.zoom * 100) + '%';
  }

  /* ----------------------------------------------------------- teardown */
  function teardownAll() {
    if (state.controlTimer) { clearInterval(state.controlTimer); state.controlTimer = null; }
    if (state.heartbeatTimer) { clearInterval(state.heartbeatTimer); state.heartbeatTimer = null; }
    if (session) { session.destroy('pagehide'); session = null; }
    (window.__WS_MODULES__ || []).forEach(function (mod) {
      if (mod.destroy) { try { mod.destroy(); } catch (e) { /* ignore */ } }
    });
  }

  /* -------------------------------------------------------- device info */
  async function loadDeviceInfo() {
    if (!state.parsed) return;
    const id = state.parsed.deviceID;
    // Registry (name / model) first: this endpoint always exists.
    try {
      const data = await WS.api('/api/adb/devices', { timeoutMs: 8000 });
      const list = (data && data.devices) || [];
      const match = list.filter(function (d) { return d && (d.serial === id || d.hardware_id === id || String(d.serial).indexOf(id) >= 0); })[0];
      if (match) {
        const name = match.name || match.auto_name || '';
        if (name && !state.config.device_name) setDeviceTitle(name);
        if (match.auto_name || match.model) {
          dom.deviceSub.textContent = [match.model || match.auto_name, match.transport, match.address]
            .filter(Boolean).join(' · ');
        }
      }
    } catch (e) { /* optional */ }
    // Detailed info (device ops may be 501 during the transition).
    try {
      const info = await WS.api('/api/device/ops/info?device_id=' + encodeURIComponent(id), { timeoutMs: 10000 });
      state.deviceInfo = info;
      const parts = [];
      if (info.model) parts.push(info.model);
      if (info.android_version) parts.push('Android ' + info.android_version);
      if (info.resolution) parts.push(info.resolution);
      if (typeof info.battery === 'number') parts.push(info.battery + '%' + (info.charging ? ' ⚡' : ''));
      if (parts.length) dom.deviceSub.textContent = parts.join(' · ');
      updateQualityChip();
    } catch (e) {
      if (e && e.notImplemented) {
        WS.addLog('info', 'device', i18n.t('device_info_unavailable'));
      }
    }
  }

  document.addEventListener('DOMContentLoaded', boot);
})();
