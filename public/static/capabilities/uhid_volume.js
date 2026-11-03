/* ==========================================================================
   UHID volume keys — kernel-level virtual Consumer Control device.
   Why not the scrcpy key injection path: some system UI filters injected
   events. UHID appears to Android exactly like a physical external keyboard,
   so it works on system-level screens too. Device id 3 (1=keyboard, 2=mouse,
   4=gamepad). Report bit0 = volume up, bit1 = volume down.
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const UHID_ID = 3;
  const UHID_NAME = 'Virtual Volume Keys';
  const VENDOR = 0x18d1;
  const PRODUCT = 0x0003;
  const BIT_UP = 0x01;
  const BIT_DOWN = 0x02;

  const DESCRIPTOR = new Uint8Array([
    0x05, 0x0C,       // Usage Page (Consumer)
    0x09, 0x01,       // Usage (Consumer Control)
    0xA1, 0x01,       // Collection (Application)
    0x15, 0x00,       //   Logical Minimum (0)
    0x25, 0x01,       //   Logical Maximum (1)
    0x75, 0x01,       //   Report Size (1)
    0x95, 0x02,       //   Report Count (2)
    0x09, 0xE9,       //   Usage (Volume Increment)
    0x09, 0xEA,       //   Usage (Volume Decrement)
    0x81, 0x02,       //   Input (Data,Var,Abs)
    0x95, 0x06,       //   Report Count (6)
    0x81, 0x01,       //   Input (Const,Array,Abs)
    0xC0              // End Collection
  ]);

  let created = false;
  let boundChannel = null;
  const timers = [];

  function channel() {
    return P.orderedChannel();
  }

  function available() {
    return P.transportOpen ? P.transportOpen() : !!P.orderedChannel();
  }

  function send(payload) {
    if (!P.sendOrdered(payload)) return false;
    return true;
  }

  function ensureDevice() {
    if (!available()) return false;
    const ch = channel();
    if (ch) {
      if (ch !== boundChannel) {
        boundChannel = ch;
        created = false;
      }
    } else {
      boundChannel = null;
    }
    if (created) return true;
    if (!send(P.uhidCreatePacket(UHID_ID, UHID_NAME, DESCRIPTOR, VENDOR, PRODUCT))) return false;
    created = true;
    return true;
  }

  function input(report) {
    send(P.uhidInputPacket(UHID_ID, new Uint8Array([report])));
  }

  function press(direction) {
    const fresh = !created;
    if (!ensureDevice()) return false;
    const bit = direction === 'down' ? BIT_DOWN : BIT_UP;
    const start = fresh ? 150 : 0;
    timers.push(setTimeout(function () { input(bit); }, start));
    timers.push(setTimeout(function () { input(0); }, start + 100));
    return true;
  }

  function destroyDevice() {
    timers.forEach(clearTimeout);
    timers.length = 0;
    if (!created) return;
    send(P.uhidDestroyPacket(UHID_ID));
    created = false;
    boundChannel = null;
  }

  function releaseAll() {
    if (created) input(0);
  }

  window.uhidVolumePress = press;
  window.uhidVolumeDestroy = destroyDevice;

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'uhid_volume',
    init: function () { /* lazy: device is created on the first press */ },
    destroy: destroyDevice,
    releaseAll: releaseAll
  });
})();
