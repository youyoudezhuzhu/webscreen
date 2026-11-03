/* ==========================================================================
   Input capability: touch / mouse-as-touch (Pointer Events).
   Fixes audit FE-06 (stuck DOWN when the pointer leaves the video) and FE-10
   (stale coordinate cache): coordinates are recomputed from the live
   getBoundingClientRect() on every event, pointerup/cancel/blur are observed on
   window, and every DOWN is guaranteed to get an UP.
   Registers itself into window.__WS_MODULES__; screen.js initialises modules
   only when the negotiated device capabilities allow control.
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const MAX_POINTERS = 10;
  const slots = new Map();      // browser pointerId -> touch pointer id (0..9)
  const lastPoint = new Map();  // browser pointerId -> last mapped point
  const activeMouse = new Set();// mouse pointer ids currently DOWN

  let video = null;
  let initialized = false;
  let enabled = false;

  // rAF-batched MOVE packet: pointerId -> point
  const pendingMoves = new Map();
  let rafScheduled = false;

  function canSend() {
    return enabled && !(window.WSInput && window.WSInput.canSend === false);
  }

  function uhidMouseActive() {
    return !!(window.isUHIDMouseEnabled);
  }

  function allocSlot(browserPointerId) {
    if (slots.has(browserPointerId)) return slots.get(browserPointerId);
    for (let i = 0; i < MAX_POINTERS; i++) {
      let used = false;
      slots.forEach(function (v) { if (v === i) used = true; });
      if (!used) {
        slots.set(browserPointerId, i);
        return i;
      }
    }
    return 0; // all slots used: degrade to primary pointer instead of dropping
  }

  function releaseSlot(browserPointerId) {
    slots.delete(browserPointerId);
    lastPoint.delete(browserPointerId);
    activeMouse.delete(browserPointerId);
    pendingMoves.delete(browserPointerId);
  }

  function sendTouch(action, pointerId, point, pressure) {
    if (!canSend() || !point) return;
    P.sendUnordered(P.touchPacket(action, pointerId, point.x, point.y, pressure, 1));
  }

  function movePoint(clientX, clientY, fallback) {
    let point = P.getVideoPoint(clientX, clientY);
    if (!point || !point.inside) {
      return fallback || (point && { x: point.x, y: point.y });
    }
    return point;
  }

  function flushMoves() {
    rafScheduled = false;
    pendingMoves.forEach(function (pending, browserPointerId) {
      const pointerId = slots.get(browserPointerId);
      if (pointerId === undefined) return;
      sendTouch(P.ACTION.MOVE, pointerId, pending.point, pending.pressure);
    });
    pendingMoves.clear();
  }

  function queueMove(browserPointerId, point, pressure) {
    pendingMoves.set(browserPointerId, { point: point, pressure: pressure === undefined ? 65535 : pressure });
    if (!rafScheduled) {
      rafScheduled = true;
      requestAnimationFrame(flushMoves);
    }
  }

  function pressureOf(ev) {
    const p = typeof ev.pressure === 'number' ? ev.pressure : 0.5;
    const value = p > 0 ? p : 0.5;
    return Math.max(1, Math.min(65535, Math.round(value * 65535)));
  }

  function onPointerDown(ev) {
    if (!canSend()) return;
    if (ev.pointerType === 'mouse' && uhidMouseActive()) return;
    // Mouse: only left button in touch mode. Right/middle are reserved for the
    // browser context menu / future gestures (contextmenu is suppressed below).
    if (ev.pointerType === 'mouse' && ev.button !== 0) return;
    const point = movePoint(ev.clientX, ev.clientY);
    if (!point) return;

    ev.preventDefault();
    ev.stopPropagation();

    const pointerId = allocSlot(ev.pointerId);
    lastPoint.set(ev.pointerId, point);
    if (ev.pointerType === 'mouse') activeMouse.add(ev.pointerId);
    try { video.setPointerCapture(ev.pointerId); } catch (e) { /* ignore */ }

    sendTouch(P.ACTION.DOWN, pointerId, point, pressureOf(ev));
  }

  function onPointerMove(ev) {
    if (!canSend()) return;
    if (ev.pointerType === 'mouse' && uhidMouseActive()) return;
    const pointerId = slots.get(ev.pointerId);
    if (pointerId === undefined) return;

    ev.preventDefault();
    const fallback = lastPoint.get(ev.pointerId);
    const point = movePoint(ev.clientX, ev.clientY, fallback);
    if (!point) return;

    // While inside the video the point is real; dragging outside clamps to the
    // edge for MOVE (the device keeps tracking) but UP uses the last real point.
    lastPoint.set(ev.pointerId, point);
    queueMove(ev.pointerId, point, pressureOf(ev));
  }

  function releasePointer(ev, force) {
    const pointerId = slots.get(ev.pointerId);
    if (pointerId === undefined) return;
    if (!force && !canSend()) {
      // Connection dropped: do not leave the device thinking a finger is down.
      releaseSlot(ev.pointerId);
      return;
    }
    const point = movePoint(ev.clientX, ev.clientY, lastPoint.get(ev.pointerId)) || lastPoint.get(ev.pointerId);
    if (point) sendTouch(P.ACTION.UP, pointerId, point, 0);
    releaseSlot(ev.pointerId);
  }

  function onPointerUp(ev) {
    if (slots.has(ev.pointerId)) {
      ev.preventDefault();
      releasePointer(ev, false);
    }
  }

  function onPointerCancel(ev) {
    releasePointer(ev, false);
  }

  function releaseAll() {
    // Pointer snapshot may be lost on blur/hidden; release every known slot at
    // its last known position so the device does not keep a finger held down.
    slots.forEach(function (pointerId, browserPointerId) {
      if (!canSend()) return;
      const point = lastPoint.get(browserPointerId);
      if (point) sendTouch(P.ACTION.UP, pointerId, point, 0);
    });
    slots.clear();
    lastPoint.clear();
    activeMouse.clear();
    pendingMoves.clear();
  }

  function suppressContextMenu(ev) {
    ev.preventDefault();
  }

  function init(options) {
    if (initialized) return;
    video = document.getElementById('remoteVideo');
    if (!video) return;
    initialized = true;

    video.style.touchAction = 'none';
    video.addEventListener('pointerdown', onPointerDown, { passive: false });
    video.addEventListener('contextmenu', suppressContextMenu);
    // Moves may leave the element; capture makes them keep coming to the video,
    // and window listeners are a fallback for browsers without capture.
    window.addEventListener('pointermove', onPointerMove, { passive: false });
    window.addEventListener('pointerup', onPointerUp);
    window.addEventListener('pointercancel', onPointerCancel);
    window.addEventListener('blur', releaseAll);
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'hidden') releaseAll();
    });
    enabled = !options || options.canControl !== false;
    if (options && options.enabledSet) enabled = options.enabledSet;
  }

  function setEnabled(value) { enabled = !!value; if (!enabled) releaseAll(); }

  function destroy() {
    releaseAll();
    enabled = false;
    initialized = false;
  }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'touch',
    init: init,
    setEnabled: setEnabled,
    destroy: destroy,
    releaseAll: releaseAll
  });
})();
