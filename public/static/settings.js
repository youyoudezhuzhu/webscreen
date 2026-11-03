/* ==========================================================================
   WebScreen settings.js — hash route #/settings.
   Grouped settings: general / network / security / video & audio / input /
   device management / logs & diagnostics / about. Everything is persisted in
   localStorage except authentication, which talks to /api/auth/*.
   ========================================================================== */
(function () {
  'use strict';

  const WS = window.WS;
  const state = {
    mounted: false,
    root: null,
    authInfo: null,
    diag: null,
    status: null,
    loadError: null,
    savedHint: null
  };

  function $(id) { return document.getElementById(id); }
  function errText(err) {
    if (!err) return i18n.t('unknown_error');
    if (err.notImplemented) return i18n.t('not_implemented');
    return err.message || String(err);
  }
  function settings() { return WS.settings.get(); }
  function saveSettings(patch) {
    const next = WS.settings.set(patch);
    state.savedHint = Date.now();
    return next;
  }

  function section(titleKey, descKey) {
    const sec = document.createElement('section');
    sec.className = 'settings-section';
    const head = document.createElement('div');
    head.className = 'settings-section__head';
    head.appendChild(WS.el('div', { class: 'settings-section__title', text: i18n.t(titleKey) }));
    if (descKey) head.appendChild(WS.el('div', { class: 'settings-section__desc', text: i18n.t(descKey) }));
    sec.appendChild(head);
    return sec;
  }

  function presetChips(input, presets) {
    const wrap = document.createElement('div');
    wrap.className = 'preset-chips';
    presets.forEach(function (v) {
      const chip = document.createElement('button');
      chip.type = 'button';
      chip.className = 'chip chip--xs';
      chip.textContent = String(v);
      chip.addEventListener('click', function () {
        input.value = String(v);
        input.dispatchEvent(new Event('change', { bubbles: true }));
      });
      wrap.appendChild(chip);
    });
    return wrap;
  }

  function row(title, desc, control) {
    const el = document.createElement('div');
    el.className = 'setting-row';
    const main = document.createElement('div');
    main.className = 'setting-row__main';
    main.appendChild(WS.el('div', { class: 'setting-row__title', text: title }));
    if (desc) main.appendChild(WS.el('div', { class: 'setting-row__desc', text: desc }));
    el.appendChild(main);
    const ctrl = document.createElement('div');
    ctrl.className = 'setting-row__control';
    if (Array.isArray(control)) control.forEach(function (c) { ctrl.appendChild(c); });
    else if (control) ctrl.appendChild(control);
    el.appendChild(ctrl);
    return el;
  }

  function selectInput(options, value, onChange) {
    const sel = document.createElement('select');
    sel.className = 'select';
    options.forEach(function (opt) {
      sel.appendChild(WS.el('option', { attrs: { value: opt.value }, text: opt.label }));
    });
    sel.value = value;
    sel.addEventListener('change', function () { onChange(sel.value); });
    return sel;
  }

  function switchInput(checked, onChange, ariaLabel) {
    const input = document.createElement('input');
    input.type = 'checkbox';
    input.className = 'switch';
    input.checked = !!checked;
    if (ariaLabel) input.setAttribute('aria-label', ariaLabel);
    input.addEventListener('change', function () { onChange(input.checked); });
    return input;
  }

  function numberInput(value, attrs, onChange, presets) {
    const input = document.createElement('input');
    input.className = 'input';
    input.type = 'number';
    if (attrs) Object.keys(attrs).forEach(function (k) { input.setAttribute(k, attrs[k]); });
    input.value = value === undefined || value === null ? '' : String(value);
    if (presets && presets.length) {
      const listId = 'settings-presets-' + Math.random().toString(36).slice(2, 8);
      const list = document.createElement('datalist');
      list.id = listId;
      presets.forEach(function (v) {
        const o = document.createElement('option');
        o.value = String(v);
        list.appendChild(o);
      });
      input.setAttribute('list', listId);
      // A datalist does not need to be next to its input; keep it in the body.
      document.body.appendChild(list);
    }
    input.addEventListener('change', function () { onChange(input.value); });
    return input;
  }

  function segmented(options, value, onChange) {
    const wrap = document.createElement('div');
    wrap.className = 'segmented';
    options.forEach(function (opt) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.textContent = opt.label;
      btn.setAttribute('aria-pressed', String(opt.value === value));
      btn.addEventListener('click', function () {
        wrap.querySelectorAll('button').forEach(function (b) { b.setAttribute('aria-pressed', 'false'); });
        btn.setAttribute('aria-pressed', 'true');
        onChange(opt.value);
      });
      wrap.appendChild(btn);
    });
    return wrap;
  }

  /* ------------------------------------------------------------ security */
  async function loadAuthInfo() {
    try {
      state.authInfo = await WS.api('/api/auth/info', { timeoutMs: 6000, allow401: true });
    } catch (e) {
      state.authInfo = { enabled: false, error: errText(e) };
    }
  }

  function openPinDialog() {
    const body = document.createElement('div');
    body.className = 'stack';
    const pinField = document.createElement('div');
    pinField.className = 'field';
    pinField.appendChild(WS.el('label', { attrs: { for: 'new-pin' }, text: i18n.t('new_pin') }));
    const pinInput = WS.el('input', { class: 'input', attrs: { id: 'new-pin', type: 'password', inputmode: 'numeric', maxlength: '6', autocomplete: 'new-password', placeholder: '••••••' } });
    pinField.appendChild(pinInput);
    body.appendChild(pinField);
    const confirmField = document.createElement('div');
    confirmField.className = 'field';
    confirmField.appendChild(WS.el('label', { attrs: { for: 'confirm-pin' }, text: i18n.t('confirm_pin') }));
    const confirmInput = WS.el('input', { class: 'input', attrs: { id: 'confirm-pin', type: 'password', inputmode: 'numeric', maxlength: '6', autocomplete: 'new-password', placeholder: '••••••' } });
    confirmField.appendChild(confirmInput);
    body.appendChild(confirmField);
    const hint = WS.el('div', { class: 'field__hint', text: i18n.t('auth_change_hint') });
    body.appendChild(hint);
    const error = WS.el('div', { class: 'field__error hidden' });
    body.appendChild(error);

    const handle = WS.dialog({
      title: i18n.t('set_pin'),
      sub: i18n.t('security_status_desc'),
      body: body,
      actions: [
        { label: i18n.t('cancel') },
        {
          label: i18n.t('save'), primary: true,
          onClick: function () {
            const pin = pinInput.value.trim();
            const confirm = confirmInput.value.trim();
            error.classList.add('hidden');
            if (!/^\d{6}$/.test(pin)) {
              error.textContent = i18n.t('pin_invalid');
              error.classList.remove('hidden');
              pinInput.focus();
              return false;
            }
            if (pin !== confirm) {
              error.textContent = i18n.t('pin_mismatch');
              error.classList.remove('hidden');
              confirmInput.focus();
              return false;
            }
            WS.api('/api/auth/pin', { method: 'POST', body: { enabled: true, pin: pin }, timeoutMs: 10000 })
              .then(function () {
                WS.toast(i18n.t('pin_changed'), 'success');
                window.dispatchEvent(new CustomEvent('ws:authchange', { detail: { enabled: true } }));
                loadAuthInfo().then(render);
                WS.closeDialog(handle.dialog);
              })
              .catch(function (e) {
                error.textContent = errText(e);
                error.classList.remove('hidden');
              });
            return false;
          }
        }
      ]
    });
    setTimeout(function () { pinInput.focus(); }, 50);
  }

  function disablePin() {
    WS.confirm({
      title: i18n.t('disable_auth'),
      message: i18n.t('disable_auth_warning'),
      risk: i18n.t('disable_auth_warning'),
      acknowledgeLabel: i18n.t('disable_auth_ack'),
      acknowledgeRequiredMessage: i18n.t('disable_auth_ack'),
      requireAcknowledge: true,
      confirmLabel: i18n.t('disable_auth'),
      danger: true
    }).then(function (ok) {
      if (!ok) return;
      WS.api('/api/auth/pin', { method: 'POST', body: { enabled: false }, timeoutMs: 10000 })
        .then(function (data) {
          WS.toast(i18n.t('auth_disabled_toast'), 'success');
          window.dispatchEvent(new CustomEvent('ws:authchange', { detail: { enabled: false } }));
          if (data && data.warning) WS.addLog('warning', 'auth', data.warning);
          loadAuthInfo().then(render);
        })
        .catch(function (e) { WS.toast(errText(e), 'error'); });
    });
  }

  function logout() {
    WS.api('/api/auth/logout', { method: 'POST', allow401: true })
      .catch(function () { /* best effort */ })
      .finally(function () { location.replace(WS.url('unlock')); });
  }

  /* --------------------------------------------------------- diagnostics */
  async function loadDiag() {
    try {
      state.diag = await WS.api('/api/diagnostics', { timeoutMs: 12000 });
    } catch (e) {
      state.diag = null;
      state.loadError = e;
    }
  }

  function exportDiagnostics() {
    Promise.resolve(state.diag || WS.api('/api/diagnostics').catch(function () { return null; }))
      .then(function (diag) {
        const payload = {
          exported_at: new Date().toISOString(),
          diagnostics: diag,
          status: state.status,
          browser: {
            user_agent: navigator.userAgent,
            language: i18n.lang,
            theme: WS.theme.current(),
            screen: { width: window.screen.width, height: window.screen.height, dpr: window.devicePixelRatio },
            settings: WS.settings.get(),
            logs: WS.getLogs()
          }
        };
        WS.downloadText('webscreen-diagnostics-' + new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-') + '.json',
          JSON.stringify(payload, null, 2), 'application/json');
        WS.toast(i18n.t('diagnostics_exported'), 'success');
      });
  }

  /* -------------------------------------------------------------- render */
  function buildGeneral() {
    const s = settings();
    const sec = section('sec_general', null);
    sec.appendChild(row(i18n.t('theme'), i18n.t('appearance_desc'),
      segmented([
        { value: 'system', label: i18n.t('theme_system') },
        { value: 'light', label: i18n.t('theme_light') },
        { value: 'dark', label: i18n.t('theme_dark') }
      ], WS.theme.current(), function (value) { WS.theme.set(value); })));

    sec.appendChild(row(i18n.t('language'), i18n.t('language_desc'),
      selectInput([
        { value: 'zh', label: i18n.t('language_zh') },
        { value: 'en', label: i18n.t('language_en') }
      ], i18n.lang, function (value) { i18n.setLang(value); })));

    sec.appendChild(row(i18n.t('refresh_interval'), i18n.t('refresh_interval_desc'),
      selectInput([
        { value: '2000', label: i18n.t('seconds', { n: 2 }) },
        { value: '5000', label: i18n.t('seconds', { n: 5 }) },
        { value: '10000', label: i18n.t('seconds', { n: 10 }) },
        { value: '30000', label: i18n.t('seconds', { n: 30 }) }
      ], String(s.refreshInterval || 5000), function (value) { saveSettings({ refreshInterval: Number(value) }); })));

    sec.appendChild(row(i18n.t('density'), '',
      segmented([
        { value: 'comfortable', label: i18n.t('density_comfortable') },
        { value: 'compact', label: i18n.t('density_compact') }
      ], s.density || 'comfortable', function (value) {
        saveSettings({ density: value });
        document.body.classList.toggle('density-compact', value === 'compact');
      })));

    sec.appendChild(row(i18n.t('keep_awake'), i18n.t('wake_lock_unsupported'),
      switchInput(s.keepAwake !== false, function (value) { saveSettings({ keepAwake: value }); }, i18n.t('keep_awake'))));
    return sec;
  }

  function buildNetwork() {
    const sec = section('sec_network', 'network_info_desc');
    const diag = state.diag || {};
    const config = diag.config || {};
    const status = state.status || (diag.status || {});
    const dl = document.createElement('dl');
    dl.className = 'kv';
    function kv(label, value) {
      const dt = document.createElement('dt');
      dt.textContent = label;
      const dd = document.createElement('dd');
      dd.textContent = value === undefined || value === null || value === '' ? '—' : String(value);
      dl.appendChild(dt);
      dl.appendChild(dd);
    }
    kv(i18n.t('host_port'), (config.host || status.host || '—') + ':' + (config.port || status.port || '—'));
    kv(i18n.t('mode'), (config.mode || status.mode) === 'local-root' ? i18n.t('mode_local_root') : i18n.t('mode_nas'));
    kv(i18n.t('udp_range'), config.udp_port_range);
    kv(i18n.t('stun_servers'), Array.isArray(config.stun_servers) && config.stun_servers.length ? config.stun_servers.join(', ') : i18n.t('none'));
    kv(i18n.t('max_clients'), config.max_clients_per_device);
    kv(i18n.t('data_dir'), config.data_dir);
    sec.appendChild(dl);
    if (!state.diag && state.loadError) {
      sec.appendChild(WS.el('div', { class: 'field__hint', text: i18n.t('not_implemented') }));
    }
    return sec;
  }

  function buildSecurity() {
    const sec = section('sec_security', 'security_status_desc');
    const info = state.authInfo || {};
    const enabled = !!info.enabled;
    const bar = document.createElement('div');
    bar.className = 'info-bar ' + (enabled ? 'info-bar--success' : 'info-bar--warning');
    bar.innerHTML = WS.icon(enabled ? 'shield' : 'warning');
    const body = document.createElement('div');
    body.className = 'info-bar__body';
    body.appendChild(WS.el('div', { class: 'info-bar__title', text: i18n.t('security_status') + ': ' + (enabled ? i18n.t('auth_on') : i18n.t('auth_off')) }));
    body.appendChild(WS.el('div', { text: enabled ? i18n.t('security_status_desc') : i18n.t('disable_auth_warning') }));
    bar.appendChild(body);
    sec.appendChild(bar);

    const buttons = document.createElement('div');
    buttons.className = 'row row--wrap';
    buttons.style.margin = '10px 0';
    const setBtn = WS.el('button', { class: 'btn btn--primary', attrs: { type: 'button' }, text: enabled ? i18n.t('change_pin') : i18n.t('set_pin') });
    setBtn.addEventListener('click', openPinDialog);
    buttons.appendChild(setBtn);
    if (enabled) {
      const disableBtn = WS.el('button', { class: 'btn btn--danger', attrs: { type: 'button' }, text: i18n.t('disable_auth') });
      disableBtn.addEventListener('click', disablePin);
      buttons.appendChild(disableBtn);
    }
    const logoutBtn = WS.el('button', { class: 'btn', attrs: { type: 'button' }, text: i18n.t('logout') });
    logoutBtn.addEventListener('click', function () {
      WS.confirm({ title: i18n.t('logout'), message: i18n.t('logout_desc'), confirmLabel: i18n.t('logout') })
        .then(function (ok) { if (ok) logout(); });
    });
    buttons.appendChild(logoutBtn);
    sec.appendChild(buttons);
    sec.appendChild(WS.el('div', { class: 'field__hint', text: i18n.t('auth_change_hint') }));
    return sec;
  }

  function buildVideo() {
    const s = settings();
    const sec = section('sec_video', 'default_stream_desc');
    sec.appendChild(row(i18n.t('quality_tier'), i18n.t('quality_tier_desc'),
      selectInput([
        { value: 'auto', label: i18n.t('quality_auto') },
        { value: 'hd', label: i18n.t('quality_hd') },
        { value: 'smooth', label: i18n.t('quality_smooth') },
        { value: 'compat', label: i18n.t('quality_compat') }
      ], s.qualityTier || 'auto', function (value) { saveSettings({ qualityTier: value }); })));
    const bitratePresets = ['1000000', '2000000', '4000000', '8000000', '12000000', '16000000', '24000000'];
    const bitrateInput = numberInput(s.defaultBitrate, { min: '100000', step: '100000' }, function (value) { saveSettings({ defaultBitrate: value || '8000000' }); }, bitratePresets);
    sec.appendChild(row(i18n.t('default_bitrate'), i18n.t('preset_hint'), [bitrateInput, presetChips(bitrateInput, bitratePresets)]));
    const fpsPresets = ['15', '30', '45', '60', '90', '120'];
    const fpsInput = numberInput(s.defaultFps, { min: '1', max: '240' }, function (value) { saveSettings({ defaultFps: value || '60' }); }, fpsPresets);
    sec.appendChild(row(i18n.t('default_fps'), i18n.t('preset_hint'), [fpsInput, presetChips(fpsInput, fpsPresets)]));
    sec.appendChild(row(i18n.t('transport'), i18n.t('transport_desc'),
      selectInput([
        { value: 'auto', label: i18n.t('transport_auto') },
        { value: 'webrtc', label: i18n.t('transport_webrtc') },
        { value: 'websocket', label: i18n.t('transport_websocket') }
      ], s.transport || 'auto', function (value) { saveSettings({ transport: value }); })));
    sec.appendChild(row(i18n.t('default_codec'), '',
      selectInput([
        { value: 'h264', label: 'H.264' },
        { value: 'h265', label: 'H.265 / HEVC' }
      ], s.defaultCodec || 'h264', function (value) { saveSettings({ defaultCodec: value }); })));
    sec.appendChild(row(i18n.t('default_audio'), '',
      switchInput(s.defaultAudio !== false, function (value) { saveSettings({ defaultAudio: value }); })));
    sec.appendChild(row(i18n.t('low_latency'), i18n.t('low_latency_desc'),
      switchInput(s.lowLatency !== false, function (value) { saveSettings({ lowLatency: value }); })));
    sec.appendChild(row(i18n.t('compat_mode'), i18n.t('compat_mode_desc'),
      switchInput(!!s.compatMode, function (value) { saveSettings({ compatMode: value }); })));
    return sec;
  }

  function buildInput() {
    const s = settings();
    const sec = section('sec_input', 'scroll_sensitivity_desc');
    const value = document.createElement('span');
    value.className = 'mono';
    value.style.minWidth = '34px';
    value.textContent = String(s.scrollSensitivity || 1);
    const range = document.createElement('input');
    range.type = 'range';
    range.min = '0.2';
    range.max = '5';
    range.step = '0.1';
    range.value = String(s.scrollSensitivity || 1);
    range.style.width = '140px';
    range.addEventListener('input', function () {
      value.textContent = range.value;
      saveSettings({ scrollSensitivity: Number(range.value) });
    });
    sec.appendChild(row(i18n.t('scroll_sensitivity'), i18n.t('scroll_sensitivity_desc'), [range, value]));
    sec.appendChild(row(i18n.t('confirm_before_key'), '',
      switchInput(!!s.confirmPowerKey, function (v) { saveSettings({ confirmPowerKey: v }); })));
    return sec;
  }

  function buildDevices() {
    const sec = section('sec_devices', '');
    const configs = WS.storeGet('device_configs', {}) || {};
    const ignored = (WS.storeGet('ignored_devices', []) || []);
    const configCount = Object.keys(configs).length;
    sec.appendChild(row(i18n.t('device_configs'), i18n.t('device_configs_desc', { n: configCount }), (function () {
      const btn = WS.el('button', { class: 'btn btn--danger', attrs: { type: 'button' }, text: i18n.t('clear_device_configs') });
      btn.addEventListener('click', function () {
        WS.confirm({
          title: i18n.t('clear_device_configs'), message: i18n.t('clear_device_configs_confirm'),
          confirmLabel: i18n.t('delete'), danger: true
        }).then(function (ok) {
          if (!ok) return;
          WS.storeRemove('device_configs');
          WS.sessionRemove('device_configs_now');
          WS.toast(i18n.t('device_configs_cleared'), 'success');
          render();
        });
      });
      return btn;
    })()));
    sec.appendChild(row(i18n.t('ignored_devices'), i18n.t('ignored_devices_desc', { n: ignored.length }), (function () {
      const btn = WS.el('button', { class: 'btn', attrs: { type: 'button' }, text: i18n.t('clear_ignored') });
      btn.disabled = ignored.length === 0;
      btn.addEventListener('click', function () {
        WS.storeSet('ignored_devices', []);
        WS.toast(i18n.t('saved'), 'success');
        render();
      });
      return btn;
    })()));
    return sec;
  }

  function buildLogs() {
    const sec = section('sec_logs', 'log_settings_desc');
    sec.appendChild(row(i18n.t('export_diagnostics'), i18n.t('export_diagnostics_desc'), (function () {
      const btn = WS.el('button', { class: 'btn btn--primary', attrs: { type: 'button' }, text: i18n.t('download') });
      btn.addEventListener('click', exportDiagnostics);
      return btn;
    })()));
    sec.appendChild(row(i18n.t('logs'), i18n.t('log_settings_desc'), (function () {
      const wrap = document.createElement('div');
      wrap.className = 'row';
      const count = WS.getLogs().length;
      wrap.appendChild(WS.el('span', { class: 'field__hint', text: String(count) }));
      const copy = WS.el('button', { class: 'btn btn--sm', attrs: { type: 'button' }, text: i18n.t('copy_logs') });
      copy.addEventListener('click', async function () {
        const ok = await WS.copyText(WS.exportLogsText());
        WS.toast(ok ? i18n.t('logs_copied') : i18n.t('copy_failed'), ok ? 'success' : 'error');
      });
      const clear = WS.el('button', { class: 'btn btn--sm', attrs: { type: 'button' }, text: i18n.t('clear_logs') });
      clear.addEventListener('click', function () {
        WS.clearLogs();
        WS.toast(i18n.t('saved'), 'success');
        render();
      });
      wrap.appendChild(copy);
      wrap.appendChild(clear);
      return wrap;
    })()));
    return sec;
  }

  function buildAbout() {
    const sec = section('sec_about', 'about_desc');
    const diag = state.diag || {};
    const build = diag.build || {};
    const dl = document.createElement('dl');
    dl.className = 'kv';
    function kv(label, value) {
      const dt = document.createElement('dt');
      dt.textContent = label;
      const dd = document.createElement('dd');
      dd.textContent = value === undefined || value === null || value === '' ? '—' : String(value);
      dl.appendChild(dt);
      dl.appendChild(dd);
    }
    kv(i18n.t('version'), build.version || (state.status && state.status.version));
    kv(i18n.t('go_version'), build.go_version);
    kv(i18n.t('platform'), build.platform);
    kv(i18n.t('scrcpy_version'), build.scrcpy_version);
    kv(i18n.t('commit'), build.commit);
    kv(i18n.t('build_time'), build.build_time);
    kv(i18n.t('license'), 'AGPL-3.0');
    sec.appendChild(dl);
    return sec;
  }

  function render() {
    if (!state.mounted || !state.root) return;
    const root = state.root;
    WS.clear(root);
    const layout = document.createElement('div');
    layout.className = 'settings-layout';

    const nav = document.createElement('nav');
    nav.className = 'settings-nav';
    nav.setAttribute('aria-label', i18n.t('settings_title'));
    const sections = [
      { id: 'sec-general', label: i18n.t('sec_general'), icon: 'palette' },
      { id: 'sec-network', label: i18n.t('sec_network'), icon: 'network' },
      { id: 'sec-security', label: i18n.t('sec_security'), icon: 'shield' },
      { id: 'sec-video', label: i18n.t('sec_video'), icon: 'video' },
      { id: 'sec-input', label: i18n.t('sec_input'), icon: 'mouse' },
      { id: 'sec-devices', label: i18n.t('sec_devices'), icon: 'devices' },
      { id: 'sec-logs', label: i18n.t('sec_logs'), icon: 'terminal' },
      { id: 'sec-about', label: i18n.t('sec_about'), icon: 'info' }
    ];
    sections.forEach(function (item, index) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.innerHTML = WS.icon(item.icon);
      btn.appendChild(document.createTextNode(item.label));
      if (index === 0) btn.setAttribute('aria-current', 'true');
      btn.addEventListener('click', function () {
        nav.querySelectorAll('button').forEach(function (b) { b.removeAttribute('aria-current'); });
        btn.setAttribute('aria-current', 'true');
        const target = $(item.id);
        if (target) target.scrollIntoView({ behavior: 'smooth', block: 'start' });
      });
      nav.appendChild(btn);
    });

    const content = document.createElement('div');
    content.style.minWidth = '0';
    content.appendChild(buildGeneral());
    const network = buildNetwork();
    network.id = 'sec-network';
    content.appendChild(network);
    const security = buildSecurity();
    security.id = 'sec-security';
    content.appendChild(security);
    const video = buildVideo();
    video.id = 'sec-video';
    content.appendChild(video);
    const input = buildInput();
    input.id = 'sec-input';
    content.appendChild(input);
    const devices = buildDevices();
    devices.id = 'sec-devices';
    content.appendChild(devices);
    const logs = buildLogs();
    logs.id = 'sec-logs';
    content.appendChild(logs);
    const about = buildAbout();
    about.id = 'sec-about';
    content.appendChild(about);
    const general = content.firstChild;
    if (general) general.id = 'sec-general';

    const savedHint = document.createElement('div');
    savedHint.className = 'field__hint';
    savedHint.style.marginTop = '12px';
    savedHint.textContent = i18n.t('saved_locally') + (state.savedHint ? ' · ' + i18n.t('saved') : '');
    content.appendChild(savedHint);

    layout.appendChild(nav);
    layout.appendChild(content);
    root.appendChild(layout);

    if (settings().density === 'compact') document.body.classList.add('density-compact');
    else document.body.classList.remove('density-compact');
  }

  async function load() {
    await Promise.allSettled([loadAuthInfo(), loadDiag(), WS.api('/api/status').then(function (s) { state.status = s; }).catch(function () { /* ignore */ })]);
    render();
  }

  function mount(container) {
    state.mounted = true;
    state.root = container;
    render();
    load();
  }
  function unmount() {
    state.mounted = false;
    state.root = null;
  }
  function refresh() {
    if (!state.mounted) return;
    load();
  }

  window.WSSettings = { mount: mount, unmount: unmount, refresh: refresh, render: render };
})();
