/* ==========================================================================
   Input capability: mouse wheel → scrcpy scroll events.
   Single entry point: when the UHID relative mouse is enabled that module owns
   the wheel, so a wheel tick is never sent twice (audit FE-16). Wheel deltas are
   clamped to int16 and batched per animation frame.
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const DEFAULT_SENSITIVITY = 1;

  let initialized = false;
  let enabled = false;
  let video = null;
  let pending = { x: 0, y: 0, h: 0, v: 0, hasPoint: false };
  let scheduled = false;

  function canSend() {
    return enabled && !(window.WSInput && window.WSInput.canSend === false);
  }

  function sensitivity() {
    const settings = window.WSStore ? window.WSStore.getSettings() : null;
    const raw = settings && Number(settings.scrollSensitivity);
    const value = isFinite(raw) && raw > 0 ? raw : DEFAULT_SENSITIVITY;
    return Math.max(0.2, Math.min(5, value));
  }

  function flush() {
    scheduled = false;
    if (!pending.h && !pending.v) return;
    if (!pending.hasPoint) return;
    if (!canSend()) { pending.h = 0; pending.v = 0; return; }
    P.sendUnordered(P.scrollPacket(pending.x, pending.y, P.clampI16(pending.h), P.clampI16(pending.v), 0));
    pending.h = 0;
    pending.v = 0;
  }

  function onWheel(ev) {
    if (!canSend()) return;
    if (window.isUHIDMouseEnabled) return; // uhid_mouse.js handles the wheel
    const point = P.getVideoPoint(ev.clientX, ev.clientY);
    if (!point) return;
    ev.preventDefault();
    ev.stopPropagation();

    const scale = sensitivity() * 30;
    pending.x = point.x;
    pending.y = point.y;
    pending.hasPoint = true;
    // Normalise wheel units across deltaMode values, then clamp the total to
    // the int16 range so a big trackpad flick cannot wrap to the reverse
    // direction.
    const unit = ev.deltaMode === 1 ? 16 : ev.deltaMode === 2 ? 400 : 1;
    pending.h = P.clampI16(pending.h + Math.round(ev.deltaX * unit * scale));
    pending.v = P.clampI16(pending.v + Math.round(-ev.deltaY * unit * scale));
    if (!scheduled) {
      scheduled = true;
      requestAnimationFrame(flush);
    }
  }

  function init(options) {
    if (initialized) return;
    video = document.getElementById('remoteVideo');
    if (!video) return;
    initialized = true;
    enabled = !!(options && options.canControl !== false);
    video.addEventListener('wheel', onWheel, { passive: false });
  }

  function setEnabled(value) { enabled = !!value; if (!enabled) { pending.h = 0; pending.v = 0; } }
  function destroy() { enabled = false; initialized = false; }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'scroll', init: init, setEnabled: setEnabled, destroy: destroy
  });
})();
