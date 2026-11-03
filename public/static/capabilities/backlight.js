/* ==========================================================================
   Capability: device panel backlight off (privacy) — HTTP, not DataChannel.
   Turns the panel black WITHOUT locking the device, so streaming and touch keep
   working. State is persisted per device in sessionStorage so a page reload
   knows the panel is still dark and offers an obvious restore action
   (audit FE-23). The device is restored on pagehide as a best effort.
   ========================================================================== */
(function () {
  'use strict';

  const TITLE_OFF = 'screen_off';
  const TITLE_ON = 'screen_on';
  const STORAGE_PREFIX = 'webscreen_backlight_off_';

  let initialized = false;
  let btn = null;
  let busy = false;
  let off = false;

  function deviceID() {
    const ctx = window.streamCtx;
    if (ctx && ctx.deviceID) return String(ctx.deviceID);
    if (window.deviceIdentifier) return String(window.deviceIdentifier);
    const m = location.pathname.match(/^\/screen\/([^/]+)/);
    return m ? decodeURIComponent(m[1]) : '';
  }

  function storageKey() { return STORAGE_PREFIX + deviceID(); }

  function readPersisted() {
    try { return sessionStorage.getItem(storageKey()) === '1'; } catch (e) { return false; }
  }
  function persist(value) {
    try { value ? sessionStorage.setItem(storageKey(), '1') : sessionStorage.removeItem(storageKey()); } catch (e) { /* ignore */ }
  }

  function updateButton() {
    if (!btn) return;
    btn.classList.toggle('is-active', off);
    btn.setAttribute('aria-pressed', off ? 'true' : 'false');
    const title = i18n.t(off ? TITLE_ON : TITLE_OFF);
    btn.setAttribute('title', title);
    const label = btn.querySelector('[data-action-label]');
    if (label) label.textContent = i18n.t(off ? 'screen_on' : 'screen_off');
  }

  function notify(key, type) {
    if (window.WSToast) window.WSToast(i18n.t(key), type || 'info');
  }

  async function request(offFlag) {
    if (busy) return;
    busy = true;
    if (btn) btn.classList.add('is-busy');
    try {
      const body = { serial: deviceID(), device_id: deviceID(), off: !!offFlag };
      let ok = false;
      let message = '';
      try {
        const res = await fetch('/api/screen/backlight', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
          body: JSON.stringify(body),
          credentials: 'same-origin'
        });
        const data = await res.json().catch(function () { return {}; });
        ok = res.ok && (data.result === 'success' || data.ok === true);
        message = data.error || data.message || ('HTTP ' + res.status);
      } catch (e) {
        message = (e && e.message) || 'network error';
      }
      if (!ok) {
        if (window.WS) window.WS.addLog('error', 'backlight', 'request failed: ' + message);
        window.WSToast(i18n.t('request_failed') + ': ' + message, 'error');
        return;
      }
      off = !!offFlag;
      persist(off);
      updateButton();
      notify(off ? 'screen_off_ok' : 'screen_on_ok', off ? 'info' : 'success');
    } finally {
      busy = false;
      if (btn) btn.classList.remove('is-busy');
    }
  }

  function restoreOnLeave() {
    if (!off) return;
    const payload = JSON.stringify({ serial: deviceID(), device_id: deviceID(), off: false });
    try {
      if (navigator.sendBeacon) {
        // sendBeacon cannot set Content-Type: application/json, so use a Blob.
        navigator.sendBeacon('/api/screen/backlight', new Blob([payload], { type: 'application/json' }));
      } else {
        fetch('/api/screen/backlight', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: payload,
          keepalive: true,
          credentials: 'same-origin'
        });
      }
    } catch (e) { /* ignore */ }
    off = false;
    persist(false);
  }

  function init() {
    if (initialized) return;
    initialized = true;
    btn = document.getElementById('btnScreenOff');
    if (!btn) return;
    off = readPersisted();
    updateButton();
    btn.addEventListener('click', function () { request(!off); });
    window.addEventListener('pagehide', restoreOnLeave);
    window.addEventListener('beforeunload', restoreOnLeave);
    document.addEventListener('ws:langchange', updateButton);
    if (off) {
      // The device may still be dark from the previous page: make that explicit
      // and offer a one-click restore.
      window.WSToast(i18n.t('screen_off_ok'), 'warning', { duration: 6000 });
    }
  }

  function setEnabled(value) {
    if (btn) btn.disabled = !value;
  }

  function destroy() { /* pagehide handles restoration */ }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'backlight', init: init, setEnabled: setEnabled, destroy: destroy
  });

  window.setDeviceBacklight = request;
  window.WSBacklight = { isOff: function () { return off; }, toggle: function () { return request(!off); } };
})();
