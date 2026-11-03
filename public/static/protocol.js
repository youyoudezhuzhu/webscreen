/* ==========================================================================
   WebScreen protocol.js — binary control packets + coordinate geometry.
   The packet layouts are the contract with Go (sdriver/scrcpy/messages.go);
   they MUST NOT change. Shared by every input capability so there is exactly
   one implementation (audit FE-34).
   ========================================================================== */
(function () {
  'use strict';

  const TYPE = {
    KEY: 0x00,
    MOUSE: 0x01,
    TOUCH: 0x02,
    SCROLL: 0x03,
    GET_CLIPBOARD: 0x08,
    SET_CLIPBOARD: 0x09,
    ROTATE: 0x0B,
    UHID_CREATE: 12,
    UHID_INPUT: 13,
    UHID_DESTROY: 14,
    CLIPBOARD_DATA: 0x17,
    REQUEST_KEYFRAME: 0x63,
    TEXT_MESSAGE: 0x64
  };

  const ACTION = { DOWN: 0, UP: 1, MOVE: 2 };

  // Android KEYCODEs used by the workbench action bar and physical keyboard.
  const KEYCODE = {
    HOME: 3, BACK: 4, CALL: 5, ENDCALL: 6,
    VOLUME_UP: 24, VOLUME_DOWN: 25, POWER: 26, CAMERA: 27, CLEAR: 28,
    A: 29, Z: 54, COMMA: 55, PERIOD: 56, ALT_LEFT: 57, ALT_RIGHT: 58,
    SHIFT_LEFT: 59, SHIFT_RIGHT: 60, TAB: 61, SPACE: 62, ENTER: 66,
    BACKSPACE: 67, GRAVE: 68, MINUS: 69, EQUALS: 70, LEFT_BRACKET: 71,
    RIGHT_BRACKET: 72, BACKSLASH: 73, SEMICOLON: 74, APOSTROPHE: 75,
    SLASH: 76, AT: 77, PLUS: 81, MENU: 82, NOTIFICATION: 83, SEARCH: 84,
    MEDIA_PLAY_PAUSE: 85, MEDIA_STOP: 86, MEDIA_NEXT: 87, MEDIA_PREVIOUS: 88,
    MUTE: 91, PAGE_UP: 92, PAGE_DOWN: 93, ESCAPE: 111,
    FORWARD_DEL: 112, CTRL_LEFT: 113, CTRL_RIGHT: 114, CAPS_LOCK: 115,
    META_LEFT: 117, META_RIGHT: 118, SYSRQ: 120, MOVE_HOME: 122,
    MOVE_END: 123, INSERT: 124, FORWARD: 125, MEDIA_PLAY: 126,
    MEDIA_PAUSE: 127, MEDIA_CLOSE: 128, MEDIA_EJECT: 129,
    F1: 131, F2: 132, F3: 133, F4: 134, F5: 135, F6: 136, F7: 137,
    F8: 138, F9: 139, F10: 140, F11: 141, F12: 142,
    NUM_LOCK: 143, NUMPAD_0: 144, NUMPAD_1: 145, NUMPAD_2: 146,
    NUMPAD_3: 147, NUMPAD_4: 148, NUMPAD_5: 149, NUMPAD_6: 150,
    NUMPAD_7: 151, NUMPAD_8: 152, NUMPAD_9: 153, NUMPAD_DIVIDE: 154,
    NUMPAD_MULTIPLY: 155, NUMPAD_SUBTRACT: 156, NUMPAD_ADD: 157,
    NUMPAD_DOT: 158, NUMPAD_COMMA: 159, NUMPAD_ENTER: 160,
    NUMPAD_EQUALS: 161, NUMPAD_LEFT_PAREN: 162, NUMPAD_RIGHT_PAREN: 163,
    APP_SWITCH: 187, ASSIST: 219, BRIGHTNESS_DOWN: 220, BRIGHTNESS_UP: 221,
    MEDIA_AUDIO_TRACK: 222, SLEEP: 223, WAKEUP: 224, MENU_ALT: 82,
    SOFT_LEFT: 1, SOFT_RIGHT: 2
  };

  /** Key code (u16) → Android keycode, sharing the keyboard.js mapping. */
  const KEY_MAP = {
    Enter: KEYCODE.ENTER,
    Backspace: KEYCODE.BACKSPACE,
    Delete: KEYCODE.FORWARD_DEL,
    Escape: KEYCODE.ESCAPE,
    Home: KEYCODE.HOME,
    Tab: KEYCODE.TAB,
    Space: KEYCODE.SPACE,
    ArrowUp: 19, ArrowDown: 20, ArrowLeft: 21, ArrowRight: 22,
    ShiftLeft: KEYCODE.SHIFT_LEFT, ShiftRight: KEYCODE.SHIFT_RIGHT,
    ControlLeft: KEYCODE.CTRL_LEFT, ControlRight: KEYCODE.CTRL_RIGHT,
    AltLeft: KEYCODE.ALT_LEFT, AltRight: KEYCODE.ALT_RIGHT,
    MetaLeft: KEYCODE.META_LEFT, MetaRight: KEYCODE.META_RIGHT,
    CapsLock: KEYCODE.CAPS_LOCK,
    PageUp: KEYCODE.PAGE_UP, PageDown: KEYCODE.PAGE_DOWN,
    End: KEYCODE.MOVE_END, Insert: KEYCODE.INSERT,
    Minus: KEYCODE.MINUS, Equal: KEYCODE.EQUALS,
    BracketLeft: KEYCODE.LEFT_BRACKET, BracketRight: KEYCODE.RIGHT_BRACKET,
    Backslash: KEYCODE.BACKSLASH, Semicolon: KEYCODE.SEMICOLON,
    Quote: KEYCODE.APOSTROPHE, Backquote: KEYCODE.GRAVE,
    Comma: KEYCODE.COMMA, Period: KEYCODE.PERIOD, Slash: KEYCODE.SLASH,
    F1: KEYCODE.F1, F2: KEYCODE.F2, F3: KEYCODE.F3, F4: KEYCODE.F4,
    F5: KEYCODE.F5, F6: KEYCODE.F6, F7: KEYCODE.F7, F8: KEYCODE.F8,
    F9: KEYCODE.F9, F10: KEYCODE.F10, F11: KEYCODE.F11, F12: KEYCODE.F12
  };
  for (let i = 0; i < 26; i++) KEY_MAP['Key' + String.fromCharCode(65 + i)] = KEYCODE.A + i;
  for (let i = 0; i < 10; i++) KEY_MAP['Digit' + i] = 7 + i;
  for (let i = 0; i < 10; i++) KEY_MAP['Numpad' + i] = KEYCODE.NUMPAD_0 + i;

  /* ------------------------------------------------------------- packets */
  function keyPacket(action, keyCode) {
    const buffer = new ArrayBuffer(4);
    const view = new DataView(buffer);
    view.setUint8(0, TYPE.KEY);
    view.setUint8(1, action);
    view.setUint16(2, keyCode);
    return buffer;
  }

  function rotatePacket() {
    const buffer = new ArrayBuffer(1);
    new DataView(buffer).setUint8(0, TYPE.ROTATE);
    return buffer;
  }

  function touchPacket(action, pointerId, x, y, pressure, buttons) {
    const buffer = new ArrayBuffer(10);
    const view = new DataView(buffer);
    view.setUint8(0, TYPE.TOUCH);
    view.setUint8(1, action);
    view.setUint8(2, pointerId & 0xff);
    view.setUint16(3, clampU16(x));
    view.setUint16(5, clampU16(y));
    view.setUint16(7, clampU16(pressure === undefined ? 65535 : pressure));
    view.setUint8(9, buttons === undefined ? 1 : buttons);
    return buffer;
  }

  function scrollPacket(x, y, hScroll, vScroll, buttons) {
    const buffer = new ArrayBuffer(10);
    const view = new DataView(buffer);
    view.setUint8(0, TYPE.SCROLL);
    view.setUint16(1, clampU16(x));
    view.setUint16(3, clampU16(y));
    view.setInt16(5, clampI16(hScroll));
    view.setInt16(7, clampI16(vScroll));
    view.setUint8(9, buttons || 0);
    return buffer;
  }

  // Relative Linux mouse packet (18 bytes, big endian), Go: sdriver/linux.
  function mousePacket(action, deltaX, deltaY, buttons, wheelDeltaX, wheelDeltaY) {
    const buffer = new ArrayBuffer(18);
    const view = new DataView(buffer);
    view.setUint8(0, TYPE.MOUSE);
    view.setUint8(1, action);
    view.setInt32(2, deltaX | 0, false);
    view.setInt32(6, deltaY | 0, false);
    view.setUint32(10, buttons >>> 0, false);
    view.setInt16(14, clampI16(wheelDeltaX || 0), false);
    view.setInt16(16, clampI16(wheelDeltaY || 0), false);
    return buffer;
  }

  function clipboardGetPacket() {
    const packet = new Uint8Array(2);
    packet[0] = TYPE.GET_CLIPBOARD;
    packet[1] = 0; // COPY_KEY_NONE
    return packet;
  }

  function clipboardSetPacket(text, paste) {
    const data = new TextEncoder().encode(String(text === undefined ? '' : text));
    const packet = new Uint8Array(1 + 8 + 1 + 4 + data.length);
    const view = new DataView(packet.buffer);
    packet[0] = TYPE.SET_CLIPBOARD;
    view.setBigUint64(1, 0n, false);
    packet[9] = paste === false ? 0 : 1;
    view.setUint32(10, data.length, false);
    packet.set(data, 14);
    return packet;
  }

  /** Generic UHID create message: Type(1) ID(2) Vendor(2) Product(2) NameLen(1) Name DescLen(2) Desc. */
  function uhidCreatePacket(id, name, descriptor, vendor, product) {
    const nameBytes = new TextEncoder().encode(String(name)).slice(0, 255);
    const buffer = new ArrayBuffer(8 + nameBytes.length + 2 + descriptor.length);
    const view = new DataView(buffer);
    const bytes = new Uint8Array(buffer);
    let offset = 0;
    view.setUint8(offset, TYPE.UHID_CREATE); offset += 1;
    view.setUint16(offset, id); offset += 2;
    view.setUint16(offset, vendor === undefined ? 0x18d1 : vendor); offset += 2;
    view.setUint16(offset, product === undefined ? 0x0001 : product); offset += 2;
    view.setUint8(offset, nameBytes.length); offset += 1;
    bytes.set(nameBytes, offset); offset += nameBytes.length;
    view.setUint16(offset, descriptor.length); offset += 2;
    bytes.set(descriptor, offset);
    return buffer;
  }

  function uhidInputPacket(id, report) {
    const reportBytes = report instanceof Uint8Array ? report : new Uint8Array(report);
    const buffer = new ArrayBuffer(1 + 2 + 2 + reportBytes.length);
    const view = new DataView(buffer);
    let offset = 0;
    view.setUint8(offset, TYPE.UHID_INPUT); offset += 1;
    view.setUint16(offset, id); offset += 2;
    view.setUint16(offset, reportBytes.length); offset += 2;
    new Uint8Array(buffer).set(reportBytes, offset);
    return buffer;
  }

  function uhidDestroyPacket(id) {
    const buffer = new ArrayBuffer(3);
    const view = new DataView(buffer);
    view.setUint8(0, TYPE.UHID_DESTROY);
    view.setUint16(1, id);
    return buffer;
  }

  function requestKeyframePacket() {
    const buffer = new ArrayBuffer(2);
    const view = new DataView(buffer);
    view.setUint8(0, TYPE.REQUEST_KEYFRAME);
    view.setUint8(1, 0);
    return buffer;
  }

  /* ------------------------------------------------------------ channels */
  function orderedChannel() {
    const ch = window.dataChannelOrdered;
    return ch && ch.readyState === 'open' ? ch : null;
  }

  function unorderedChannel() {
    const ch = window.dataChannelUnordered;
    return ch && ch.readyState === 'open' ? ch : null;
  }

  function wsOpen() {
    const ws = window.ws;
    return window.wsTransport && ws && ws.readyState === 1 ? ws : null;
  }

  /** True when input can be sent: WebRTC data channel or WebSocket transport
   *  (remote / FN Connect mode has no data channel). */
  function transportOpen() {
    return !!orderedChannel() || !!wsOpen();
  }

  function sendOrdered(payload) {
    const ch = orderedChannel();
    if (ch) {
      try { ch.send(payload); return true; } catch (e) { /* fall through */ }
    }
    // Remote / FN Connect mode: the signalling WebSocket carries input events.
    const ws = wsOpen();
    if (!ws) return false;
    try { ws.send(payload); return true; } catch (e) { return false; }
  }

  function sendUnordered(payload) {
    const ch = unorderedChannel();
    if (ch) {
      try { ch.send(payload); return true; } catch (e) { /* fall through */ }
    }
    // WebSocket is ordered, so unordered (mouse move) events ride the same link.
    const ws = wsOpen();
    if (!ws) return false;
    try { ws.send(payload); return true; } catch (e) { return false; }
  }

  // Legacy name still used by a few capability modules.
  function sendDataChannelMessage(channel, payload) {
    if (!channel || channel.readyState !== 'open') return false;
    try { channel.send(payload); return true; } catch (e) { return false; }
  }

  /** Request a key frame over the signalling WebSocket (binary 0x63). */
  function requestKeyframe() {
    const ws = window.ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) return false;
    try { ws.send(requestKeyframePacket()); return true; } catch (e) { return false; }
  }

  /* ------------------------------------------------------------ geometry */
  function clampU16(v) {
    const n = Math.round(Number(v) || 0);
    return n < 0 ? 0 : n > 65535 ? 65535 : n;
  }
  function clampI16(v) {
    const n = Math.round(Number(v) || 0);
    return n < -32768 ? -32768 : n > 32767 ? 32767 : n;
  }

  /**
   * Map a viewport coordinate to video pixel coordinates.
   * Computed on every event from getBoundingClientRect() + videoWidth/Height so
   * window resizes, scrolling, letterboxing and zoom can never leave a stale
   * cache behind (audit FE-10). Returns null when there is no video yet.
   */
  function getVideoPoint(clientX, clientY) {
    const video = document.getElementById('remoteVideo');
    if (!video || !video.videoWidth || !video.videoHeight) return null;
    const rect = video.getBoundingClientRect();
    if (!rect.width || !rect.height) return null;
    const vw = video.videoWidth;
    const vh = video.videoHeight;
    // object-fit: contain → rendered content may be smaller than the element.
    const scale = Math.min(rect.width / vw, rect.height / vh);
    const drawWidth = vw * scale;
    const drawHeight = vh * scale;
    const originX = rect.left + (rect.width - drawWidth) / 2;
    const originY = rect.top + (rect.height - drawHeight) / 2;
    const x = ((clientX - originX) / drawWidth) * vw;
    const y = ((clientY - originY) / drawHeight) * vh;
    return {
      x: Math.max(0, Math.min(vw - 1, Math.round(x))),
      y: Math.max(0, Math.min(vh - 1, Math.round(y))),
      inside: clientX >= originX && clientX <= originX + drawWidth &&
        clientY >= originY && clientY <= originY + drawHeight,
      videoWidth: vw,
      videoHeight: vh
    };
  }

  /** Size that fits the video into the viewport preserving aspect ratio. */
  function fitVideoSize(viewportWidth, viewportHeight, vw, vh) {
    if (!vw || !vh) return { width: 0, height: 0 };
    const scale = Math.min(viewportWidth / vw, viewportHeight / vh);
    return { width: Math.max(1, Math.floor(vw * scale)), height: Math.max(1, Math.floor(vh * scale)) };
  }

  // Legacy helpers expected by older code paths.
  function updateVideoCache() {
    return !!(document.getElementById('remoteVideo') && document.getElementById('remoteVideo').videoWidth);
  }
  window.updateVideoCache = updateVideoCache;
  window.getScreenCoordinates = getVideoPoint;

  window.WSProto = {
    TYPE: TYPE,
    ACTION: ACTION,
    KEYCODE: KEYCODE,
    KEY_MAP: KEY_MAP,
    keyPacket: keyPacket,
    rotatePacket: rotatePacket,
    touchPacket: touchPacket,
    scrollPacket: scrollPacket,
    mousePacket: mousePacket,
    clipboardGetPacket: clipboardGetPacket,
    clipboardSetPacket: clipboardSetPacket,
    uhidCreatePacket: uhidCreatePacket,
    uhidInputPacket: uhidInputPacket,
    uhidDestroyPacket: uhidDestroyPacket,
    requestKeyframePacket: requestKeyframePacket,
    orderedChannel: orderedChannel,
    unorderedChannel: unorderedChannel,
    sendOrdered: sendOrdered,
  transportOpen: transportOpen,
    sendUnordered: sendUnordered,
    sendDataChannelMessage: sendDataChannelMessage,
    requestKeyframe: requestKeyframe,
    getVideoPoint: getVideoPoint,
    fitVideoSize: fitVideoSize,
    clampU16: clampU16,
    clampI16: clampI16
  };
})();
