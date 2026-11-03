/* ==========================================================================
   UHID keyboard + on-screen virtual keyboard.
   The HID report carries real modifier state, so Ctrl+C / Shift+A / Alt+Tab
   combos work (audit FE-18/19/31). The virtual keyboard is draggable,
   collapsible, resizable, remembers its position, has a function-key row,
   modifier locks, long-press repeat and a text-injection row that pastes text
   through the existing clipboard protocol. Hiding the panel releases every key.
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const UHID_ID = 1;
  const UHID_NAME = 'Virtual Keyboard';
  const VENDOR = 0x18d1;
  const PRODUCT = 0x0001;

  const DESCRIPTOR = new Uint8Array([
    0x05, 0x01, 0x09, 0x06, 0xA1, 0x01, 0x05, 0x07, 0x19, 0xE0,
    0x29, 0xE7, 0x15, 0x00, 0x25, 0x01, 0x75, 0x01, 0x95, 0x08,
    0x81, 0x02, 0x95, 0x01, 0x75, 0x08, 0x81, 0x01, 0x95, 0x05,
    0x75, 0x01, 0x05, 0x08, 0x19, 0x01, 0x29, 0x05, 0x91, 0x02,
    0x95, 0x01, 0x75, 0x03, 0x91, 0x01, 0x95, 0x06, 0x75, 0x08,
    0x15, 0x00, 0x25, 0x65, 0x05, 0x07, 0x19, 0x00, 0x29, 0x65,
    0x81, 0x00, 0xC0
  ]);

  const KEY_MAP = {
    KeyA: 0x04, KeyB: 0x05, KeyC: 0x06, KeyD: 0x07, KeyE: 0x08, KeyF: 0x09,
    KeyG: 0x0A, KeyH: 0x0B, KeyI: 0x0C, KeyJ: 0x0D, KeyK: 0x0E, KeyL: 0x0F,
    KeyM: 0x10, KeyN: 0x11, KeyO: 0x12, KeyP: 0x13, KeyQ: 0x14, KeyR: 0x15,
    KeyS: 0x16, KeyT: 0x17, KeyU: 0x18, KeyV: 0x19, KeyW: 0x1A, KeyX: 0x1B,
    KeyY: 0x1C, KeyZ: 0x1D,
    Digit1: 0x1E, Digit2: 0x1F, Digit3: 0x20, Digit4: 0x21, Digit5: 0x22,
    Digit6: 0x23, Digit7: 0x24, Digit8: 0x25, Digit9: 0x26, Digit0: 0x27,
    Enter: 0x28, Escape: 0x29, Backspace: 0x2A, Tab: 0x2B, Space: 0x2C,
    Minus: 0x2D, Equal: 0x2E, BracketLeft: 0x2F, BracketRight: 0x30,
    Backslash: 0x31, Semicolon: 0x33, Quote: 0x34, Backquote: 0x35,
    Comma: 0x36, Period: 0x37, Slash: 0x38, CapsLock: 0x39,
    F1: 0x3A, F2: 0x3B, F3: 0x3C, F4: 0x3D, F5: 0x3E, F6: 0x3F,
    F7: 0x40, F8: 0x41, F9: 0x42, F10: 0x43, F11: 0x44, F12: 0x45,
    PrintScreen: 0x46, ScrollLock: 0x47, Pause: 0x48, Insert: 0x49,
    Home: 0x4A, PageUp: 0x4B, Delete: 0x4C, End: 0x4D, PageDown: 0x4E,
    ArrowRight: 0x4F, ArrowLeft: 0x50, ArrowDown: 0x51, ArrowUp: 0x52,
    NumLock: 0x53, NumpadDivide: 0x54, NumpadMultiply: 0x55,
    NumpadSubtract: 0x56, NumpadAdd: 0x57, NumpadEnter: 0x58,
    Numpad1: 0x59, Numpad2: 0x5A, Numpad3: 0x5B, Numpad4: 0x5C,
    Numpad5: 0x5D, Numpad6: 0x5E, Numpad7: 0x5F, Numpad8: 0x60,
    Numpad9: 0x61, Numpad0: 0x62, NumpadDecimal: 0x63, ContextMenu: 0x65
  };
  const MODIFIER_MAP = {
    ControlLeft: 0x01, ShiftLeft: 0x02, AltLeft: 0x04, MetaLeft: 0x08,
    ControlRight: 0x10, ShiftRight: 0x20, AltRight: 0x40, MetaRight: 0x80
  };
  const BROWSER_RESERVED = {
    KeyR: true, KeyW: true, KeyT: true, KeyN: true, KeyL: true, KeyF: true,
    KeyD: true, KeyP: true, KeyS: true, KeyO: true, KeyI: true, KeyJ: true,
    F5: true, F11: true, F12: true
  };

  let initialized = false;
  let enabled = false;
  // When the device is captured in Root mode the scrcpy server runs as uid 1000
  // and cannot open /dev/uhid, so the HID path is unavailable. The virtual
  // keyboard then falls back to scrcpy key-event injection (letters/digits/
  // navigation work; modifier combos are limited).
  let fallbackMode = false;
  const fallbackDown = new Set();
  const HID_TO_KEYCODE = (function () {
    const m = {};
    const letters = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ';
    for (let i = 0; i < letters.length; i++) m[0x04 + i] = 29 + i;
    const digits = '1234567890';
    for (let i = 0; i < digits.length; i++) m[0x1e + i] = i === 9 ? 7 : 8 + i;
    Object.assign(m, {
      0x28: 66, 0x29: 111, 0x2a: 67, 0x2b: 61, 0x2c: 62,
      0x2d: 69, 0x2e: 70, 0x2f: 71, 0x30: 72, 0x31: 73,
      0x33: 74, 0x34: 75, 0x35: 68, 0x36: 55, 0x37: 56, 0x38: 76,
      0x4c: 112, 0x4a: 122,
      0x4f: 22, 0x50: 21, 0x51: 20, 0x52: 19
    });
    for (let i = 0; i < 12; i++) m[0x3a + i] = 131 + i;
    return m;
  })();
  let active = false;
  let created = false;
  let boundChannel = null;
  const pressedKeys = new Set();
  let modifiers = 0;
  let btn = null;
  let vkBtn = null;

  /* ------------------------------------------------------- protocol */
  function canSend() {
    return enabled && !(window.WSInput && window.WSInput.canSend === false);
  }

  function ensureDevice() {
    if (fallbackMode) return true;
    // Remote (WebSocket transport) sessions have no data channel; the create
    // packet can travel over the signalling socket instead.
    if (!(P.transportOpen ? P.transportOpen() : !!P.orderedChannel())) return false;
    const ch = P.orderedChannel();
    if (ch) {
      if (ch !== boundChannel) { boundChannel = ch; created = false; }
    } else {
      boundChannel = null;
    }
    if (created) return true;
    if (!P.sendOrdered(P.uhidCreatePacket(UHID_ID, UHID_NAME, DESCRIPTOR, VENDOR, PRODUCT))) return false;
    created = true;
    return true;
  }

  function report() {
    if (fallbackMode) {
      // Key-injection fallback: diff the pressed set and emit DOWN/UP events.
      const wanted = new Set();
      pressedKeys.forEach(function (hid) {
        const kc = HID_TO_KEYCODE[hid];
        if (kc !== undefined) wanted.add(kc);
      });
      wanted.forEach(function (kc) {
        if (!fallbackDown.has(kc)) { P.sendOrdered(P.keyPacket(P.ACTION.DOWN, kc)); fallbackDown.add(kc); }
      });
      fallbackDown.forEach(function (kc) {
        if (!wanted.has(kc)) { P.sendOrdered(P.keyPacket(P.ACTION.UP, kc)); fallbackDown.delete(kc); }
      });
      return;
    }
    if (!created) return;
    const keys = Array.from(pressedKeys).slice(0, 6);
    const bytes = new Uint8Array(8);
    bytes[0] = modifiers;
    for (let i = 0; i < 6; i++) bytes[2 + i] = keys[i] || 0;
    P.sendOrdered(P.uhidInputPacket(UHID_ID, bytes));
  }

  function sendKey(hid, down) {
    if (!canSend()) return;
    if (down) pressedKeys.add(hid); else pressedKeys.delete(hid);
    if (fallbackMode) {
      const kc = HID_TO_KEYCODE[hid];
      if (kc) P.sendOrdered(P.keyPacket(down ? P.ACTION.DOWN : P.ACTION.UP, kc));
      if (down) fallbackDown.add(kc); else if (kc) fallbackDown.delete(kc);
      return;
    }
    report();
  }

  function releaseAll() {
    if (fallbackMode) {
      fallbackDown.forEach(function (kc) { P.sendOrdered(P.keyPacket(P.ACTION.UP, kc)); });
      fallbackDown.clear();
      pressedKeys.clear();
      vkHeld.clear();
      vkRepeatTimers.forEach(function (t) { clearTimeout(t); });
      vkRepeatTimers.clear();
      document.querySelectorAll('#virtual-keyboard .vk-key.vk-locked, #virtual-keyboard .vk-key.vk-down')
        .forEach(function (el) { el.classList.remove('vk-locked', 'vk-down'); });
      return;
    }
    if (pressedKeys.size || modifiers) {
      pressedKeys.clear();
      modifiers = 0;
      report();
    }
    vkHeld.clear();
    vkRepeatTimers.forEach(function (t) { clearTimeout(t); });
    vkRepeatTimers.clear();
    document.querySelectorAll('#virtual-keyboard .vk-key.vk-locked, #virtual-keyboard .vk-key.vk-down')
      .forEach(function (el) { el.classList.remove('vk-locked', 'vk-down'); });
  }

  /* --------------------------------------------- physical keyboard */
  function isTypingTarget(target) {
    if (!target || target.nodeType !== 1) return false;
    const tag = target.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
    return !!(target.isContentEditable);
  }

  function browserReserved(ev) {
    if (!(ev.ctrlKey || ev.metaKey) && !ev.altKey) return false;
    if (BROWSER_RESERVED[ev.code]) return true;
    if ((ev.ctrlKey || ev.metaKey) && /^(Arrow|Backspace|Tab)/.test(ev.code || '')) return true;
    return false;
  }

  function onKeyDown(ev) {
    if (!active || !canSend()) return;
    if (isTypingTarget(ev.target)) return; // leave drawer inputs alone
    if (ev.isComposing || ev.keyCode === 229) return;
    const mod = MODIFIER_MAP[ev.code];
    if (mod) {
      ev.preventDefault();
      if (!(modifiers & mod)) { modifiers |= mod; report(); }
      return;
    }
    const hid = KEY_MAP[ev.code];
    if (hid === undefined) return;
    if (browserReserved(ev)) return;
    ev.preventDefault();
    if (ev.repeat) return;
    if (!pressedKeys.has(hid)) { pressedKeys.add(hid); report(); }
  }

  function onKeyUp(ev) {
    if (!active || !canSend()) return;
    if (isTypingTarget(ev.target) && !pressedKeys.has(KEY_MAP[ev.code])) return;
    const mod = MODIFIER_MAP[ev.code];
    if (mod) { ev.preventDefault(); modifiers &= ~mod; report(); return; }
    const hid = KEY_MAP[ev.code];
    if (hid === undefined) return;
    if (pressedKeys.has(hid)) { ev.preventDefault(); pressedKeys.delete(hid); report(); }
  }

  function enable() {
    if (!canSend()) return false;
    if (fallbackMode) {
      active = true;
      window.uhidKeyboardEnabled = false; // no HID reports
      if (btn) { btn.classList.add('is-active'); btn.setAttribute('aria-pressed', 'true'); }
      return true;
    }
    if (!ensureDevice()) { window.WSToast(i18n.t('conn_closed'), 'warning'); return false; }
    active = true;
    window.uhidKeyboardEnabled = true;
    if (btn) { btn.classList.add('is-active'); btn.setAttribute('aria-pressed', 'true'); }
    return true;
  }

  function disable() {
    releaseAll();
    if (fallbackMode) {
      created = false;
      boundChannel = null;
      active = false;
      window.uhidKeyboardEnabled = false;
      if (btn) { btn.classList.remove('is-active'); btn.setAttribute('aria-pressed', 'false'); }
      hideVirtualKeyboard();
      return;
    }
    if (created) P.sendOrdered(P.uhidDestroyPacket(UHID_ID));
    created = false;
    boundChannel = null;
    active = false;
    window.uhidKeyboardEnabled = false;
    if (btn) { btn.classList.remove('is-active'); btn.setAttribute('aria-pressed', 'false'); }
    hideVirtualKeyboard();
  }

  function toggleKeyboard() { if (active) disable(); else { if (enable()) showVirtualKeyboard(); } }

  /* ------------------------------------------------- virtual keyboard */
  const VK_KEY = {
    ESC: 0x29, BACKSPACE: 0x2A, TAB: 0x2B, ENTER: 0x28, SPACE: 0x2C,
    UP: 0x52, DOWN: 0x51, LEFT: 0x50, RIGHT: 0x4F, DEL: 0x4C, HOME: 0x4A,
    '1': 0x1E, '2': 0x1F, '3': 0x20, '4': 0x21, '5': 0x22, '6': 0x23,
    '7': 0x24, '8': 0x25, '9': 0x26, '0': 0x27,
    '-': 0x2D, '=': 0x2E, '[': 0x2F, ']': 0x30, '\\': 0x31,
    ';': 0x33, "'": 0x34, '`': 0x35, ',': 0x36, '.': 0x37, '/': 0x38,
    a: 0x04, b: 0x05, c: 0x06, d: 0x07, e: 0x08, f: 0x09, g: 0x0A, h: 0x0B,
    i: 0x0C, j: 0x0D, k: 0x0E, l: 0x0F, m: 0x10, n: 0x11, o: 0x12, p: 0x13,
    q: 0x14, r: 0x15, s: 0x16, t: 0x17, u: 0x18, v: 0x19, w: 0x1A, x: 0x1B,
    y: 0x1C, z: 0x1D,
    F1: 0x3A, F2: 0x3B, F3: 0x3C, F4: 0x3D, F5: 0x3E, F6: 0x3F,
    F7: 0x40, F8: 0x41, F9: 0x42, F10: 0x43, F11: 0x44, F12: 0x45
  };
  const VK_MOD = { CTRL: 0x01, SHIFT: 0x02, ALT: 0x04, GUI: 0x08 };
  const REPEATABLE = { BACKSPACE: true, DEL: true, LEFT: true, RIGHT: true, UP: true, DOWN: true };

  const ROWS = [
    [{ t: 'Esc', k: 'ESC', w: 1.2 }, { t: '1', k: '1' }, { t: '2', k: '2' }, { t: '3', k: '3' },
     { t: '4', k: '4' }, { t: '5', k: '5' }, { t: '6', k: '6' }, { t: '7', k: '7' },
     { t: '8', k: '8' }, { t: '9', k: '9' }, { t: '0', k: '0' }, { t: '-', k: '-' },
     { t: '=', k: '=' }, { t: '⌫', k: 'BACKSPACE', w: 1.4 }],
    [{ t: 'Tab', k: 'TAB', w: 1.2 }, { t: 'q', k: 'q' }, { t: 'w', k: 'w' }, { t: 'e', k: 'e' },
     { t: 'r', k: 'r' }, { t: 't', k: 't' }, { t: 'y', k: 'y' }, { t: 'u', k: 'u' },
     { t: 'i', k: 'i' }, { t: 'o', k: 'o' }, { t: 'p', k: 'p' }, { t: '[', k: '[' },
     { t: ']', k: ']' }, { t: '\\', k: '\\' }],
    [{ t: 'Ctrl', k: 'CTRL', m: VK_MOD.CTRL, w: 1.3, tone: 'mod' }, { t: 'a', k: 'a' }, { t: 's', k: 's' },
     { t: 'd', k: 'd' }, { t: 'f', k: 'f' }, { t: 'g', k: 'g' }, { t: 'h', k: 'h' },
     { t: 'j', k: 'j' }, { t: 'k', k: 'k' }, { t: 'l', k: 'l' }, { t: ';', k: ';' },
     { t: "'", k: "'" }, { t: 'Enter', k: 'ENTER', w: 1.5, tone: 'accent' }],
    [{ t: 'Shift', k: 'SHIFT', m: VK_MOD.SHIFT, w: 1.6, tone: 'mod' }, { t: 'z', k: 'z' }, { t: 'x', k: 'x' },
     { t: 'c', k: 'c' }, { t: 'v', k: 'v' }, { t: 'b', k: 'b' }, { t: 'n', k: 'n' },
     { t: 'm', k: 'm' }, { t: ',', k: ',' }, { t: '.', k: '.' }, { t: '/', k: '/' },
     { t: '↑', k: 'UP', w: 1.1 }, { t: '⇧', k: 'SHIFT', m: VK_MOD.SHIFT, w: 1.1, tone: 'mod' }],
    [{ t: 'Alt', k: 'ALT', m: VK_MOD.ALT, w: 1.2, tone: 'mod' }, { t: '‹', k: 'LEFT', w: 1.1 },
     { t: '↓', k: 'DOWN', w: 1.1 }, { t: '›', k: 'RIGHT', w: 1.1 },
     { t: '空格', k: 'SPACE', w: 5.2 }, { t: 'Del', k: 'DEL', w: 1.2 }]
  ];
  const FN_ROW = [
    { t: 'F1', k: 'F1' }, { t: 'F2', k: 'F2' }, { t: 'F3', k: 'F3' }, { t: 'F4', k: 'F4' },
    { t: 'F5', k: 'F5' }, { t: 'F6', k: 'F6' }, { t: 'F7', k: 'F7' }, { t: 'F8', k: 'F8' },
    { t: 'F9', k: 'F9' }, { t: 'F10', k: 'F10' }, { t: 'F11', k: 'F11' }, { t: 'F12', k: 'F12' }
  ];

  let vkRoot = null;
  let vkBody = null;
  const vkHeld = new Set();
  const vkRepeatTimers = new Map();
  let vkUndo = null;

  function vkSendKey(name, down) {
    if (name === 'CTRL' || name === 'SHIFT' || name === 'ALT' || name === 'GUI') return;
    const hid = VK_KEY[name];
    if (hid === undefined) return;
    if (down) pressedKeys.add(hid); else pressedKeys.delete(hid);
    report();
  }

  function vkToggleModifier(bit, el) {
    modifiers ^= bit;
    if (modifiers & bit) el.classList.add('vk-locked');
    else el.classList.remove('vk-locked');
    report();
  }

  function stopRepeat(name) {
    const t = vkRepeatTimers.get(name);
    if (t) { clearTimeout(t); vkRepeatTimers.delete(name); }
  }

  function startRepeat(name) {
    if (!REPEATABLE[name]) return;
    const tick = function () {
      vkSendKey(name, false);
      vkSendKey(name, true);
    };
    const timer = setTimeout(function () {
      const interval = setInterval(tick, 70);
      vkRepeatTimers.set(name, interval);
    }, 420);
    vkRepeatTimers.set(name, timer);
  }

  function vkKeyElement(item) {
    const el = document.createElement('button');
    el.type = 'button';
    el.className = 'vk-key' + (item.m ? ' vk-mod' : '') + (item.tone === 'accent' ? ' vk-accent' : '') +
      (/^F\d+$/.test(item.t) ? ' vk-fn' : '');
    el.textContent = item.t;
    el.dataset.vkKey = item.k;
    el.setAttribute('aria-label', item.t);
    if (item.w && item.w > 1) el.style.flexGrow = String(item.w);
    el.addEventListener('pointerdown', function (ev) {
      ev.preventDefault();
      if (item.m) { vkToggleModifier(item.m, el); return; }
      try { el.setPointerCapture(ev.pointerId); } catch (e) { /* ignore */ }
      el.classList.add('vk-down');
      vkHeld.add(item.k);
      vkSendKey(item.k, true);
      startRepeat(item.k);
    });
    const release = function (ev) {
      if (item.m) return;
      if (ev) ev.preventDefault();
      if (!vkHeld.has(item.k)) return;
      stopRepeat(item.k);
      vkHeld.delete(item.k);
      el.classList.remove('vk-down');
      vkSendKey(item.k, false);
    };
    el.addEventListener('pointerup', release);
    el.addEventListener('pointercancel', release);
    el.addEventListener('lostpointercapture', release);
    el.addEventListener('contextmenu', function (ev) { ev.preventDefault(); });
    return el;
  }

  function buildPanel() {
    if (vkRoot) return;
    vkRoot = document.createElement('div');
    vkRoot.id = 'virtual-keyboard';
    vkRoot.setAttribute('role', 'dialog');
    vkRoot.setAttribute('aria-label', i18n.t('virtual_keyboard'));

    const head = document.createElement('div');
    head.className = 'vk-head';
    head.innerHTML = '<span class="icon" aria-hidden="true"><svg class="icon"><use href="/static/icons.svg#i-keyboard"></use></svg></span>';
    const title = document.createElement('span');
    title.className = 'vk-head__title';
    title.textContent = i18n.t('virtual_keyboard');
    const collapse = document.createElement('button');
    collapse.type = 'button';
    collapse.className = 'vk-head__btn';
    collapse.title = i18n.t('collapse');
    collapse.setAttribute('aria-label', i18n.t('collapse'));
    collapse.textContent = '▾';
    const close = document.createElement('button');
    close.type = 'button';
    close.className = 'vk-head__btn';
    close.title = i18n.t('close');
    close.setAttribute('aria-label', i18n.t('close'));
    close.textContent = '✕';
    head.appendChild(title);
    head.appendChild(collapse);
    head.appendChild(close);

    vkBody = document.createElement('div');
    vkBody.className = 'vk-body';

    // Text injection row (works for Chinese/Japanese too: the text is put on
    // the device clipboard and pasted into the focused field).
    const textRow = document.createElement('div');
    textRow.className = 'vk-row';
    textRow.style.gap = '6px';
    const textInput = document.createElement('input');
    textInput.type = 'text';
    textInput.className = 'input';
    textInput.style.flex = '1 1 auto';
    textInput.style.height = '32px';
    textInput.placeholder = i18n.t('clipboard_write');
    textInput.setAttribute('aria-label', i18n.t('clipboard_write'));
    const sendTextBtn = document.createElement('button');
    sendTextBtn.type = 'button';
    sendTextBtn.className = 'btn btn--primary btn--sm';
    sendTextBtn.textContent = i18n.t('clipboard_write');
    const doSendText = function () {
      const text = textInput.value;
      if (!text) return;
      P.sendOrdered(P.clipboardSetPacket(text, true));
      textInput.value = '';
      window.WSToast(i18n.t('clipboard_sent'), 'success');
    };
    sendTextBtn.addEventListener('click', doSendText);
    textInput.addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter' && !ev.isComposing) { ev.preventDefault(); doSendText(); }
    });
    textRow.appendChild(textInput);
    textRow.appendChild(sendTextBtn);
    vkBody.appendChild(textRow);

    const fnRow = document.createElement('div');
    fnRow.className = 'vk-row';
    FN_ROW.forEach(function (item) { fnRow.appendChild(vkKeyElement(item)); });
    vkBody.appendChild(fnRow);

    const keys = document.createElement('div');
    keys.className = 'vk-keys';
    ROWS.forEach(function (row) {
      const rowEl = document.createElement('div');
      rowEl.className = 'vk-row';
      row.forEach(function (item) { rowEl.appendChild(vkKeyElement(item)); });
      keys.appendChild(rowEl);
    });
    vkBody.appendChild(keys);

    const resize = document.createElement('div');
    resize.className = 'vk-resize';
    resize.textContent = '◢';

    vkRoot.appendChild(head);
    vkRoot.appendChild(vkBody);
    vkRoot.appendChild(resize);

    collapse.addEventListener('click', function () {
      vkRoot.classList.toggle('vk-collapsed');
      collapse.textContent = vkRoot.classList.contains('vk-collapsed') ? '▸' : '▾';
    });
    close.addEventListener('click', hideVirtualKeyboard);

    setupDrag(head);
    setupResize(resize);
    restoreGeometry();
  }

  function mountPanel() {
    buildPanel();
    const host = document.getElementById('wb') || document.fullscreenElement || document.body;
    if (vkRoot.parentNode !== host) host.appendChild(vkRoot);
  }

  function setupDrag(handle) {
    let dragging = false, startX = 0, startY = 0, left = 0, top = 0;
    handle.addEventListener('pointerdown', function (ev) {
      if (ev.target.closest('button')) return;
      dragging = true;
      const rect = vkRoot.getBoundingClientRect();
      startX = ev.clientX; startY = ev.clientY; left = rect.left; top = rect.top;
      vkRoot.style.transform = 'none';
      vkRoot.style.left = left + 'px';
      vkRoot.style.top = top + 'px';
      vkRoot.style.bottom = 'auto';
      try { handle.setPointerCapture(ev.pointerId); } catch (e) { /* ignore */ }
    });
    handle.addEventListener('pointermove', function (ev) {
      if (!dragging) return;
      const w = vkRoot.offsetWidth, h = vkRoot.offsetHeight;
      const nextLeft = Math.max(4, Math.min(window.innerWidth - w - 4, left + (ev.clientX - startX)));
      const nextTop = Math.max(4, Math.min(window.innerHeight - h - 4, top + (ev.clientY - startY)));
      vkRoot.style.left = nextLeft + 'px';
      vkRoot.style.top = nextTop + 'px';
    });
    const stop = function () { if (!dragging) return; dragging = false; saveGeometry(); };
    handle.addEventListener('pointerup', stop);
    handle.addEventListener('pointercancel', stop);
  }

  function setupResize(handle) {
    let resizing = false, startX = 0, startWidth = 0;
    handle.addEventListener('pointerdown', function (ev) {
      resizing = true;
      startX = ev.clientX;
      startWidth = vkRoot.offsetWidth;
      ev.preventDefault();
      try { handle.setPointerCapture(ev.pointerId); } catch (e) { /* ignore */ }
    });
    handle.addEventListener('pointermove', function (ev) {
      if (!resizing) return;
      const width = Math.max(320, Math.min(window.innerWidth - 12, startWidth + (ev.clientX - startX)));
      vkRoot.style.width = width + 'px';
      vkRoot.style.maxWidth = 'none';
    });
    const stop = function () { if (!resizing) return; resizing = false; saveGeometry(); };
    handle.addEventListener('pointerup', stop);
    handle.addEventListener('pointercancel', stop);
  }

  function saveGeometry() {
    if (!vkRoot) return;
    try {
      sessionStorage.setItem('webscreen_vk_geometry', JSON.stringify({
        left: vkRoot.style.left, top: vkRoot.style.top, width: vkRoot.style.width,
        bottom: vkRoot.style.bottom, transform: vkRoot.style.transform
      }));
    } catch (e) { /* ignore */ }
  }

  function restoreGeometry() {
    try {
      const raw = sessionStorage.getItem('webscreen_vk_geometry');
      if (!raw) return;
      const g = JSON.parse(raw);
      ['left', 'top', 'width', 'bottom', 'transform'].forEach(function (k) {
        if (g[k]) vkRoot.style[k] = g[k];
      });
      if (vkRoot.style.width) vkRoot.style.maxWidth = 'none';
    } catch (e) { /* ignore */ }
  }

  function showVirtualKeyboard() {
    if (!canSend()) return;
    if (!active) {
      if (!enable()) return;
    }
    mountPanel();
    vkRoot.classList.add('vk-visible');
    if (vkBtn) vkBtn.classList.add('is-active');
    window.WSToast(i18n.t('virtual_keyboard') + ' — ' + (fallbackMode ? i18n.t('vk_fallback_hint') : i18n.t('uhid_keyboard')), 'info');
  }

  function hideVirtualKeyboard() {
    if (vkRoot) vkRoot.classList.remove('vk-visible');
    if (vkBtn) vkBtn.classList.remove('is-active');
    releaseAll();
  }

  function toggleVirtualKeyboard() {
    if (vkRoot && vkRoot.classList.contains('vk-visible')) hideVirtualKeyboard();
    else showVirtualKeyboard();
  }

  /* ---------------------------------------------------------- init */
  function init(options) {
    if (initialized) return;
    initialized = true;
    const controlAvailable = !!(options && options.canControl !== false);
    const uhidAvailable = !!(options && options.canUhid !== false);
    fallbackMode = controlAvailable && !uhidAvailable;
    enabled = controlAvailable;
    btn = document.getElementById('btnUhidKeyboard') || document.getElementById('uhidKeyboardToggleBtn');
    vkBtn = document.getElementById('btnVirtualKeyboard');
    if (btn) {
      btn.addEventListener('click', toggleKeyboard);
      if (!uhidAvailable) btn.classList.add('hidden');
    }
    if (vkBtn) {
      vkBtn.addEventListener('click', toggleVirtualKeyboard);
      if (!controlAvailable) vkBtn.classList.add('hidden');
    }
    window.addEventListener('keydown', onKeyDown);
    window.addEventListener('keyup', onKeyUp);
    window.addEventListener('blur', function () { if (active) releaseAll(); });
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'hidden' && active) releaseAll();
    });
    document.addEventListener('fullscreenchange', function () {
      if (vkRoot && vkRoot.classList.contains('vk-visible')) mountPanel();
    });
    window.addEventListener('pagehide', function () { if (active) disable(); });
  }

  function setEnabled(value) {
    enabled = !!value;
    if (!enabled && active) disable();
  }

  function destroy() { if (active) disable(); if (vkRoot && vkRoot.parentNode) vkRoot.parentNode.removeChild(vkRoot); vkRoot = null; enabled = false; initialized = false; }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'uhid_keyboard', init: init, setEnabled: setEnabled, destroy: destroy,
    releaseAll: releaseAll, isActive: function () { return active; }
  });

  window.showVirtualKeyboard = showVirtualKeyboard;
  window.hideVirtualKeyboard = hideVirtualKeyboard;
  window.toggleVirtualKeyboard = toggleVirtualKeyboard;
  window.WSVirtualKeyboard = { show: showVirtualKeyboard, hide: hideVirtualKeyboard, toggle: toggleVirtualKeyboard };
})();
