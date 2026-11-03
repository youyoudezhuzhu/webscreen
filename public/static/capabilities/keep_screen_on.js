/* ==========================================================================
   Capability: keep the controlling browser's screen awake (Wake Lock API).
   Audit FE-07: the lock was never requested because the only call site
   required an existing lock. Now it is requested on init, re-acquired when the
   page becomes visible again, released when hidden, and unsupported contexts
   (plain http:// on a LAN IP) are reported instead of silently doing nothing.
   ========================================================================== */
(function () {
  'use strict';

  let initialized = false;
  let wanted = true;
  let lock = null;
  let reportedUnsupported = false;
  const listeners = [];

  function supported() {
    return !!(navigator.wakeLock && window.isSecureContext);
  }

  function emit(state) {
    listeners.forEach(function (fn) { try { fn(state); } catch (e) { /* ignore */ } });
  }

  function state() {
    return { supported: supported(), active: !!lock, wanted: wanted };
  }

  async function acquire() {
    if (!wanted || lock || !supported()) return;
    try {
      lock = await navigator.wakeLock.request('screen');
      lock.addEventListener('release', function () {
        lock = null;
        emit(state());
      });
      emit(state());
    } catch (e) {
      lock = null;
      if (!reportedUnsupported) {
        reportedUnsupported = true;
        if (window.WSToast) window.WSToast(i18n.t('wake_lock_unsupported'), 'warning');
        if (window.WS) window.WS.addLog('warning', 'wakelock', (e && e.name) + ': ' + (e && e.message));
      }
    }
  }

  async function release() {
    if (!lock) return;
    try { await lock.release(); } catch (e) { /* ignore */ }
    lock = null;
    emit(state());
  }

  async function setEnabled(value) {
    wanted = !!value;
    if (wanted) {
      await acquire();
      if (window.WSToast && state().supported) window.WSToast(i18n.t('wake_lock_active'), 'success');
    } else {
      await release();
    }
    emit(state());
  }

  function onVisibility() {
    if (document.visibilityState === 'visible') acquire();
    else release();
  }

  function init(options) {
    if (initialized) return;
    initialized = true;
    wanted = !options || options.keepAwake !== false;
    document.addEventListener('visibilitychange', onVisibility);
    window.addEventListener('pagehide', release);
    if (wanted) acquire();
    if (!supported() && wanted) {
      // Do not nag with a toast on every page load; expose it in the drawer.
      if (window.WS) window.WS.addLog('info', 'wakelock', 'Wake Lock API unavailable in this context');
    }
  }

  function onChange(fn) { listeners.push(fn); }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'keep_screen_on', init: init, destroy: release
  });

  window.WSKeepAwake = {
    state: state,
    setEnabled: setEnabled,
    acquire: acquire,
    release: release,
    onChange: onChange
  };
})();
