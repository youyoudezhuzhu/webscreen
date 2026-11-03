/* ==========================================================================
   Input capability: clipboard device ⇄ browser.
   Audit FE-21: nothing is read automatically anymore. The device clipboard is
   only requested after an explicit user click, every failure is surfaced, and
   content is never logged to the console.
   Messages handled here come from session.js (0x17 CLIPBOARD_DATA).
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  let initialized = false;
  let enabled = false;
  let pendingRead = false;
  let lastDeviceText = '';
  let lastDeviceAt = 0;
  const listeners = [];

  function available() {
    return !!(navigator.clipboard && window.isSecureContext);
  }

  function notify(message, type) {
    if (window.WSToast) window.WSToast(message, type || 'info');
  }

  function emit(text) {
    listeners.forEach(function (fn) { try { fn(text); } catch (e) { /* ignore */ } });
  }

  function requestDeviceClipboard() {
    if (!enabled) return false;
    if (!P.sendOrdered(P.clipboardGetPacket())) {
      notify(i18n.t('conn_closed'), 'warning');
      return false;
    }
    pendingRead = true;
    return true;
  }

  async function copyLastDeviceText() {
    if (!lastDeviceText) { notify(i18n.t('clipboard_empty'), 'info'); return false; }
    const ok = await window.WS.copyText(lastDeviceText);
    notify(ok ? i18n.t('copied') : i18n.t('copy_failed'), ok ? 'success' : 'error');
    return ok;
  }

  /** Send arbitrary text to the device clipboard. paste=true makes it paste. */
  function sendText(text, paste) {
    if (!enabled) return false;
    const value = String(text === undefined ? '' : text);
    if (!value) return false;
    if (!P.sendOrdered(P.clipboardSetPacket(value, paste !== false))) {
      notify(i18n.t('conn_closed'), 'warning');
      return false;
    }
    notify(i18n.t('clipboard_sent'), 'success');
    return true;
  }

  /** Read the browser clipboard and push it to the device (explicit click only). */
  async function sendBrowserClipboard() {
    if (!enabled) return;
    if (!available()) {
      // http:// origin: ask the user to paste into a dialog instead of failing
      // silently (this path also works on insecure origins).
      const text = await window.WS.prompt({
        title: i18n.t('clipboard_write'),
        message: i18n.t('clipboard_hint'),
        label: i18n.t('clipboard'),
        confirmLabel: i18n.t('clipboard_write')
      });
      if (text) sendText(text, true);
      return;
    }
    try {
      const text = await navigator.clipboard.readText();
      if (!text) { notify(i18n.t('clipboard_empty'), 'info'); return; }
      sendText(text, true);
    } catch (e) {
      notify(i18n.t('clipboard_read_failed') + ': ' + (e && e.message ? e.message : e), 'error');
    }
  }

  /** Called by session.js for 0x17 packets. */
  async function handleIncoming(text) {
    lastDeviceText = String(text === undefined ? '' : text);
    lastDeviceAt = Date.now();
    if (pendingRead) {
      pendingRead = false;
      const ok = await window.WS.copyText(lastDeviceText);
      notify(ok ? i18n.t('clipboard_received') : i18n.t('clipboard_received') + ' (' + i18n.t('copy_failed') + ')', ok ? 'success' : 'warning');
    } else {
      notify(i18n.t('clipboard_received'), 'info');
    }
    emit(lastDeviceText);
  }

  function status() {
    return {
      available: available(),
      lastText: lastDeviceText,
      lastAt: lastDeviceAt,
      pending: pendingRead
    };
  }

  function onChange(fn) { listeners.push(fn); }

  function openPanel() {
    // Small panel used by the action bar "clipboard" button. Built with DOM
    // nodes; the textarea content is data, never HTML.
    const body = document.createElement('div');
    body.className = 'stack';
    const ta = document.createElement('textarea');
    ta.className = 'textarea';
    ta.id = 'clipboard-text';
    ta.placeholder = i18n.t('clipboard');
    ta.value = lastDeviceText;
    const actions = document.createElement('div');
    actions.className = 'row row--wrap';

    const readBtn = document.createElement('button');
    readBtn.type = 'button';
    readBtn.className = 'btn';
    readBtn.textContent = i18n.t('clipboard_read');

    const sendBtn = document.createElement('button');
    sendBtn.type = 'button';
    sendBtn.className = 'btn btn--primary';
    sendBtn.textContent = i18n.t('clipboard_write');

    actions.appendChild(readBtn);
    actions.appendChild(sendBtn);
    body.appendChild(actions);
    body.appendChild(ta);
    if (!available()) body.appendChild(window.WS.el('div', { class: 'field__hint', text: i18n.t('clipboard_hint') }));

    const dlg = window.WS.dialog({
      title: i18n.t('clipboard'),
      sub: i18n.t('clipboard_hint'),
      body: body,
      actions: [{ label: i18n.t('close'), onClick: function () { /* close */ } }]
    });

    readBtn.addEventListener('click', async function () {
      if (!requestDeviceClipboard()) return;
      window.WS.toast(i18n.t('loading'), 'info');
      // Copy is deferred until the device answers; poll the module status.
      const started = Date.now();
      const timer = setInterval(async function () {
        if (!pendingRead) {
          clearInterval(timer);
          ta.value = lastDeviceText;
          if (lastDeviceText) {
            const ok = await window.WS.copyText(lastDeviceText);
            window.WS.toast(ok ? i18n.t('copied') : i18n.t('clipboard_received'), ok ? 'success' : 'info');
          }
        } else if (Date.now() - started > 6000) {
          clearInterval(timer);
          pendingRead = false;
          window.WS.toast(i18n.t('timeout'), 'warning');
        }
      }, 150);
    });

    sendBtn.addEventListener('click', function () {
      if (!ta.value.trim()) { window.WS.toast(i18n.t('clipboard_empty'), 'warning'); return; }
      sendText(ta.value, true);
      window.WS.closeDialog(dlg.dialog);
    });
  }

  function init(options) {
    if (initialized) return;
    initialized = true;
    enabled = !!(options && options.canClipboard !== false && options.canControl !== false);
    const btn = document.getElementById('btnClipboard');
    if (btn) btn.addEventListener('click', openPanel);
  }

  function setEnabled(value) { enabled = !!value; if (!enabled) pendingRead = false; }
  function destroy() { enabled = false; initialized = false; pendingRead = false; }

  (window.__WS_MODULES__ = window.__WS_MODULES__ || []).push({
    name: 'clipboard', init: init, setEnabled: setEnabled, destroy: destroy,
    handleIncoming: handleIncoming, status: status, onChange: onChange,
    requestDeviceClipboard: requestDeviceClipboard, sendText: sendText, openPanel: openPanel,
    sendBrowserClipboard: sendBrowserClipboard, copyLastDeviceText: copyLastDeviceText
  });

  // Module lookup helper used by screen.js / session.js.
  window.WSClipboard = {
    handleIncoming: handleIncoming,
    requestDeviceClipboard: requestDeviceClipboard,
    sendText: sendText,
    openPanel: openPanel,
    sendBrowserClipboard: sendBrowserClipboard,
    copyLastDeviceText: copyLastDeviceText,
    onChange: onChange,
    status: status
  };
})();
