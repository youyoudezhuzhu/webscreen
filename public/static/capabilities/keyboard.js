/* ==========================================================================
   Input capability: physical keyboard → scrcpy key events.
   The 4-byte key packet has no metaState field (backend contract), so browser
   modifier keys are forwarded as discrete keys; when the UHID keyboard is
   enabled the HID path (uhid_keyboard.js) carries real modifier state.
   Fixes audit FE-18: keys pressed before blur/visibility-change are released,
   input elements keep their normal typing behaviour, and browser-reserved
   shortcuts still work.
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const isMac = /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent || '');
  const MODIFIER_CODES = {
    ShiftLeft: true, ShiftRight: true, ControlLeft: true, ControlRight: true,
    AltLeft: true, AltRight: true, MetaLeft: true, MetaRight: true,
    CapsLock: true
  };
  // Leave these to the browser: reload/devtools/close tab etc. must keep working.
  const BROWSER_RESERVED = {
    KeyR: true, KeyW: true, KeyT: true, KeyN: true, KeyL: true, KeyF: true,
    KeyD: true, KeyP: true, KeyS: true, KeyO: true, KeyI: true, KeyJ: true,
    F5: true, F11: true, F12: true
  };

  let initialized = false;
  let enabled = false;
  const pressed = new Set(); // Android keycodes currently down

  function canSend() {
    return enabled && !(window.WSInput && window.WSInput.canSend === false);
  }

  function uhidKeyboardActive() {
    return !!(window.uhidKeyboardEnabled);
  }

  function isTypingTarget(target) {
    if (!target || target.nodeType !== 1) return false;
    const tag = target.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
    return !!(target.isContentEditable || target.closest('[contenteditable="true"]'));
  }

  function browserReserved(ev) {
    if (!(ev.ctrlKey || ev.metaKey) && !ev.altKey) return false;
    if (BROWSER_RESERVED[ev.code]) return true;
    // Ctrl/Cmd + arrow/backspace navigate history in some browsers.
    if ((ev.ctrlKey || ev.metaKey) && /^(Arrow|Backspace|Tab)/.test(ev.code || '')) return true;
    return false;
  }

  function send(action, keyCode) {
    if (!canSend()) return;
    P.sendOrdered(P.keyPacket(action, keyCode));
  }

  function press(keyCode) {
    if (pressed.has(keyCode)) return;
    pressed.add(keyCode);
    send(P.ACTION.DOWN, keyCode);
  }

  function release(keyCode) {
    if (!pressed.has(keyCode)) return;
    pressed.delete(keyCode);
    send(P.ACTION.UP, keyCode);
  }

  function releaseAll() {
    Array.from(pressed).forEach(function (code) { release(code); });
    pressed.clear();
  }

  function onKeyDown(ev) {
    if (!canSend() || uhidKeyboardActive()) return;
    if (isTypingTarget(ev.target)) return;
    if (ev.isComposing || ev.keyCode === 229) return;
    const keyCode = P.KEY_MAP[ev.code];
    if (keyCode === undefined) return;
    if (browserReserved(ev)) return;

    // Stop page scrolling / browser quick-find for keys we actually forward.
    if (['ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight', 'Space', 'Tab', 'Backspace', 'Slash', 'Quote'].indexOf(ev.code) >= 0) {
      ev.preventDefault();
    }
    if (MODIFIER_CODES[ev.code]) {
      // Forward modifier presses once; the device tracks its own state.
      if (!pressed.has(keyCode)) press(keyCode);
      return;
    }
    if (ev.repeat) return; // Android handles auto-repeat from a single DOWN
    press(keyCode);
  }

  function onKeyUp(ev) {
    if (!canSend() || uhidKeyboardActive()) return;
    if (isTypingTarget(ev.target) && !pressed.has(P.KEY_MAP[ev.code])) return;
    const keyCode = P.KEY_MAP[ev.code];
    if (keyCode === undefined) return;
    release(keyCode);
  }

  function register() {
    window.addEventListener('keydown', onKeyDown);
    window.addEventListener('keyup', onKeyUp);
    window.addEventListener('blur', releaseAll);
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'hidden') releaseAll();
    });
    window.addEventListener('pagehide', releaseAll);
  }

  function init(options) {
    if (initialized) return;
    initialized = true;
    enabled = !!(options && options.canControl !== false);
    register();
    void isMac;
  }

  function setEnabled(value) {
    enabled = !!value;
    if (!enabled) releaseAll();
  }

  function destroy() { releaseAll(); enabled = false; initialized = false; }

  function sendKeyByName(name) {
    const code = P.KEYCODE[name] !== undefined ? P.KEYCODE[name] : P.KEY_MAP[name];
    if (code === undefined) return false;
    if (!canSend()) return false;
    send(P.ACTION.DOWN, code);
    setTimeout(function () { send(P.ACTION.UP, code); }, 30);
    return true;
  }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'keyboard',
    init: init,
    setEnabled: setEnabled,
    destroy: destroy,
    releaseAll: releaseAll,
    sendKeyByName: sendKeyByName
  });
})();
