/* ==========================================================================
   UHID gamepad (device id 4) + on-screen gamepad overlay.
   Pointer Events only, with pointer capture; every press is released on
   pointercancel / lost capture / blur / panel close (audit FE-32).
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const UHID_ID = 4;
  const UHID_NAME = 'Virtual Gamepad';
  const VENDOR = 0x18d1;
  const PRODUCT = 0x0001;

  const DESCRIPTOR = new Uint8Array([
    0x05, 0x01, 0x09, 0x05, 0xA1, 0x01, 0xA1, 0x00,
    0x05, 0x09, 0x19, 0x01, 0x29, 0x20, 0x15, 0x00, 0x25, 0x01,
    0x75, 0x01, 0x95, 0x20, 0x81, 0x02,
    0x05, 0x01, 0x09, 0x30, 0x09, 0x31, 0x09, 0x32, 0x09, 0x35,
    0x15, 0x81, 0x25, 0x7F, 0x75, 0x08, 0x95, 0x04, 0x81, 0x02,
    0x09, 0x39, 0x15, 0x00, 0x25, 0x07, 0x35, 0x00, 0x46, 0x3B,
    0x01, 0x65, 0x14, 0x75, 0x04, 0x95, 0x01, 0x81, 0x42,
    0x75, 0x04, 0x95, 0x01, 0x81, 0x03, 0x65, 0x00, 0xC0, 0xC0
  ]);

  const BTN = {
    A: 0, B: 1, C: 2, X: 3, Y: 4, Z: 5, L1: 6, R1: 7, L2: 8, R2: 9,
    SELECT: 10, START: 11, MODE: 12, THUMBL: 13, THUMBR: 14
  };
  const STICK_TO_HAT_DEADZONE = 8;

  let initialized = false;
  let enabled = false;
  let active = false;
  let created = false;
  let boundChannel = null;
  let panel = null;
  let btn = null;
  const state = { buttons: 0, x: 0, y: 0, z: 0, rz: 0, hat: 8 };
  let joystick = null;

  function canSend() {
    return enabled && !(window.WSInput && window.WSInput.canSend === false);
  }

  function ensureDevice() {
    if (!(P.transportOpen ? P.transportOpen() : !!P.orderedChannel())) return false;
    const ch = P.orderedChannel();
    if (ch) {
      if (ch !== boundChannel) { boundChannel = ch; created = false; }
    } else {
      boundChannel = null;
    }
    if (created) return true;
    P.sendOrdered(P.uhidDestroyPacket(UHID_ID));
    if (!P.sendOrdered(P.uhidCreatePacket(UHID_ID, UHID_NAME, DESCRIPTOR, VENDOR, PRODUCT))) return false;
    created = true;
    return true;
  }

  function sendReport() {
    if (!created || !canSend()) return;
    const bytes = new Uint8Array(9);
    const view = new DataView(bytes.buffer);
    view.setUint32(0, state.buttons >>> 0, true);
    view.setInt8(4, state.x);
    view.setInt8(5, state.y);
    view.setInt8(6, state.z);
    view.setInt8(7, state.rz);
    bytes[8] = state.hat & 0x0f;
    P.sendUnordered(P.uhidInputPacket(UHID_ID, bytes));
  }

  function setButton(index, down) {
    if (down) state.buttons |= (1 << index);
    else state.buttons &= ~(1 << index);
    sendReport();
  }

  function resetState() {
    state.buttons = 0;
    state.x = 0; state.y = 0; state.z = 0; state.rz = 0; state.hat = 8;
  }

  function computeHat(dx, dy) {
    if (Math.sqrt(dx * dx + dy * dy) < STICK_TO_HAT_DEADZONE) return 8;
    let deg = Math.atan2(dx, -dy) * 180 / Math.PI;
    if (deg < 0) deg += 360;
    return Math.floor(((deg + 22.5) % 360) / 45);
  }

  /* ------------------------------------------------------------- UI */
  function createPanel() {
    const host = document.querySelector('.wb-stage') || document.querySelector('.video-container') || document.body;
    panel = document.createElement('div');
    panel.id = 'virtual-gamepad';
    panel.setAttribute('role', 'dialog');
    panel.setAttribute('aria-label', i18n.t('uhid_gamepad'));

    const close = document.createElement('button');
    close.type = 'button';
    close.className = 'gp-close';
    close.setAttribute('aria-label', i18n.t('close'));
    close.textContent = '✕';
    close.addEventListener('click', toggle);
    panel.appendChild(close);

    const left = document.createElement('div');
    left.className = 'gamepad-controls left';
    left.id = 'joystick-base';
    const stick = document.createElement('div');
    stick.className = 'joystick-stick';
    stick.id = 'joystick-stick';
    left.appendChild(stick);

    const shoulderL = makeButton('L', 'btn-shoulder shoulder-l', BTN.L1);
    const shoulderR = makeButton('R', 'btn-shoulder shoulder-r', BTN.R1);

    const center = document.createElement('div');
    center.className = 'gamepad-controls center';
    center.appendChild(makeButton('SELECT', 'btn-system', BTN.SELECT));
    center.appendChild(makeButton('L3', 'btn-stick', BTN.THUMBL));
    center.appendChild(makeButton('MENU', 'btn-home', BTN.MODE));
    center.appendChild(makeButton('R3', 'btn-stick', BTN.THUMBR));
    center.appendChild(makeButton('START', 'btn-system', BTN.START));

    const right = document.createElement('div');
    right.className = 'gamepad-controls right';
    const positions = {
      Y: [BTN.Y, 'btn-y', 0, 60], A: [BTN.A, 'btn-a', 120, 60],
      X: [BTN.X, 'btn-x', 60, 0], B: [BTN.B, 'btn-b', 60, 120]
    };
    Object.keys(positions).forEach(function (name) {
      const spec = positions[name];
      const b = makeButton(name, spec[1], spec[0]);
      b.style.top = spec[2] + 'px';
      b.style.left = spec[3] + 'px';
      right.appendChild(b);
    });

    panel.appendChild(shoulderL);
    panel.appendChild(shoulderR);
    panel.appendChild(left);
    panel.appendChild(center);
    panel.appendChild(right);
    host.appendChild(panel);
    bindJoystick(left, stick);
  }

  function makeButton(label, cls, btnIndex) {
    const b = document.createElement('div');
    b.className = 'gp-btn ' + cls;
    b.textContent = label;
    b.setAttribute('role', 'button');
    b.setAttribute('aria-label', label);
    let pointerId = null;
    b.addEventListener('pointerdown', function (ev) {
      if (!canSend()) return;
      ev.preventDefault();
      pointerId = ev.pointerId;
      try { b.setPointerCapture(pointerId); } catch (e) { /* ignore */ }
      b.classList.add('active');
      if (navigator.vibrate) navigator.vibrate(8);
      setButton(btnIndex, true);
    });
    const up = function (ev) {
      if (pointerId === null) return;
      if (ev && ev.pointerId !== undefined && ev.pointerId !== pointerId) return;
      ev && ev.preventDefault();
      pointerId = null;
      b.classList.remove('active');
      setButton(btnIndex, false);
    };
    b.addEventListener('pointerup', up);
    b.addEventListener('pointercancel', up);
    b.addEventListener('lostpointercapture', up);
    b.addEventListener('contextmenu', function (ev) { ev.preventDefault(); });
    return b;
  }

  function bindJoystick(base, stick) {
    let pointerId = null;
    let maxDistance = 50;
    function update(ev) {
      const rect = base.getBoundingClientRect();
      maxDistance = Math.max(24, rect.width / 2 - 24);
      let dx = ev.clientX - (rect.left + rect.width / 2);
      let dy = ev.clientY - (rect.top + rect.height / 2);
      const dist = Math.sqrt(dx * dx + dy * dy);
      if (dist > maxDistance) { dx *= maxDistance / dist; dy *= maxDistance / dist; }
      stick.style.transform = 'translate(' + dx + 'px,' + dy + 'px)';
      state.x = Math.round((dx / maxDistance) * 127);
      state.y = Math.round((dy / maxDistance) * 127);
      state.hat = computeHat(dx, dy);
      sendReport();
    }
    base.addEventListener('pointerdown', function (ev) {
      if (!canSend()) return;
      ev.preventDefault();
      pointerId = ev.pointerId;
      try { base.setPointerCapture(pointerId); } catch (e) { /* ignore */ }
      stick.classList.add('active');
      update(ev);
    });
    base.addEventListener('pointermove', function (ev) {
      if (pointerId === null || ev.pointerId !== pointerId) return;
      ev.preventDefault();
      update(ev);
    });
    const end = function (ev) {
      if (pointerId === null) return;
      if (ev && ev.pointerId !== undefined && ev.pointerId !== pointerId) return;
      pointerId = null;
      stick.classList.remove('active');
      stick.style.transform = 'translate(0px,0px)';
      state.x = 0; state.y = 0; state.hat = 8;
      sendReport();
    };
    base.addEventListener('pointerup', end);
    base.addEventListener('pointercancel', end);
    base.addEventListener('lostpointercapture', end);
    window.addEventListener('blur', end);
  }

  function destroyPanel() {
    if (panel && panel.parentNode) panel.parentNode.removeChild(panel);
    panel = null;
  }

  function enable() {
    if (!canSend()) return;
    if (!ensureDevice()) { window.WSToast(i18n.t('conn_closed'), 'warning'); return; }
    active = true;
    resetState();
    createPanel();
    if (btn) { btn.classList.add('is-active'); btn.setAttribute('aria-pressed', 'true'); }
  }

  function disable() {
    resetState();
    sendReport();
    if (created) P.sendOrdered(P.uhidDestroyPacket(UHID_ID));
    created = false;
    boundChannel = null;
    active = false;
    destroyPanel();
    if (btn) { btn.classList.remove('is-active'); btn.setAttribute('aria-pressed', 'false'); }
  }

  function toggle() { if (active) disable(); else enable(); }

  function init(options) {
    if (initialized) return;
    initialized = true;
    enabled = !!(options && options.canControl !== false && options.canUhid !== false);
    btn = document.getElementById('btnUhidGamepad');
    if (btn) {
      btn.addEventListener('click', toggle);
      if (!enabled) btn.classList.add('hidden');
    }
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'hidden' && active) disable();
    });
  }

  function setEnabled(value) { enabled = !!value; if (!enabled && active) disable(); }
  function destroy() { if (active) disable(); enabled = false; initialized = false; }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'uhid_gamepad', init: init, setEnabled: setEnabled, destroy: destroy,
    releaseAll: function () { if (active) { resetState(); sendReport(); } },
    isActive: function () { return active; }
  });
})();
