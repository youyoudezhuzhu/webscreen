/* ==========================================================================
   WebScreen diagnostics.js — hash route #/diagnostics.
   Shows /api/status + /api/diagnostics, the browser-reported session stats
   (sessions[].client, fed by POST /api/session/stats every 2 s) and isolates
   faults into four categories: network / device / encoder / control channel.
   ========================================================================== */
(function () {
  'use strict';

  const WS = window.WS;
  const state = {
    mounted: false,
    data: null,
    status: null,
    error: null,
    loading: true,
    timer: null,
    paused: false,
    logLevel: 'all',
    logSource: 'all',
    logQuery: '',
    lastFrames: new Map(),
    lastControlEvents: new Map(),
    lastControlChangeAt: new Map(),
    lastFetchAt: 0
  };
  let dom = {};
  let root = null;

  function $(id) { return document.getElementById(id); }
  function setText(el, value) {
    if (!el) return;
    const next = String(value === undefined || value === null ? '' : value);
    if (el.textContent !== next) el.textContent = next;
  }
  function errText(err) {
    if (!err) return i18n.t('unknown_error');
    if (err.notImplemented) return i18n.t('not_implemented');
    return err.message || String(err);
  }
  function stateLabel(name) {
    const key = 'st_' + String(name || 'STOPPED');
    const label = i18n.t(key);
    return label === key ? String(name || '') : label;
  }
  function componentLabel(name) {
    const key = 'cs_' + String(name || 'UNKNOWN');
    const label = i18n.t(key);
    return label === key ? String(name || '') : label;
  }
  function metric(label, value, sub) {
    const box = document.createElement('div');
    box.className = 'metric';
    box.appendChild(WS.el('div', { class: 'metric__label', text: label }));
    box.appendChild(WS.el('div', { class: 'metric__value', text: value }));
    if (sub) box.appendChild(WS.el('div', { class: 'metric__sub', text: sub }));
    return box;
  }
  function kvRow(parent, label, value) {
    const dt = document.createElement('dt');
    dt.textContent = label;
    const dd = document.createElement('dd');
    dd.textContent = value === undefined || value === null || value === '' ? '—' : String(value);
    parent.appendChild(dt);
    parent.appendChild(dd);
  }
  function panel(titleKey, iconName, actions) {
    const el = document.createElement('section');
    el.className = 'panel';
    const head = document.createElement('div');
    head.className = 'panel__head';
    const title = document.createElement('div');
    title.className = 'panel__title';
    title.innerHTML = WS.icon(iconName || 'info');
    title.appendChild(document.createTextNode(i18n.t(titleKey)));
    head.appendChild(title);
    const act = document.createElement('div');
    act.className = 'panel__actions';
    (actions || []).forEach(function (a) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'btn btn--sm btn--subtle';
      if (a.icon) btn.innerHTML = WS.icon(a.icon);
      if (a.label) btn.appendChild(document.createTextNode(a.label));
      btn.addEventListener('click', a.onClick);
      act.appendChild(btn);
    });
    head.appendChild(act);
    const body = document.createElement('div');
    body.className = 'panel__body';
    el.appendChild(head);
    el.appendChild(body);
    return { el, body, head };
  }

  /* ------------------------------------------------------------- data */
  async function fetchData() {
    state.loading = true;
    try {
      let diag = null;
      try {
        diag = await WS.api('/api/diagnostics', { timeoutMs: 12000 });
      } catch (e) {
        if (!e || !e.notImplemented) throw e;
        diag = null;
      }
      if (diag && diag.status) {
        state.data = diag;
        state.status = diag.status;
        state.error = null;
      } else {
        const status = await WS.api('/api/status', { timeoutMs: 8000 });
        state.status = status;
        state.data = { status: status, build: {}, runtime: {}, config: {}, devices: [], pipelines: [], sessions: [], errors: [], transitions: [], adb_events: [] };
        state.error = null;
      }
      state.lastFetchAt = Date.now();
    } catch (e) {
      state.error = e;
      WS.addLog('warning', 'diagnostics', errText(e));
    } finally {
      state.loading = false;
      render();
    }
  }

  /* ---------------------------------------------------------- verdicts */
  function computeVerdicts(data) {
    const verdicts = [];
    const status = data.status || {};
    const components = status.components || [];
    const config = data.config || {};
    const devices = data.devices || [];
    const sessions = data.sessions || [];
    const pipelines = data.pipelines || [];
    const stallMs = Number(config.video_stall_threshold_ms) || 6000;
    const component = function (name) {
      return components.filter(function (c) { return c && c.name === name; })[0] || null;
    };
    const compFailed = function (names) {
      return names.some(function (name) {
        const c = component(name);
        return c && (c.state === 'FAILED' || c.state === 'DEGRADED');
      });
    };
    const network = { category: 'network', severity: 'ok', details: [] };
    const device = { category: 'device', severity: 'ok', details: [] };
    const encoder = { category: 'encoder', severity: 'ok', details: [] };
    const control = { category: 'control', severity: 'ok', details: [] };
    function worse(target, severity) {
      const rank = { ok: 0, warning: 1, danger: 2 };
      if (rank[severity] > rank[target.severity]) target.severity = severity;
    }

    sessions.forEach(function (s) {
      const c = s.client || {};
      if (s.connection_state === 'failed' || s.ice_state === 'failed') {
        worse(network, 'danger');
        network.details.push(i18n.t('connection_state') + ': ' + (s.connection_state || '—') + ' / ' + i18n.t('ice_state') + ': ' + (s.ice_state || '—'));
      } else if (s.connection_state === 'disconnected' || s.ice_state === 'disconnected') {
        worse(network, 'warning');
        network.details.push(i18n.t('connection_state') + ': ' + s.connection_state + ' / ' + i18n.t('ice_state') + ': ' + s.ice_state);
      }
      if (Number(c.packet_loss_percent) > 5) {
        worse(network, Number(c.packet_loss_percent) > 15 ? 'danger' : 'warning');
        network.details.push(i18n.t('packet_loss') + ': ' + WS.fmt.pct(c.packet_loss_percent));
      }
      if (Number(c.rtt_ms) > 250) {
        worse(network, Number(c.rtt_ms) > 600 ? 'danger' : 'warning');
        network.details.push(i18n.t('rtt') + ': ' + WS.fmt.ms(c.rtt_ms));
      }
      // Control channel: media is advancing but control events stopped.
      if (s.device_identifier) {
        const pl = pipelines.filter(function (p) { return p.device_identifier === s.device_identifier; })[0];
        const agent = pl && pl.agent;
        if (agent) {
          const frames = Number(agent.video_frames) || 0;
          const events = Number(agent.control_events) || 0;
          const prevFrames = state.lastFrames.get(s.device_identifier);
          const prevEvents = state.lastControlEvents.get(s.device_identifier);
          if (prevEvents !== undefined && events === prevEvents && prevFrames !== undefined && frames > prevFrames) {
            const since = state.lastControlChangeAt.get(s.device_identifier) || Date.now();
            if (!state.lastControlChangeAt.has(s.device_identifier)) state.lastControlChangeAt.set(s.device_identifier, Date.now());
            if (Date.now() - since > 15000) {
              worse(control, 'warning');
              control.details.push(i18n.t('pipeline_errors') + ': control_events=' + events);
            }
          } else {
            state.lastControlChangeAt.set(s.device_identifier, Date.now());
          }
          state.lastFrames.set(s.device_identifier, frames);
          state.lastControlEvents.set(s.device_identifier, events);
        }
      }
    });
    if (compFailed(['webrtc'])) { worse(network, 'danger'); network.details.push('component webrtc'); }

    if (!devices.length && Number(status.devices && status.devices.total) === 0) {
      worse(device, 'warning');
      device.details.push(i18n.t('no_devices'));
    }
    devices.forEach(function (d) {
      if (d.status === 'UNAUTHORIZED') { worse(device, 'warning'); device.details.push((d.name || d.serial) + ': ' + i18n.t('device_unauthorized')); }
      else if (d.status !== 'ONLINE') { worse(device, 'danger'); device.details.push((d.name || d.serial) + ': ' + (d.status || '—')); }
    });
    if (Number(status.devices && status.devices.total) > 0 && Number(status.devices.online) === 0) {
      worse(device, 'danger');
      device.details.push(i18n.t('devices_online') + ': 0');
    }
    if (compFailed(['adb', 'devices'])) { worse(device, 'danger'); device.details.push('component adb/devices'); }

    pipelines.forEach(function (p) {
      const agent = p.agent || {};
      if (!agent.alive) { worse(encoder, 'danger'); encoder.details.push((p.device_id || p.device_identifier) + ': ' + i18n.t('agent_state') + ' ' + i18n.t('cs_FAILED')); }
      if (Number(agent.video_age_ms) > stallMs) {
        worse(encoder, 'danger');
        encoder.details.push((p.device_id || p.device_identifier) + ': ' + i18n.t('pipeline_frame_age') + ' ' + WS.fmt.ms(agent.video_age_ms));
      }
      if (agent.last_error) { worse(encoder, 'warning'); encoder.details.push(String(agent.last_error)); }
      if (Number(agent.write_errors) > 0) { worse(encoder, 'warning'); encoder.details.push(i18n.t('pipeline_errors') + ': ' + agent.write_errors); }
      if (p.state && p.state !== 'OK') { worse(encoder, 'warning'); encoder.details.push((p.device_id || '') + ': ' + p.state); }
    });
    if (compFailed(['video', 'encoder', 'scrcpy'])) { worse(encoder, 'danger'); encoder.details.push('component video/encoder'); }

    if (compFailed(['control'])) { worse(control, 'danger'); control.details.push('component control'); }

    [network, device, encoder, control].forEach(function (v) { if (v.details.length) verdicts.push(v); });
    return verdicts;
  }

  function renderVerdicts(container) {
    WS.clear(container);
    const verdicts = computeVerdicts(state.data || {});
    if (!verdicts.length) {
      const ok = document.createElement('div');
      ok.className = 'verdict verdict--ok';
      ok.innerHTML = WS.icon('success', 'icon--18');
      const text = document.createElement('div');
      text.appendChild(WS.el('div', { class: 'verdict__title', text: i18n.t('verdict_ok') }));
      text.appendChild(WS.el('div', { class: 'verdict__desc', text: i18n.t('verdict_ok_desc') }));
      ok.appendChild(text);
      container.appendChild(ok);
      return;
    }
    const list = document.createElement('div');
    list.className = 'verdict-list';
    verdicts.forEach(function (v) {
      const box = document.createElement('div');
      box.className = 'verdict verdict--' + v.severity;
      box.innerHTML = WS.icon(v.severity === 'danger' ? 'error' : 'warning', 'icon--18');
      const text = document.createElement('div');
      const title = i18n.t('verdict_' + v.category);
      const descKey = 'verdict_' + v.category + '_desc';
      text.appendChild(WS.el('div', { class: 'verdict__title', text: title }));
      text.appendChild(WS.el('div', { class: 'verdict__desc', text: i18n.t(descKey) }));
      if (v.details.length) {
        const details = document.createElement('div');
        details.className = 'field__hint';
        details.style.marginTop = '3px';
        details.textContent = v.details.slice(0, 4).join(' · ');
        text.appendChild(details);
      }
      box.appendChild(text);
      list.appendChild(box);
    });
    container.appendChild(list);
  }

  /* ----------------------------------------------------------- sections */
  function renderService(container) {
    WS.clear(container);
    const status = (state.data && state.data.status) || {};
    const grid = document.createElement('div');
    grid.className = 'metric-grid';
    grid.appendChild(metric(i18n.t('service_state'), stateLabel(status.state), status.state_message || ''));
    grid.appendChild(metric(i18n.t('uptime'), WS.fmt.duration(status.uptime_seconds)));
    grid.appendChild(metric(i18n.t('version'), status.version || '—'));
    grid.appendChild(metric(i18n.t('mode'), status.mode === 'local-root' ? i18n.t('mode_local_root') : i18n.t('mode_nas')));
    grid.appendChild(metric(i18n.t('host_port'), (status.host || '—') + ':' + (status.port || '—')));
    grid.appendChild(metric(i18n.t('auth'), status.auth_enabled ? i18n.t('auth_on') : i18n.t('auth_off')));
    grid.appendChild(metric(i18n.t('recovery_attempts'), (status.recovery && status.recovery.attempts) || 0));
    container.appendChild(grid);

    if (status.warnings && status.warnings.length) {
      status.warnings.forEach(function (warning) {
        const bar = document.createElement('div');
        bar.className = 'info-bar info-bar--warning';
        bar.style.marginTop = '8px';
        bar.innerHTML = WS.icon('warning');
        bar.appendChild(WS.el('div', { class: 'info-bar__body', text: warning }));
        container.appendChild(bar);
      });
    }
    if (status.last_error) {
      const bar = document.createElement('div');
      bar.className = 'info-bar info-bar--danger';
      bar.style.marginTop = '8px';
      bar.innerHTML = WS.icon('error');
      const body = document.createElement('div');
      body.className = 'info-bar__body';
      body.appendChild(WS.el('div', { class: 'info-bar__title', text: i18n.t('last_error') + ': ' + (status.last_error.component || '') }));
      body.appendChild(WS.el('div', { text: (status.last_error.message || '') + ' (' + (status.last_error.count || 1) + ')' }));
      bar.appendChild(body);
      container.appendChild(bar);
    }

    const comps = status.components || [];
    if (comps.length) {
      const tableWrap = document.createElement('div');
      tableWrap.className = 'table-wrap';
      tableWrap.style.marginTop = '10px';
      const table = document.createElement('table');
      table.className = 'data-table';
      const thead = document.createElement('thead');
      const hr = document.createElement('tr');
      ['component', 'component_state', 'component_message', 'component_age', 'component_failures'].forEach(function (key) {
        hr.appendChild(WS.el('th', { text: i18n.t(key) }));
      });
      thead.appendChild(hr);
      table.appendChild(thead);
      const tbody = document.createElement('tbody');
      comps.forEach(function (c) {
        const tr = document.createElement('tr');
        tr.appendChild(WS.el('td', { text: c.name || '' }));
        const st = WS.el('td');
        st.appendChild(WS.el('span', {
          class: 'badge ' + (c.state === 'OK' ? 'badge--success' : c.state === 'FAILED' ? 'badge--danger' : c.state === 'DEGRADED' ? 'badge--warning' : ''),
          text: componentLabel(c.state)
        }));
        tr.appendChild(st);
        tr.appendChild(WS.el('td', { text: c.message || '' }));
        tr.appendChild(WS.el('td', { text: c.age_ms !== undefined ? WS.fmt.ms(c.age_ms) : '—' }));
        tr.appendChild(WS.el('td', { text: c.fail_count !== undefined ? String(c.fail_count) : '0' }));
        tbody.appendChild(tr);
      });
      table.appendChild(tbody);
      tableWrap.appendChild(table);
      container.appendChild(tableWrap);
    }
  }

  function renderSessions(container) {
    WS.clear(container);
    const sessions = (state.data && state.data.sessions) || [];
    if (!sessions.length) {
      container.appendChild(WS.el('div', { class: 'field__hint', text: i18n.t('no_session') }));
      return;
    }
    const tableWrap = document.createElement('div');
    tableWrap.className = 'table-wrap';
    const table = document.createElement('table');
    table.className = 'data-table';
    const headers = ['pipeline_device', 'connection_state', 'ice_state', 'rtt', 'packet_loss', 'fps', 'bitrate', 'video_resolution', 'audio_bitrate', 'stats_updated'];
    const thead = document.createElement('thead');
    const hr = document.createElement('tr');
    headers.forEach(function (k) { hr.appendChild(WS.el('th', { text: i18n.t(k) })); });
    hr.appendChild(WS.el('th', { text: '' }));
    thead.appendChild(hr);
    table.appendChild(thead);
    const tbody = document.createElement('tbody');
    sessions.forEach(function (s) {
      const c = s.client || {};
      const tr = document.createElement('tr');
      tr.appendChild(WS.el('td', { text: s.device_id || s.device_identifier || '' }));
      tr.appendChild(WS.el('td', { text: s.connection_state || '—' }));
      tr.appendChild(WS.el('td', { text: s.ice_state || '—' }));
      tr.appendChild(WS.el('td', { text: c.rtt_ms !== undefined ? WS.fmt.ms(c.rtt_ms) : '—' }));
      tr.appendChild(WS.el('td', { text: c.packet_loss_percent !== undefined ? WS.fmt.pct(c.packet_loss_percent) : '—' }));
      tr.appendChild(WS.el('td', { text: c.fps !== undefined ? WS.fmt.number(c.fps, 0) : '—' }));
      tr.appendChild(WS.el('td', { text: c.bitrate_kbps ? WS.fmt.bitrate(c.bitrate_kbps) : '—' }));
      tr.appendChild(WS.el('td', { text: c.video_width && c.video_height ? c.video_width + '×' + c.video_height : '—' }));
      tr.appendChild(WS.el('td', { text: c.audio_bitrate_kbps ? WS.fmt.bitrate(c.audio_bitrate_kbps) : '—' }));
      tr.appendChild(WS.el('td', { text: c.updated_at ? WS.fmt.time(c.updated_at, { seconds: true }) : i18n.t('stats_not_posted') }));
      const actions = WS.el('td');
      if (s.device_identifier) {
        const btn = WS.el('button', { class: 'btn btn--sm btn--subtle', attrs: { type: 'button' }, text: i18n.t('keyframe') });
        btn.addEventListener('click', function () {
          WS.api('/api/session/keyframe', { method: 'POST', body: { device_identifier: s.device_identifier } })
            .then(function () { WS.toast(i18n.t('keyframe_ok'), 'success'); })
            .catch(function (e) { WS.toast(errText(e), 'error'); });
        });
        actions.appendChild(btn);
      }
      tr.appendChild(actions);
      tbody.appendChild(tr);
    });
    table.appendChild(tbody);
    tableWrap.appendChild(table);
    container.appendChild(tableWrap);
    const note = WS.el('div', { class: 'field__hint', text: i18n.t('stats_note') });
    note.style.marginTop = '6px';
    container.appendChild(note);
  }

  function renderPipelines(container) {
    WS.clear(container);
    const pipelines = (state.data && state.data.pipelines) || [];
    if (!pipelines.length) {
      container.appendChild(WS.el('div', { class: 'field__hint', text: i18n.t('pipeline_na') }));
      return;
    }
    const tableWrap = document.createElement('div');
    tableWrap.className = 'table-wrap';
    const table = document.createElement('table');
    table.className = 'data-table';
    const headers = ['pipeline_device', 'pipeline_state', 'pipeline_codec', 'pipeline_subscribers', 'pipeline_frames', 'pipeline_frame_age', 'pipeline_rebuilds', 'pipeline_errors', 'agent_state'];
    const thead = document.createElement('thead');
    const hr = document.createElement('tr');
    headers.forEach(function (k) { hr.appendChild(WS.el('th', { text: i18n.t(k) })); });
    thead.appendChild(hr);
    table.appendChild(thead);
    const tbody = document.createElement('tbody');
    pipelines.forEach(function (p) {
      const a = p.agent || {};
      const tr = document.createElement('tr');
      tr.appendChild(WS.el('td', { text: p.device_id || p.device_identifier || '' }));
      tr.appendChild(WS.el('td', { text: p.state || '—' }));
      tr.appendChild(WS.el('td', { text: p.codec_key || '—' }));
      tr.appendChild(WS.el('td', { text: String(p.subscribers === undefined ? '—' : p.subscribers) }));
      tr.appendChild(WS.el('td', { text: a.video_frames !== undefined ? String(a.video_frames) : '—' }));
      tr.appendChild(WS.el('td', { text: a.video_age_ms !== undefined ? WS.fmt.ms(a.video_age_ms) : '—' }));
      tr.appendChild(WS.el('td', { text: String(p.rebuild_count || 0) }));
      tr.appendChild(WS.el('td', { text: String(a.write_errors || 0) }));
      const st = WS.el('td');
      st.appendChild(WS.el('span', { class: 'badge ' + (a.alive ? 'badge--success' : 'badge--danger'), text: a.alive ? i18n.t('cs_OK') : i18n.t('cs_FAILED') }));
      tr.appendChild(st);
      tbody.appendChild(tr);
    });
    table.appendChild(tbody);
    tableWrap.appendChild(table);
    container.appendChild(tableWrap);
  }

  function renderMeta(container) {
    WS.clear(container);
    const d = state.data || {};
    const build = d.build || {};
    const runtime = d.runtime || {};
    const config = d.config || {};
    const grid = document.createElement('div');
    grid.className = 'metric-grid';
    grid.appendChild(metric(i18n.t('version'), build.version || '—'));
    grid.appendChild(metric(i18n.t('go_version'), build.go_version || runtime.go_version || '—'));
    grid.appendChild(metric(i18n.t('platform'), build.platform || runtime.platform || '—'));
    grid.appendChild(metric(i18n.t('scrcpy_version'), build.scrcpy_version || '—'));
    grid.appendChild(metric(i18n.t('commit'), build.commit || '—'));
    grid.appendChild(metric(i18n.t('build_time'), build.build_time || '—'));
    grid.appendChild(metric(i18n.t('goroutines'), runtime.goroutines !== undefined ? String(runtime.goroutines) : '—'));
    grid.appendChild(metric(i18n.t('heap'), runtime.heap_alloc_mb !== undefined ? runtime.heap_alloc_mb + ' MB' : '—'));
    grid.appendChild(metric(i18n.t('num_gc'), runtime.num_gc !== undefined ? String(runtime.num_gc) : '—'));
    grid.appendChild(metric(i18n.t('num_cpu'), runtime.num_cpu !== undefined ? String(runtime.num_cpu) : '—'));
    container.appendChild(grid);

    const dl = document.createElement('dl');
    dl.className = 'kv';
    dl.style.marginTop = '10px';
    kvRow(dl, i18n.t('state'), stateLabel((d.status && d.status.state) || ''));
    kvRow(dl, i18n.t('host_port'), (config.host || '—') + ':' + (config.port || '—'));
    kvRow(dl, i18n.t('data_dir'), config.data_dir);
    kvRow(dl, i18n.t('home_dir'), config.home);
    kvRow(dl, i18n.t('udp_range'), config.udp_port_range);
    kvRow(dl, i18n.t('stun_servers'), Array.isArray(config.stun_servers) ? config.stun_servers.join(', ') : '—');
    kvRow(dl, i18n.t('max_clients'), config.max_clients_per_device);
    kvRow(dl, i18n.t('stall_threshold'), config.video_stall_threshold_ms !== undefined ? WS.fmt.ms(config.video_stall_threshold_ms) : '—');
    container.appendChild(dl);
  }

  /* ---------------------------------------------------------------- logs */
  function buildLogEntries() {
    const d = state.data || {};
    const entries = [];
    (d.errors || []).forEach(function (e) {
      entries.push({
        time: e.time || e.last_time,
        level: 'error',
        source: 'error',
        message: (e.component ? '[' + e.component + '] ' : '') + (e.message || '') + (e.count > 1 ? ' ×' + e.count : '')
      });
    });
    (d.transitions || []).forEach(function (t) {
      entries.push({
        time: t.time, level: 'info', source: 'state',
        message: (t.from || '?') + ' → ' + (t.to || '?') + (t.reason ? ' · ' + t.reason : '')
      });
    });
    (d.adb_events || []).forEach(function (e) {
      entries.push({
        time: e.time,
        level: e.level === 'error' ? 'error' : e.level === 'warn' || e.level === 'warning' ? 'warning' : 'info',
        source: 'adb', message: e.message || ''
      });
    });
    WS.getLogs().forEach(function (l) {
      entries.push({ time: l.time, level: l.level, source: 'browser/' + l.source, message: l.message });
    });
    const status = d.status || {};
    (status.warnings || []).forEach(function (w) {
      entries.push({ time: new Date().toISOString(), level: 'warning', source: 'warning', message: w });
    });
    entries.sort(function (a, b) {
      const at = Date.parse(a.time || '') || 0;
      const bt = Date.parse(b.time || '') || 0;
      return bt - at;
    });
    return entries;
  }

  function filteredLogs() {
    return buildLogEntries().filter(function (entry) {
      if (state.logLevel !== 'all') {
        const level = entry.level === 'warn' ? 'warning' : entry.level;
        if (level !== state.logLevel) return false;
      }
      if (state.logSource !== 'all') {
        if (state.logSource === 'browser') {
          if (entry.source.indexOf('browser/') !== 0) return false;
        } else if (entry.source !== state.logSource) return false;
      }
      if (state.logQuery) {
        const q = state.logQuery.toLowerCase();
        if ((entry.message || '').toLowerCase().indexOf(q) < 0 &&
          (entry.source || '').toLowerCase().indexOf(q) < 0) return false;
      }
      return true;
    });
  }

  function renderLogs(container) {
    WS.clear(container);
    const entries = filteredLogs();
    if (!entries.length) {
      container.appendChild(WS.el('div', { class: 'log-empty', text: i18n.t('no_events') }));
      return;
    }
    entries.slice(0, 300).forEach(function (entry) {
      const line = document.createElement('div');
      line.className = 'log-line' + (entry.level === 'error' ? ' log-line--error'
        : entry.level === 'warn' || entry.level === 'warning' ? ' log-line--warning' : '');
      line.appendChild(WS.el('span', { class: 'log-line__time', text: WS.fmt.time(entry.time, { short: true }) }));
      line.appendChild(WS.el('span', { class: 'log-line__src', text: entry.source }));
      line.appendChild(WS.el('span', { class: 'log-line__msg', text: entry.message }));
      container.appendChild(line);
    });
  }

  /* -------------------------------------------------------------- render */
  function render() {
    if (!state.mounted || !root) return;
    if (state.loading && !state.data) {
      WS.clear(dom.verdictBody);
      dom.verdictBody.appendChild(WS.el('div', { class: 'row', text: i18n.t('loading') }));
      return;
    }
    if (state.error && !state.data) {
      WS.clear(dom.verdictBody);
      const bar = document.createElement('div');
      bar.className = 'info-bar info-bar--danger';
      bar.innerHTML = WS.icon('error');
      const body = document.createElement('div');
      body.className = 'info-bar__body';
      body.appendChild(WS.el('div', { class: 'info-bar__title', text: i18n.t('refresh_failed') }));
      body.appendChild(WS.el('div', { text: errText(state.error) }));
      bar.appendChild(body);
      const btn = WS.el('button', { class: 'btn btn--sm', attrs: { type: 'button' }, text: i18n.t('retry') });
      btn.addEventListener('click', fetchData);
      bar.appendChild(btn);
      dom.verdictBody.appendChild(bar);
      return;
    }
    renderVerdicts(dom.verdictBody);
    renderService(dom.serviceBody);
    renderSessions(dom.sessionsBody);
    renderPipelines(dom.pipelinesBody);
    renderMeta(dom.metaBody);
    renderLogs(dom.logsBody);
    setText(dom.updatedAt, WS.fmt.time(new Date(state.lastFetchAt || Date.now()), { seconds: true }));
  }

  /* ------------------------------------------------------------- mount */
  function build() {
    WS.clear(root);
    const wrap = document.createElement('div');

    const topGrid = document.createElement('div');
    topGrid.className = 'diag-grid';
    const verdictPanel = panel('verdict', 'shield');
    dom.verdictBody = verdictPanel.body;
    topGrid.appendChild(verdictPanel.el);
    const servicePanel = panel('service_health', 'pulse');
    dom.serviceBody = servicePanel.body;
    topGrid.appendChild(servicePanel.el);
    wrap.appendChild(topGrid);

    const midGrid = document.createElement('div');
    midGrid.className = 'diag-grid';
    const sessionsPanel = panel('server_stats', 'link');
    dom.sessionsBody = sessionsPanel.body;
    midGrid.appendChild(sessionsPanel.el);
    const pipelinesPanel = panel('pipelines', 'video');
    dom.pipelinesBody = pipelinesPanel.body;
    midGrid.appendChild(pipelinesPanel.el);
    wrap.appendChild(midGrid);

    const logsPanel = panel('logs', 'terminal', [
      {
        label: i18n.t('paused'), icon: 'pause', onClick: function (ev) {
          state.paused = !state.paused;
          ev.target.closest('button').textContent = i18n.t(state.paused ? 'resumed' : 'paused');
          if (!state.paused) fetchData();
          schedule();
        }
      },
      {
        icon: 'copy', label: i18n.t('copy_logs'), onClick: async function () {
          const ok = await WS.copyText(filteredLogs().map(function (e) {
            return (e.time || '') + ' [' + e.level + '] [' + e.source + '] ' + e.message;
          }).join('\n'));
          WS.toast(ok ? i18n.t('logs_copied') : i18n.t('copy_failed'), ok ? 'success' : 'error');
        }
      },
      {
        icon: 'download', label: i18n.t('export_logs'), onClick: function () {
          const text = filteredLogs().map(function (e) {
            return (e.time || '') + ' [' + e.level + '] [' + e.source + '] ' + e.message;
          }).join('\n');
          WS.downloadText('webscreen-diagnostics-' + Date.now() + '.log', text);
          WS.toast(i18n.t('logs_exported'), 'success');
        }
      },
      {
        icon: 'trash', label: i18n.t('clear_logs'), onClick: function () {
          WS.clearLogs();
          renderLogs(dom.logsBody);
        }
      }
    ]);
    // Filters live in the logs header so they survive body re-renders.
    const filterWrap = document.createElement('div');
    filterWrap.className = 'row row--wrap';
    filterWrap.style.marginBottom = '8px';
    const levelSelect = document.createElement('select');
    levelSelect.className = 'select';
    levelSelect.style.width = 'auto';
    [['all', 'log_all'], ['info', 'log_info'], ['warning', 'log_warning'], ['error', 'log_error']].forEach(function (pair) {
      levelSelect.appendChild(WS.el('option', { attrs: { value: pair[0] }, text: i18n.t(pair[1]) }));
    });
    levelSelect.addEventListener('change', function () { state.logLevel = levelSelect.value; renderLogs(dom.logsBody); });
    const sourceSelect = document.createElement('select');
    sourceSelect.className = 'select';
    sourceSelect.style.width = 'auto';
    [['all', 'log_all'], ['adb', 'adb_events'], ['state', 'event_transitions'], ['error', 'last_error'], ['browser', 'logs']].forEach(function (pair) {
      sourceSelect.appendChild(WS.el('option', { attrs: { value: pair[0] }, text: i18n.t(pair[1]) }));
    });
    sourceSelect.addEventListener('change', function () { state.logSource = sourceSelect.value; renderLogs(dom.logsBody); });
    const search = WS.el('input', { class: 'input', attrs: { type: 'search', placeholder: i18n.t('log_filter') } });
    search.style.width = '180px';
    search.addEventListener('input', WS.debounce(function () { state.logQuery = search.value.trim(); renderLogs(dom.logsBody); }, 150));
    const clearBrowser = WS.el('button', { class: 'btn btn--sm', attrs: { type: 'button' }, text: i18n.t('clear_logs') });
    clearBrowser.addEventListener('click', function () { WS.clearLogs(); renderLogs(dom.logsBody); });
    filterWrap.appendChild(levelSelect);
    filterWrap.appendChild(sourceSelect);
    filterWrap.appendChild(search);
    filterWrap.appendChild(clearBrowser);
    logsPanel.body.parentNode.insertBefore(filterWrap, logsPanel.body);
    dom.logsBody = logsPanel.body;
    dom.logsBody.className = 'log-view';
    wrap.appendChild(logsPanel.el);

    const metaPanel = panel('build_info', 'info');
    dom.metaBody = metaPanel.body;
    wrap.appendChild(metaPanel.el);

    const foot = document.createElement('div');
    foot.className = 'row';
    foot.style.marginTop = '10px';
    foot.appendChild(WS.el('span', { class: 'field__hint', text: i18n.t('stats_note') }));
    const updated = WS.el('span', { class: 'field__hint', text: '' });
    updated.style.marginLeft = 'auto';
    dom.updatedAt = updated;
    foot.appendChild(updated);
    wrap.appendChild(foot);

    root.appendChild(wrap);
    void topGrid;
  }

  /* ------------------------------------------------------------- timer */
  function schedule() {
    if (state.timer) { clearTimeout(state.timer); state.timer = null; }
    if (!state.mounted || state.paused) return;
    const delay = document.visibilityState === 'hidden' ? 10000 : 3000;
    state.timer = setTimeout(async function () {
      if (!state.mounted || state.paused) return;
      await fetchData();
      schedule();
    }, delay);
  }

  function mount(container) {
    root = container;
    if (!root) return;
    state.mounted = true;
    state.paused = false;
    dom = {};
    build();
    fetchData().then(schedule);
    const onVisibility = function () {
      schedule();
      if (document.visibilityState === 'visible') fetchData();
    };
    state.onVisibility = onVisibility;
    document.addEventListener('visibilitychange', onVisibility);
  }

  function unmount() {
    state.mounted = false;
    if (state.timer) { clearTimeout(state.timer); state.timer = null; }
    if (state.onVisibility) {
      document.removeEventListener('visibilitychange', state.onVisibility);
      state.onVisibility = null;
    }
  }

  function refresh() {
    if (!state.mounted) return;
    fetchData().then(schedule);
  }

  window.WSDiagnostics = { mount: mount, unmount: unmount, refresh: refresh };
})();
