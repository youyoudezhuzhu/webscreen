/* ==========================================================================
   WebScreen core.js — shared runtime (no framework, no external dependency)
   - safe DOM helpers (textContent only for untrusted data)
   - fetch wrapper with auth/501 handling, timeout and structured errors
   - toast / dialog / theme / storage / log bus / formatting
   Loaded by console.html, screen.html and unlock.html.
   ========================================================================== */
(function () {
  'use strict';

  /* ------------------------------------------------------------------ DOM */
  function $(sel, root) { return (root || document).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }

  /**
   * el('div', {class:'x', text:'...', attrs:{...}, on:{click:fn}}, child1, child2)
   * `text` and text children always become text nodes, never HTML.
   */
  function el(tag, opts) {
    const node = document.createElement(tag);
    opts = opts || {};
    if (opts.class) node.className = opts.class;
    if (opts.text !== undefined && opts.text !== null) node.textContent = String(opts.text);
    if (opts.attrs) {
      Object.keys(opts.attrs).forEach(function (k) {
        const v = opts.attrs[k];
        if (v === undefined || v === null || v === false) return;
        node.setAttribute(k, v === true ? '' : String(v));
      });
    }
    if (opts.style) {
      Object.keys(opts.style).forEach(function (k) { node.style[k] = opts.style[k]; });
    }
    if (opts.on) {
      Object.keys(opts.on).forEach(function (ev) { node.addEventListener(ev, opts.on[ev]); });
    }
    for (let i = 2; i < arguments.length; i++) {
      const child = arguments[i];
      if (child === null || child === undefined || child === false) continue;
      if (Array.isArray(child)) {
        child.forEach(function (c) { if (c !== null && c !== undefined && c !== false) append(node, c); });
      } else {
        append(node, child);
      }
    }
    return node;
  }

  function append(parent, child) {
    parent.appendChild(child instanceof Node ? child : document.createTextNode(String(child)));
  }

  /** Build an SVG icon from the local sprite. `name` is an internal constant. */
  function icon(name, cls) {
    const safe = String(name || '').replace(/[^a-z0-9-]/gi, '');
    return '<svg class="icon' + (cls ? ' ' + cls : '') + '" aria-hidden="true" focusable="false">' +
      '<use href="static/icons.svg#i-' + safe + '"></use></svg>';
  }

  /** Replace an element's content with a sprite icon + safe label text. */
  function fillIcon(node, name, label) {
    node.innerHTML = icon(name);
    if (label !== undefined) node.appendChild(document.createTextNode(String(label)));
    return node;
  }

  function clear(node) { while (node && node.firstChild) node.removeChild(node.firstChild); }

  function uid(prefix) {
    return (prefix || 'id') + '-' + Math.random().toString(36).slice(2, 9);
  }

  function debounce(fn, ms) {
    let t = null;
    return function () {
      const args = arguments, self = this;
      if (t) clearTimeout(t);
      t = setTimeout(function () { t = null; fn.apply(self, args); }, ms || 0);
    };
  }

  function clamp(v, lo, hi) { return v < lo ? lo : v > hi ? hi : v; }

  /* -------------------------------------------------------------- storage */
  const PREFIX = 'webscreen_';
  function storeGet(key, fallback) {
    try {
      const raw = localStorage.getItem(PREFIX + key);
      if (raw === null) return fallback;
      return JSON.parse(raw);
    } catch (e) { return fallback; }
  }
  function storeSet(key, value) {
    try { localStorage.setItem(PREFIX + key, JSON.stringify(value)); return true; }
    catch (e) { return false; }
  }
  function storeRemove(key) {
    try { localStorage.removeItem(PREFIX + key); } catch (e) { /* ignore */ }
  }
  function sessionGet(key, fallback) {
    try {
      const raw = sessionStorage.getItem(PREFIX + key);
      if (raw === null) return fallback;
      return JSON.parse(raw);
    } catch (e) { return fallback; }
  }
  function sessionSet(key, value) {
    try { sessionStorage.setItem(PREFIX + key, JSON.stringify(value)); return true; }
    catch (e) { return false; }
  }
  function sessionRemove(key) {
    try { sessionStorage.removeItem(PREFIX + key); } catch (e) { /* ignore */ }
  }

  /* ------------------------------------------------------- base path --- */
  // The app can be served at the server root (direct LAN access) or below
  // /app/<appname>/ when reached through the fnOS unified gateway (FN Connect).
  // The server injects window.__WS_BASE__ and a matching <base href>.
  const BASE = (function () {
    const b = (typeof window.__WS_BASE__ === 'string' && window.__WS_BASE__) ? window.__WS_BASE__ : '/';
    return b.charAt(b.length - 1) === '/' ? b : b + '/';
  })();
  function url(path) {
    if (!path) return BASE;
    const p = String(path);
    if (/^(?:[a-z][a-z0-9+.-]*:)?\/\//i.test(p) || p.indexOf('data:') === 0 || p.indexOf('blob:') === 0) return p;
    return BASE + p.replace(/^\/+/, '');
  }

  /* --------------------------------------------------------- settings */
  const DEFAULT_SETTINGS = {
    refreshInterval: 5000,
    density: 'comfortable',
    scrollSensitivity: 1,
    confirmPowerKey: false,
    lowLatency: true,
    compatMode: false,
    keepAwake: true,
    autoHideToolbars: true,
    showHud: true,
    defaultBitrate: '8000000',
    defaultFps: '60',
    defaultCodec: 'h264',
    defaultAudio: true,
    transport: 'auto',
    fabSide: 'right',
    fabTopPct: 0.5
  };
  function getSettings() {
    const stored = storeGet('settings', {});
    return Object.assign({}, DEFAULT_SETTINGS, (stored && typeof stored === 'object') ? stored : {});
  }
  function setSettings(patch) {
    const next = Object.assign({}, getSettings(), patch || {});
    storeSet('settings', next);
    return next;
  }

  /* ------------------------------------------------------------ theme */
  const themeListeners = [];
  function systemTheme() {
    return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
  }
  function currentThemeMode() {
    const mode = storeGet('theme', 'system');
    return mode === 'light' || mode === 'dark' || mode === 'system' ? mode : 'system';
  }
  function applyTheme(mode) {
    const resolved = mode === 'system' ? systemTheme() : mode;
    document.documentElement.setAttribute('data-theme', resolved);
    document.documentElement.setAttribute('data-theme-mode', mode);
    const meta = document.querySelector('meta[name="theme-color"]');
    if (meta) meta.setAttribute('content', resolved === 'dark' ? '#17181c' : '#eef0f4');
    themeListeners.forEach(function (fn) { try { fn(resolved, mode); } catch (e) { /* ignore */ } });
  }
  function setTheme(mode) {
    if (mode !== 'light' && mode !== 'dark' && mode !== 'system') return;
    storeSet('theme', mode);
    applyTheme(mode);
    window.dispatchEvent(new CustomEvent('ws:themechange', { detail: { mode: mode } }));
  }
  function onThemeChange(fn) { themeListeners.push(fn); }

  if (window.matchMedia) {
    try {
      window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', function () {
        if (currentThemeMode() === 'system') applyTheme('system');
      });
    } catch (e) { /* older browsers */ }
  }
  applyTheme(currentThemeMode());

  /* ------------------------------------------------------------ HTTP API */
  function ApiError(message, status, body) {
    this.name = 'ApiError';
    this.message = message || ('HTTP ' + status);
    this.status = status || 0;
    this.body = body || null;
    this.notImplemented = this.status === 501;
  }
  ApiError.prototype = Object.create(Error.prototype);
  ApiError.prototype.constructor = ApiError;

  let authRedirecting = false;
  function redirectToUnlock() {
    if (authRedirecting) return;
    authRedirecting = true;
    const next = encodeURIComponent(location.pathname + location.search);
    location.replace(url('unlock') + '?next=' + next);
  }

  /**
   * api('/api/status') -> parsed JSON.
   * opts: {method, body(object|FormData), headers, timeoutMs, allow401, raw}
   * Throws ApiError. 501 is NOT fatal by default: callers may inspect
   * err.notImplemented and degrade gracefully.
   */
  async function api(path, opts) {
    opts = opts || {};
    path = url(path);
    const controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
    const timeoutMs = opts.timeoutMs || 20000;
    let timer = null;
    if (controller) timer = setTimeout(function () { controller.abort(); }, timeoutMs);

    const headers = Object.assign({ 'Accept': 'application/json' }, opts.headers || {});
    let body = opts.body;
    if (body !== undefined && body !== null && !(body instanceof FormData) && typeof body !== 'string') {
      headers['Content-Type'] = 'application/json';
      body = JSON.stringify(body);
    }

    let res;
    try {
      res = await fetch(path, {
        method: opts.method || (body !== undefined ? 'POST' : 'GET'),
        headers: headers,
        body: body,
        credentials: 'same-origin',
        signal: controller ? controller.signal : undefined,
        cache: 'no-store'
      });
    } catch (e) {
      if (timer) clearTimeout(timer);
      if (e && e.name === 'AbortError') throw new ApiError(i18n.t('timeout'), 0);
      throw new ApiError((e && e.message) || i18n.t('network_error'), 0);
    } finally {
      if (timer) clearTimeout(timer);
    }

    if (res.status === 401) {
      if (!opts.allow401) redirectToUnlock();
      throw new ApiError(i18n.t('unauthorized'), 401);
    }

    if (opts.raw) return res;

    const contentType = res.headers.get('content-type') || '';
    let payload = null;
    if (contentType.indexOf('application/json') >= 0) {
      try { payload = await res.json(); } catch (e) { payload = null; }
    } else {
      const text = await res.text().catch(function () { return ''; });
      payload = text ? { error: text.slice(0, 300) } : null;
    }

    if (!res.ok) {
      const msg = (payload && (payload.error || payload.message)) || ('HTTP ' + res.status);
      throw new ApiError(msg, res.status, payload);
    }
    return payload;
  }

  async function apiBlob(path, opts) {
    opts = Object.assign({ raw: true, method: 'POST' }, opts || {});
    const res = await api(path, opts);
    if (!res.ok) {
      const text = await res.text().catch(function () { return ''; });
      let msg = 'HTTP ' + res.status;
      try { const j = JSON.parse(text); msg = j.error || j.message || msg; } catch (e) { /* not json */ }
      throw new ApiError(msg, res.status);
    }
    return res.blob();
  }

  /* --------------------------------------------------------------- toast */
  let toastRoot = null;
  function ensureToastRoot() {
    if (!toastRoot) {
      toastRoot = el('div', { class: 'toast-container', attrs: { id: 'toast-container', role: 'status', 'aria-live': 'polite' } });
      document.body.appendChild(toastRoot);
    }
    return toastRoot;
  }

  /**
   * combo(input, options) — wrap an input with a dropdown of presets.
   * The user can pick a preset or keep typing a custom value; clicking ▾ expands
   * the list. options: [{ value: '...', label: '...' }]
   */
  function combo(input, options) {
    const wrap = document.createElement('div');
    wrap.className = 'combo';
    wrap.appendChild(input);
    const toggle = document.createElement('button');
    toggle.type = 'button';
    toggle.className = 'combo__toggle';
    toggle.setAttribute('aria-label', 'presets');
    toggle.textContent = '▾';
    const menu = document.createElement('div');
    menu.className = 'combo__menu';
    menu.hidden = true;
    (options || []).forEach(function (o) {
      const item = document.createElement('button');
      item.type = 'button';
      item.className = 'combo__item';
      item.textContent = String(o.label === undefined ? o.value : o.label);
      item.addEventListener('click', function () {
        input.value = String(o.value);
        menu.hidden = true;
        wrap.classList.remove('is-open');
        input.dispatchEvent(new Event('input', { bubbles: true }));
        input.dispatchEvent(new Event('change', { bubbles: true }));
        input.focus();
      });
      menu.appendChild(item);
    });
    toggle.addEventListener('click', function (ev) {
      ev.stopPropagation();
      menu.hidden = !menu.hidden;
      wrap.classList.toggle('is-open', !menu.hidden);
    });
    document.addEventListener('click', function (ev) {
      if (!wrap.contains(ev.target)) {
        menu.hidden = true;
        wrap.classList.remove('is-open');
      }
    });
    wrap.appendChild(toggle);
    wrap.appendChild(menu);
    return wrap;
  }

  function toast(message, type, opts) {
    opts = opts || {};
    ensureToastRoot();
    const kind = type === 'error' ? 'error' : type === 'warning' ? 'warning' : type === 'info' ? 'info' : 'success';
    const iconName = kind === 'error' ? 'error' : kind === 'warning' ? 'warning' : kind === 'info' ? 'info' : 'success';
    const node = el('div', { class: 'toast toast--' + kind, attrs: { role: 'status' } });
    node.innerHTML = icon(iconName, 'icon--18');
    node.appendChild(el('div', { class: 'toast__body', text: String(message === undefined ? '' : message) }));
    const close = el('button', { class: 'toast__close', attrs: { type: 'button', 'aria-label': i18n.t('close') }, text: '\u00d7' });
    close.addEventListener('click', function () { removeToast(node); });
    node.appendChild(close);
    const root = ensureToastRoot();
    while (root.children.length >= 5) root.removeChild(root.firstChild);
    root.appendChild(node);
    const ttl = opts.duration === 0 ? 0 : (opts.duration || (kind === 'error' ? 6000 : 3600));
    if (ttl) setTimeout(function () { removeToast(node); }, ttl);
    return node;
  }

  function removeToast(node) {
    if (!node || !node.parentNode) return;
    node.style.opacity = '0';
    setTimeout(function () { if (node.parentNode) node.parentNode.removeChild(node); }, 160);
  }

  /* -------------------------------------------------------------- dialog */
  function dialogBase(title, sub, wide) {
    const dlg = el('dialog', { class: 'dialog' + (wide ? ' dialog--wide' : '') });
    const panel = el('div', { class: 'dialog__panel' });
    const head = el('div', { class: 'dialog__head' });
    const titleWrap = el('div', { class: 'grow' });
    titleWrap.appendChild(el('div', { class: 'dialog__title', attrs: { id: 'dlg-title' }, text: title || '' }));
    if (sub) titleWrap.appendChild(el('div', { class: 'dialog__sub', text: sub }));
    head.appendChild(titleWrap);
    const x = el('button', { class: 'btn btn--icon btn--subtle', attrs: { type: 'button', 'aria-label': i18n.t('close') } });
    x.innerHTML = icon('close');
    x.addEventListener('click', function () { closeDialog(dlg); });
    head.appendChild(x);
    const body = el('div', { class: 'dialog__body' });
    const foot = el('div', { class: 'dialog__foot' });
    panel.appendChild(head);
    panel.appendChild(body);
    panel.appendChild(foot);
    dlg.appendChild(panel);
    dlg.addEventListener('cancel', function () { /* native Esc */ });
    dlg.addEventListener('close', function () {
      if (dlg.parentNode) dlg.parentNode.removeChild(dlg);
      if (typeof dlg._onClose === 'function') dlg._onClose();
    });
    document.body.appendChild(dlg);
    return { dialog: dlg, body: body, foot: foot };
  }

  function openDialog(opts) {
    opts = opts || {};
    const parts = dialogBase(opts.title, opts.sub, opts.wide);
    const dlg = parts.dialog;
    dlg.setAttribute('aria-labelledby', 'dlg-title');
    if (opts.body) {
      if (typeof opts.body === 'string') parts.body.appendChild(el('div', { text: opts.body }));
      else parts.body.appendChild(opts.body);
    }
    (opts.actions || []).forEach(function (action) {
      const btn = el('button', {
        class: 'btn' + (action.primary ? ' btn--primary' : '') + (action.danger ? ' btn--danger' : ''),
        attrs: { type: 'button' },
        text: action.label
      });
      if (action.icon) btn.innerHTML = icon(action.icon) + '<span></span>', btn.querySelector('span').textContent = action.label;
      btn.addEventListener('click', function () {
        const result = action.onClick ? action.onClick({ dialog: dlg, close: function () { closeDialog(dlg); } }) : undefined;
        if (result !== false && action.close !== false) closeDialog(dlg);
      });
      if (action.extraClass) btn.classList.add(action.extraClass);
      if (action.extra) btn.classList.add('dialog__foot-extra');
      parts.foot.appendChild(btn);
    });
    dlg._onClose = opts.onClose;
    dlg.showModal();
    const autofocus = parts.body.querySelector('input, select, textarea, button');
    if (autofocus) setTimeout(function () { autofocus.focus(); }, 30);
    return { dialog: dlg, body: parts.body, foot: parts.foot, close: function () { closeDialog(dlg); } };
  }

  function closeDialog(dlg) {
    if (!dlg) return;
    try { dlg.close(); } catch (e) { if (dlg.parentNode) dlg.parentNode.removeChild(dlg); }
  }

  /** Promise<boolean> confirmation dialog. */
  function confirmDialog(opts) {
    opts = opts || {};
    return new Promise(function (resolve) {
      let settled = false;
      const finish = function (v) { if (!settled) { settled = true; resolve(v); } };
      const body = el('div');
      body.appendChild(el('div', { class: 'text-2', text: opts.message || '' }));
      if (opts.risk) {
        body.appendChild(el('div', { class: 'info-bar info-bar--danger', text: opts.risk }));
      }
      if (opts.requireAcknowledge) {
        const label = el('label', { class: 'row', attrs: { style: 'margin-top:10px;cursor:pointer' } });
        const cb = el('input', { attrs: { type: 'checkbox', id: uid('ack') } });
        cb.style.width = '16px';
        cb.style.height = '16px';
        label.appendChild(cb);
        label.appendChild(el('span', { class: 'text-2', text: opts.acknowledgeLabel || '' }));
        body.appendChild(label);
        opts._ackCheckbox = function () { return cb.checked; };
      }
      const handle = openDialog({
        title: opts.title || '',
        sub: opts.sub,
        body: body,
        onClose: function () { if (!settled) finish(false); },
        actions: [
          { label: opts.cancelLabel || i18n.t('cancel'), onClick: function () { finish(false); } },
          {
            label: opts.confirmLabel || i18n.t('confirm'),
            primary: !opts.danger,
            danger: !!opts.danger,
            onClick: function () {
              if (opts._ackCheckbox && !opts._ackCheckbox()) {
                toast(opts.acknowledgeRequiredMessage || i18n.t('confirm'), 'warning');
                return false;
              }
              finish(true);
            }
          }
        ]
      });
      handle.dialog.addEventListener('close', function () { finish(false); });
    });
  }

  /** Promise<string|null> single-line text prompt. */
  function promptDialog(opts) {
    opts = opts || {};
    return new Promise(function (resolve) {
      let settled = false;
      const finish = function (v) { if (!settled) { settled = true; resolve(v); } };
      const body = el('div', { class: 'stack' });
      const field = el('div', { class: 'field' });
      if (opts.label) field.appendChild(el('label', { attrs: { for: 'prompt-input' }, text: opts.label }));
      const input = el('input', { class: 'input', attrs: { id: 'prompt-input', type: 'text', maxlength: opts.maxlength || 64, placeholder: opts.placeholder || '', autocomplete: 'off' } });
      input.value = opts.value === undefined || opts.value === null ? '' : String(opts.value);
      field.appendChild(input);
      if (opts.hint) field.appendChild(el('div', { class: 'field__hint', text: opts.hint }));
      const err = el('div', { class: 'field__error hidden' });
      field.appendChild(err);
      body.appendChild(field);
      const submit = function () {
        const value = input.value.trim();
        if (opts.validate) {
          const problem = opts.validate(value);
          if (problem) { err.textContent = problem; err.classList.remove('hidden'); input.focus(); return; }
        }
        finish(value);
        closeDialog(handle.dialog);
      };
      input.addEventListener('keydown', function (ev) {
        if (ev.key === 'Enter' && !ev.isComposing) { ev.preventDefault(); submit(); }
      });
      const handle = openDialog({
        title: opts.title || '',
        sub: opts.sub,
        body: body,
        onClose: function () { finish(null); },
        actions: [
          { label: i18n.t('cancel'), onClick: function () { finish(null); } },
          { label: opts.confirmLabel || i18n.t('confirm'), primary: true, onClick: function () { submit(); return false; } }
        ]
      });
      setTimeout(function () { input.focus(); input.select(); }, 40);
    });
  }

  /* ------------------------------------------------------------- log bus */
  const LOG_CAP = 600;
  const logs = [];
  const logListeners = [];
  function addLog(level, source, message) {
    const entry = {
      time: new Date().toISOString(),
      level: level || 'info',
      source: source || 'ui',
      message: String(message === undefined ? '' : message)
    };
    logs.push(entry);
    if (logs.length > LOG_CAP) logs.splice(0, logs.length - LOG_CAP);
    logListeners.forEach(function (fn) { try { fn(entry); } catch (e) { /* ignore */ } });
    return entry;
  }
  function getLogs() { return logs.slice(); }
  function onLog(fn) { logListeners.push(fn); }
  function clearLogs() { logs.length = 0; }
  function exportLogsText(entries) {
    return (entries || logs).map(function (l) {
      return l.time + ' [' + l.level + '] [' + l.source + '] ' + l.message;
    }).join('\n');
  }

  /* ----------------------------------------------------------- formatting */
  function fmtBytes(n) {
    n = Number(n);
    if (!isFinite(n) || n <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return (i === 0 ? n : n.toFixed(n >= 100 ? 0 : 1)) + ' ' + units[i];
  }
  function fmtBitrate(kbps) {
    const n = Number(kbps);
    if (!isFinite(n) || n <= 0) return '—';
    return n >= 1000 ? (n / 1000).toFixed(2) + ' Mbps' : Math.round(n) + ' kbps';
  }
  function fmtMs(ms) {
    const n = Number(ms);
    if (!isFinite(n)) return '—';
    return n >= 1000 ? (n / 1000).toFixed(2) + ' s' : Math.round(n) + ' ms';
  }
  function fmtDuration(seconds) {
    const s = Math.max(0, Math.floor(Number(seconds) || 0));
    const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60), sec = s % 60;
    const pad = function (v) { return v < 10 ? '0' + v : String(v); };
    if (d > 0) return d + 'd ' + pad(h) + ':' + pad(m) + ':' + pad(sec);
    return (h > 0 ? h + ':' : '') + pad(m) + ':' + pad(sec);
  }
  function fmtTime(value, opts) {
    if (!value) return '—';
    const d = value instanceof Date ? value : new Date(value);
    if (isNaN(d.getTime())) return String(value);
    opts = opts || {};
    try {
      return d.toLocaleString(i18n.lang === 'zh' ? 'zh-CN' : 'en-US', {
        hour12: false,
        month: opts.short ? undefined : '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        second: opts.seconds === false ? undefined : '2-digit'
      });
    } catch (e) { return d.toISOString(); }
  }
  function fmtDate(value) {
    if (!value) return '—';
    const d = new Date(value);
    if (isNaN(d.getTime())) return String(value);
    try { return d.toLocaleString(); } catch (e) { return d.toISOString(); }
  }
  function fmtNumber(n, digits) {
    const v = Number(n);
    if (!isFinite(v)) return '—';
    return digits === undefined ? String(Math.round(v * 10) / 10) : v.toFixed(digits);
  }
  function pct(n) {
    const v = Number(n);
    if (!isFinite(v)) return '—';
    return (v < 10 ? v.toFixed(2) : v.toFixed(1)) + '%';
  }

  /* ------------------------------------------------------------ clipboard */
  async function copyText(text) {
    const value = String(text === undefined ? '' : text);
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(value);
        return true;
      }
    } catch (e) { /* fall through */ }
    try {
      const ta = document.createElement('textarea');
      ta.value = value;
      ta.setAttribute('readonly', '');
      ta.style.position = 'fixed';
      ta.style.left = '-9999px';
      document.body.appendChild(ta);
      ta.select();
      const ok = document.execCommand('copy');
      document.body.removeChild(ta);
      return ok;
    } catch (e) { return false; }
  }

  function downloadText(filename, text, mime) {
    const blob = new Blob([text], { type: mime || 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    setTimeout(function () { URL.revokeObjectURL(url); a.remove(); }, 0);
  }

  /* -------------------------------------------------------------- buttons */
  function setBusy(button, busy) {
    if (!button) return;
    if (busy) {
      button.classList.add('is-loading');
      button.setAttribute('aria-busy', 'true');
    } else {
      button.classList.remove('is-loading');
      button.removeAttribute('aria-busy');
    }
  }

  function activateButton(button) {
    const buttons = $$('.nav-item, .settings-tab');
    buttons.forEach(function (b) {
      if (b === button) b.setAttribute('aria-current', b.classList.contains('nav-item') ? 'page' : 'true');
      else b.removeAttribute('aria-current');
    });
  }

  /* ---------------------------------------------------------------- misc */
  function isSecure() { return window.isSecureContext === true; }

  function safeJSON(text, fallback) {
    try { return JSON.parse(text); } catch (e) { return fallback; }
  }

  function errorText(err) {
    if (!err) return i18n.t('unknown_error');
    if (err.notImplemented) return i18n.t('not_implemented');
    return err.message || String(err);
  }

  /* ---------------------------------------------------- swipe vs tap guard --
   * A menu/item must only activate on a real tap. When the finger moves more
   * than a few pixels (scrolling the floating menu, panning the picture), the
   * browser may still synthesize a click on touch-end; swallow that click so a
   * swipe can never press a button.
   */
  (function installTapGuard() {
    let start = null;
    document.addEventListener('pointerdown', function (ev) {
      if (ev.pointerType === 'mouse' && ev.button !== 0) return;
      start = { x: ev.clientX, y: ev.clientY, t: Date.now(), id: ev.pointerId };
    }, true);
    document.addEventListener('pointercancel', function () { start = null; }, true);
    document.addEventListener('pointerup', function (ev) {
      if (!start || ev.pointerId !== start.id) { start = null; return; }
      const dx = ev.clientX - start.x;
      const dy = ev.clientY - start.y;
      const moved = (dx * dx + dy * dy) > 100; // > 10px
      const held = (Date.now() - start.t) > 700;
      start = null;
      if (!moved && !held) return;
      const suppress = function (clickEv) {
        clickEv.stopPropagation();
        if (clickEv.cancelable) clickEv.preventDefault();
      };
      document.addEventListener('click', suppress, true);
      setTimeout(function () { document.removeEventListener('click', suppress, true); }, 220);
    }, true);
  })();

  window.WS = {
    // DOM
    $: $, $$: $$, el: el, icon: icon, fillIcon: fillIcon, clear: clear, uid: uid,
    debounce: debounce, clamp: clamp,
    // storage
    storeGet: storeGet, storeSet: storeSet, storeRemove: storeRemove,
    sessionGet: sessionGet, sessionSet: sessionSet, sessionRemove: sessionRemove,
    // settings
    settings: { defaults: DEFAULT_SETTINGS, get: getSettings, set: setSettings },
    // theme
    theme: { current: currentThemeMode, set: setTheme, apply: applyTheme, onChange: onThemeChange },
    // HTTP / deployment base
    api: api, apiBlob: apiBlob, ApiError: ApiError, url: url, base: BASE, combo: combo,
    // feedback
    toast: toast, dialog: openDialog, closeDialog: closeDialog, confirm: confirmDialog, prompt: promptDialog,
    // logs
    addLog: addLog, getLogs: getLogs, onLog: onLog, clearLogs: clearLogs, exportLogsText: exportLogsText,
    // format
    fmt: {
      bytes: fmtBytes, bitrate: fmtBitrate, ms: fmtMs, duration: fmtDuration,
      time: fmtTime, date: fmtDate, number: fmtNumber, pct: pct
    },
    // utility
    copyText: copyText, downloadText: downloadText, setBusy: setBusy, activateButton: activateButton,
    isSecure: isSecure, safeJSON: safeJSON, errorText: errorText,
    redirectToUnlock: redirectToUnlock
  };

  // Convenience aliases used by capability modules.
  window.WSToast = toast;
  window.WSStore = { getSettings: getSettings, setSettings: setSettings };
})();
