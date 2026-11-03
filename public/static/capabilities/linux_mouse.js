/* ==========================================================================
   Input capability: relative mouse for Linux (X11/Wayland) drivers.
   Uses Pointer Lock + the 18-byte relative mouse packet. Initialised only when
   the negotiated driver reports is_linux && can_control.
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const MOVE_BATCH_MS = 16;

  let initialized = false;
  let enabled = false;
  let locked = false;
  let buttons = 0; // 1 left, 2 right, 4 middle
  let pending = { x: 0, y: 0, wheelX: 0, wheelY: 0 };
  let scheduled = false;
  let video = null;

  function canSend() {
    return enabled && !(window.WSInput && window.WSInput.canSend === false);
  }

  function flush() {
    scheduled = false;
    if (!canSend()) { pending = { x: 0, y: 0, wheelX: 0, wheelY: 0 }; return; }
    if (!pending.x && !pending.y && !pending.wheelX && !pending.wheelY) return;
    P.sendUnordered(P.mousePacket(P.ACTION.MOVE, pending.x, pending.y, buttons, pending.wheelX, pending.wheelY));
    pending.x = 0; pending.y = 0; pending.wheelX = 0; pending.wheelY = 0;
  }

  function schedule() {
    if (scheduled) return;
    scheduled = true;
    setTimeout(flush, MOVE_BATCH_MS);
  }

  function onPointerLockChange() {
    locked = document.pointerLockElement === video;
    if (!locked) {
      // Release everything so the remote pointer cannot stay pressed.
      if (buttons) {
        P.sendUnordered(P.mousePacket(P.ACTION.UP, 0, 0, buttons, 0, 0));
        buttons = 0;
      }
    }
    if (window.WSInput && typeof window.WSInput.onPointerLock === 'function') {
      window.WSInput.onPointerLock(locked);
    }
  }

  function requestLock() {
    if (!video) return;
    const fn = video.requestPointerLock || video.mozRequestPointerLock || video.webkitRequestPointerLock;
    if (!fn) return;
    try {
      const result = fn.call(video);
      if (result && typeof result.catch === 'function') result.catch(function () { /* denied */ });
    } catch (e) { /* ignore */ }
  }

  function onMouseDown(ev) {
    if (!canSend()) return;
    if (!locked) {
      requestLock();
      return;
    }
    ev.preventDefault();
    ev.stopPropagation();
    flush();
    let mask = 0;
    if (ev.button === 0) mask = 1;
    else if (ev.button === 2) mask = 2;
    else if (ev.button === 1) mask = 4;
    if (!mask) return;
    buttons |= mask;
    P.sendUnordered(P.mousePacket(P.ACTION.DOWN, 0, 0, buttons, 0, 0));
  }

  function onMouseUp(ev) {
    if (!canSend() || !locked) return;
    ev.preventDefault();
    ev.stopPropagation();
    flush();
    let mask = 0;
    if (ev.button === 0) mask = 1;
    else if (ev.button === 2) mask = 2;
    else if (ev.button === 1) mask = 4;
    if (!mask) return;
    P.sendUnordered(P.mousePacket(P.ACTION.UP, 0, 0, mask, 0, 0));
    buttons &= ~mask;
  }

  function onMouseMove(ev) {
    if (!canSend() || !locked) return;
    const dx = ev.movementX || ev.mozMovementX || ev.webkitMovementX || 0;
    const dy = ev.movementY || ev.mozMovementY || ev.webkitMovementY || 0;
    if (!dx && !dy) return;
    pending.x += dx;
    pending.y += dy;
    schedule();
  }

  function onWheel(ev) {
    if (!canSend() || !locked) return;
    if (window.isUHIDMouseEnabled) return;
    ev.preventDefault();
    pending.wheelX += Math.sign(ev.deltaX);
    pending.wheelY += -Math.sign(ev.deltaY);
    schedule();
  }

  function releaseAll() {
    if (buttons && canSend()) P.sendUnordered(P.mousePacket(P.ACTION.UP, 0, 0, buttons, 0, 0));
    buttons = 0;
  }

  function init() {
    if (initialized) return;
    video = document.getElementById('remoteVideo');
    if (!video) return;
    initialized = true;
    enabled = true;
    video.addEventListener('mousedown', onMouseDown);
    document.addEventListener('mousemove', onMouseMove);
    document.addEventListener('mouseup', onMouseUp);
    document.addEventListener('wheel', onWheel, { passive: false });
    document.addEventListener('pointerlockchange', onPointerLockChange);
    document.addEventListener('mozpointerlockchange', onPointerLockChange);
    document.addEventListener('webkitpointerlockchange', onPointerLockChange);
    document.addEventListener('contextmenu', function (ev) {
      if (locked) { ev.preventDefault(); ev.stopPropagation(); }
    });
    window.addEventListener('blur', releaseAll);
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'hidden') releaseAll();
    });
  }

  function setEnabled(value) {
    enabled = !!value;
    if (!enabled) {
      releaseAll();
      document.exitPointerLock && document.exitPointerLock();
    }
  }

  function destroy() { releaseAll(); enabled = false; initialized = false; }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'linux_mouse', init: init, setEnabled: setEnabled, destroy: destroy,
    releaseAll: releaseAll, requiresLinux: true
  });
})();
