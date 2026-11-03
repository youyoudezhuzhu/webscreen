/* ==========================================================================
   UHID mouse — kernel-level virtual relative mouse (device id 2).
   Pointer Events only (so a touchscreen never drives the relative mouse).
   Wheel is owned exclusively by this module while enabled (audit FE-16), and
   every button state is released on blur / pointer cancel / teardown.
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const UHID_ID = 2;
  const UHID_NAME = 'Virtual Mouse';
  const VENDOR = 0x18d1;
  const PRODUCT = 0x0001;

  const DESCRIPTOR = new Uint8Array([
    0x05, 0x01, 0x09, 0x02, 0xA1, 0x01, 0x09, 0x01, 0xA1, 0x00,
    0x05, 0x09, 0x19, 0x01, 0x29, 0x05, 0x15, 0x00, 0x25, 0x01,
    0x95, 0x05, 0x75, 0x01, 0x81, 0x02,
    0x95, 0x01, 0x75, 0x03, 0x81, 0x01,
    0x05, 0x01, 0x09, 0x30, 0x09, 0x31, 0x09, 0x38,
    0x15, 0x81, 0x25, 0x7F, 0x75, 0x08, 0x95, 0x03, 0x81, 0x06,
    0x05, 0x0C, 0x0A, 0x38, 0x02, 0x15, 0x81, 0x25, 0x7F,
    0x75, 0x08, 0x95, 0x01, 0x81, 0x06,
    0xC0, 0xC0
  ]);

  const BTN_LEFT = 0x01;
  const BTN_RIGHT = 0x02;
  const BTN_MIDDLE = 0x04;

  let initialized = false;
  let enabled = false;      // module allowed by capabilities
  let active = false;       // UHID mouse mode on
  let created = false;
  let boundChannel = null;
  let buttons = 0;
  let pending = { dx: 0, dy: 0, wheel: 0, hwheel: 0 };
  let scheduled = false;
  let video = null;
  let btn = null;

  function canSend() {
    return enabled && !(window.WSInput && window.WSInput.canSend === false);
  }

  function setActiveState(value) {
    active = !!value;
    window.isUHIDMouseEnabled = active;
    if (btn) {
      btn.classList.toggle('is-active', active);
      btn.setAttribute('aria-pressed', active ? 'true' : 'false');
    }
    document.body.classList.toggle('uhid-mouse-active', active);
  }

  function ensureDevice() {
    if (!(P.transportOpen ? P.transportOpen() : !!P.orderedChannel())) return false;
    const ch = P.orderedChannel();
    if (ch) {
      if (ch !== boundChannel) {
        boundChannel = ch;
        created = false;
      }
    } else {
      boundChannel = null;
    }
    if (created) return true;
    if (!P.sendOrdered(P.uhidDestroyPacket(UHID_ID))) { /* best effort */ }
    if (!P.sendOrdered(P.uhidCreatePacket(UHID_ID, UHID_NAME, DESCRIPTOR, VENDOR, PRODUCT))) return false;
    created = true;
    return true;
  }

  function report() {
    const bytes = new Uint8Array(5);
    bytes[0] = buttons & 0x1f;
    bytes[1] = P.clampI16(pending.dx) | 0;
    bytes[2] = P.clampI16(pending.dy) | 0;
    bytes[3] = P.clampI16(pending.wheel) | 0;
    bytes[4] = P.clampI16(pending.hwheel) | 0;
    // int8 clamping
    bytes[1] = Math.max(-127, Math.min(127, pending.dx));
    bytes[2] = Math.max(-127, Math.min(127, pending.dy));
    bytes[3] = Math.max(-127, Math.min(127, pending.wheel));
    bytes[4] = Math.max(-127, Math.min(127, pending.hwheel));
    pending.dx = 0; pending.dy = 0; pending.wheel = 0; pending.hwheel = 0;
    if (created) P.sendUnordered(P.uhidInputPacket(UHID_ID, bytes));
  }

  function scheduleReport() {
    if (scheduled) return;
    scheduled = true;
    requestAnimationFrame(function () { scheduled = false; if (active) report(); });
  }

  function locked() {
    return document.pointerLockElement === video;
  }

  function requestLock() {
    if (!video) return;
    const fn = video.requestPointerLock || video.mozRequestPointerLock || video.webkitRequestPointerLock;
    if (!fn) return;
    try {
      const r = fn.call(video);
      if (r && typeof r.catch === 'function') r.catch(function () { /* denied */ });
    } catch (e) { /* ignore */ }
  }

  function releaseButtons() {
    if (!buttons) return;
    buttons = 0;
    pending.dx = 0; pending.dy = 0;
    if (active) report();
  }

  function onPointerDown(ev) {
    if (!active || !canSend() || ev.pointerType !== 'mouse') return;
    ev.preventDefault();
    ev.stopPropagation();
    if (!locked()) { requestLock(); return; }
    if (ev.button === 0) buttons |= BTN_LEFT;
    else if (ev.button === 2) buttons |= BTN_RIGHT;
    else if (ev.button === 1) buttons |= BTN_MIDDLE;
    else return;
    report();
  }

  function onPointerUp(ev) {
    if (!active || !canSend() || ev.pointerType !== 'mouse') return;
    ev.preventDefault();
    ev.stopPropagation();
    if (ev.button === 0) buttons &= ~BTN_LEFT;
    else if (ev.button === 2) buttons &= ~BTN_RIGHT;
    else if (ev.button === 1) buttons &= ~BTN_MIDDLE;
    report();
  }

  function onPointerMove(ev) {
    if (!active || !canSend() || ev.pointerType !== 'mouse') return;
    if (!locked()) return;
    pending.dx += ev.movementX || 0;
    pending.dy += ev.movementY || 0;
    scheduleReport();
  }

  function onWheel(ev) {
    if (!active || !canSend()) return;
    ev.preventDefault();
    ev.stopPropagation();
    const unit = ev.deltaMode === 1 ? 16 : ev.deltaMode === 2 ? 400 : 1;
    pending.wheel += Math.round(-ev.deltaY * unit / 40) || (ev.deltaY < 0 ? 1 : -1);
    pending.hwheel += Math.round(ev.deltaX * unit / 40);
    scheduleReport();
  }

  function onContextMenu(ev) {
    if (active) { ev.preventDefault(); ev.stopPropagation(); }
  }

  function enable() {
    if (!canSend()) return;
    if (!ensureDevice()) {
      window.WSToast(i18n.t('conn_closed'), 'warning');
      return;
    }
    setActiveState(true);
    requestLock();
    window.WSToast(i18n.t('uhid_mouse') + ' ✓', 'success');
  }

  function disable() {
    releaseButtons();
    if (created) P.sendOrdered(P.uhidDestroyPacket(UHID_ID));
    created = false;
    boundChannel = null;
    setActiveState(false);
    if (locked() && document.exitPointerLock) document.exitPointerLock();
  }

  function toggle() {
    if (active) disable(); else enable();
  }

  function onPointerLockChange() {
    if (active && !locked()) {
      // Losing the lock means the browser swallows relative movement; stay in
      // UHID mode but tell the user how to resume.
      releaseButtons();
    }
  }

  function init(options) {
    if (initialized) return;
    video = document.getElementById('remoteVideo');
    if (!video) return;
    initialized = true;
    enabled = !!(options && options.canControl !== false && options.canUhid !== false);
    btn = document.getElementById('btnUhidMouse') || document.getElementById('uhidToggleBtn');
    if (btn) {
      btn.addEventListener('click', toggle);
      if (!enabled) btn.classList.add('hidden');
    }
    video.addEventListener('pointerdown', onPointerDown);
    window.addEventListener('pointerup', onPointerUp);
    window.addEventListener('pointermove', onPointerMove);
    video.addEventListener('wheel', onWheel, { passive: false });
    video.addEventListener('contextmenu', onContextMenu);
    document.addEventListener('pointerlockchange', onPointerLockChange);
    document.addEventListener('pointerlockerror', function () {
      if (active) window.WSToast(i18n.t('request_failed') + ': pointer lock', 'warning');
    });
    window.addEventListener('blur', function () { if (active) releaseButtons(); });
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'hidden' && active) releaseButtons();
    });
  }

  function setEnabled(value) {
    enabled = !!value;
    if (!enabled) { if (active) disable(); }
  }

  function destroy() { if (active) disable(); enabled = false; initialized = false; }
  function releaseAll() { releaseButtons(); }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'uhid_mouse', init: init, setEnabled: setEnabled, destroy: destroy,
    releaseAll: releaseAll, isActive: function () { return active; }
  });
})();
