/* ==========================================================================
   Input capability: Android hardware-key buttons (action bar + drawer).
   Binds every element carrying data-key-action, so the DOM can change without
   touching this file. Volume prefers the kernel-level UHID volume device when
   available (same source as the physical volume keys), falling back to scrcpy.
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const VOLUME_PREFERS_UHID = true;

  let initialized = false;
  let enabled = false;
  const held = new Set(); // keycodes with a DOWN but no UP yet
  let heldPowerPointer = null;

  function canSend() {
    return enabled && !(window.WSInput && window.WSInput.canSend === false);
  }

  function confirmSensitive() {
    const settings = window.WSStore ? window.WSStore.getSettings() : null;
    return !!(settings && settings.confirmPowerKey);
  }

  function send(action, code) {
    if (!canSend()) return;
    P.sendOrdered(P.keyPacket(action, code));
  }

  function tap(code) {
    if (!canSend()) return;
    send(P.ACTION.DOWN, code);
    setTimeout(function () { send(P.ACTION.UP, code); }, 24);
  }

  // Device operations over HTTP are more reliable than the control channel and
  // are the primary path for the action bar (doc/api.md §4). They are tried
  // first; the DataChannel implementation is the fallback when the backend does
  // not implement them (501) or the request fails.
  function httpAvailable() {
    return !!(window.WSDeviceOps && window.WSDeviceOps.available && window.WSDeviceOps.available());
  }
  function viaHttp(promise, fallback) {
    if (!promise || typeof promise.then !== 'function') { fallback(); return; }
    promise.then(function (ok) { if (!ok) fallback(); }).catch(function () { fallback(); });
  }

  function hold(code) {
    if (!canSend()) return;
    if (held.has(code)) return;
    held.add(code);
    send(P.ACTION.DOWN, code);
  }

  function letGo(code) {
    if (!held.has(code)) return;
    held.delete(code);
    send(P.ACTION.UP, code);
  }

  function releaseAll() {
    Array.from(held).forEach(function (code) { letGo(code); });
    held.clear();
    heldPowerPointer = null;
  }

  function legacyVolume(direction) {
    if (!canSend()) return;
    if (VOLUME_PREFERS_UHID && typeof window.uhidVolumePress === 'function' && window.uhidVolumePress(direction)) {
      return;
    }
    tap(direction === 'up' ? P.KEYCODE.VOLUME_UP : P.KEYCODE.VOLUME_DOWN);
  }

  function volume(direction) {
    if (!canSend()) return;
    if (httpAvailable()) {
      viaHttp(window.WSDeviceOps.volume(direction), function () { legacyVolume(direction); });
      return;
    }
    legacyVolume(direction);
  }

  function legacyRotate() {
    if (!canSend()) return;
    P.sendOrdered(P.rotatePacket());
    if (window.WSToast) window.WSToast(i18n.t('rotate_sent'), 'info');
    setTimeout(function () {
      if (typeof window.updateVideoCache === 'function') window.updateVideoCache();
    }, 350);
  }

  function rotate() {
    if (!canSend()) return;
    if (httpAvailable()) {
      viaHttp(window.WSDeviceOps.key('rotate'), legacyRotate);
      return;
    }
    legacyRotate();
  }

  function actionFor(name) {
    switch (name) {
      case 'back': return { type: 'tap', code: P.KEYCODE.BACK };
      case 'home': return { type: 'tap', code: P.KEYCODE.HOME };
      case 'recents': return { type: 'tap', code: P.KEYCODE.APP_SWITCH };
      case 'menu': return { type: 'tap', code: P.KEYCODE.MENU };
      case 'power': return { type: 'hold', code: P.KEYCODE.POWER };
      case 'lock': return { type: 'tap', code: P.KEYCODE.SLEEP };
      case 'wakeup': return { type: 'tap', code: P.KEYCODE.WAKEUP };
      case 'mute': return { type: 'tap', code: P.KEYCODE.MUTE };
      case 'volume_up': return { type: 'volume', direction: 'up' };
      case 'volume_down': return { type: 'volume', direction: 'down' };
      case 'rotate': return { type: 'rotate' };
      case 'camera': return { type: 'tap', code: P.KEYCODE.CAMERA };
      case 'enter': return { type: 'tap', code: P.KEYCODE.ENTER };
      case 'delete': return { type: 'tap', code: P.KEYCODE.FORWARD_DEL };
      default:
        if (name && name.indexOf('keycode:') === 0) {
          const code = parseInt(name.slice(8), 10);
          return isFinite(code) ? { type: 'tap', code: code } : null;
        }
        return null;
    }
  }

  function dispatch(el) {
    const name = el.getAttribute('data-key-action');
    const spec = actionFor(name);
    if (!spec) return;

    if (spec.type === 'rotate') { rotate(); return; }
    if (spec.type === 'volume') { volume(spec.direction); return; }
    if (spec.type === 'tap') {
      if (httpAvailable()) {
        viaHttp(window.WSDeviceOps.key(name), function () { tap(spec.code); });
      } else {
        tap(spec.code);
      }
      flash(el);
      return;
    }
    if (spec.type === 'hold') {
      // Power/lock are held deliberately: press on pointerdown, release on
      // pointerup anywhere. A confirmation guard is optional (settings).
      if (confirmSensitive()) {
        window.WS.confirm({
          title: i18n.t('key_power'),
          message: i18n.t('key_power') + '?',
          confirmLabel: i18n.t('confirm'),
          danger: true
        }).then(function (ok) { if (ok) tap(spec.code); });
        return;
      }
      hold(spec.code);
      flash(el);
    }
  }

  function flash(el) {
    if (!el) return;
    el.classList.add('is-active');
    setTimeout(function () { el.classList.remove('is-active'); }, 120);
  }

  function bind() {
    document.addEventListener('pointerdown', function (ev) {
      const el = ev.target && ev.target.closest ? ev.target.closest('[data-key-action]') : null;
      if (!el) return;
      const name = el.getAttribute('data-key-action');
      const spec = actionFor(name);
      if (!spec) return;
      ev.preventDefault();
      if (spec.type === 'hold') {
        heldPowerPointer = ev.pointerId;
        dispatch(el);
      } else {
        dispatch(el);
      }
    }, { passive: false });

    document.addEventListener('pointerup', function (ev) {
      if (heldPowerPointer !== null && ev.pointerId === heldPowerPointer) {
        const spec = actionFor('power');
        letGo(spec.code);
        heldPowerPointer = null;
      }
      // Safety net: release all held keys on any pointerup outside the control.
      if (held.size) {
        const target = ev.target && ev.target.closest ? ev.target.closest('[data-key-action="power"]') : null;
        if (!target) releaseAll();
      }
    });

    document.addEventListener('pointercancel', releaseAll);
    document.addEventListener('contextmenu', function (ev) {
      if (ev.target && ev.target.closest && ev.target.closest('[data-key-action]')) ev.preventDefault();
    });
    window.addEventListener('blur', releaseAll);
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'hidden') releaseAll();
    });
  }

  function init(options) {
    if (initialized) return;
    initialized = true;
    enabled = !!(options && options.canControl !== false);
    bind();
  }

  function setEnabled(value) { enabled = !!value; if (!enabled) releaseAll(); }
  function destroy() { releaseAll(); enabled = false; initialized = false; }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'buttons',
    init: init,
    setEnabled: setEnabled,
    destroy: destroy,
    releaseAll: releaseAll,
    tap: tap
  });

  // Exposed for the workbench action bar and command palette.
  window.sendAndroidKey = function (name) { const s = actionFor(name); if (!s) return false; if (s.type === 'tap') { tap(s.code); return true; } if (s.type === 'volume') { volume(s.direction); return true; } if (s.type === 'rotate') { rotate(); return true; } return false; };
})();
