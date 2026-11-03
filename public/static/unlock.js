/* ==========================================================================
   unlock.js — PIN unlock page.
   Fixes audit FE-08 (the page could stay stuck on “verifying” forever) and
   FE-24 (the 5th failed attempt returned no lockUntil → NaN countdown and a
   permanently blocked UI). Token is kept in the HttpOnly cookie only; nothing
   is written to localStorage (audit FE-25).
   ========================================================================== */
(function () {
  'use strict';

  const PIN_LENGTH = 6;
  const FALLBACK_LOCK_SECONDS = 600;

  const state = {
    pin: '',
    processing: false,
    blocked: false,
    attempts: null,
    reveal: false,
    countdownTimer: null,
    networkError: false
  };

  let dom = {};

  function $(id) { return document.getElementById(id); }
  function setStatus(text, kind) {
    dom.status.textContent = text || '';
    dom.status.classList.toggle('is-error', kind === 'error');
    dom.status.classList.toggle('is-success', kind === 'success');
  }
  function updateDots() {
    const dots = dom.dots.querySelectorAll('.pin-dot');
    dots.forEach(function (dot, index) {
      dot.classList.toggle('is-filled', index < state.pin.length);
    });
    if (state.reveal) {
      dom.dots.setAttribute('aria-label', state.pin.split('').join(' '));
    } else {
      dom.dots.removeAttribute('aria-label');
    }
  }
  function updateRetry() {
    dom.retry.hidden = !(state.networkError && !state.blocked);
  }
  function resetPin() {
    state.pin = '';
    updateDots();
  }
  function shake() {
    const target = dom.dots;
    target.classList.remove('is-shaking');
    void target.offsetWidth;
    target.classList.add('is-shaking');
    if (navigator.vibrate) navigator.vibrate(30);
  }

  function addDigit(digit) {
    if (state.processing || state.blocked) return;
    if (state.pin.length >= PIN_LENGTH) return;
    state.pin += String(digit);
    updateDots();
    setStatus(i18n.t('unlock_enter_6_digits'));
    state.networkError = false;
    updateRetry();
    if (navigator.vibrate) navigator.vibrate(8);
    if (state.pin.length === PIN_LENGTH) submit();
  }

  function deleteDigit() {
    if (state.processing || state.blocked) return;
    if (!state.pin.length) return;
    state.pin = state.pin.slice(0, -1);
    updateDots();
    setStatus(i18n.t('unlock_enter_6_digits'));
  }

  function startLockCountdown(seconds) {
    state.blocked = true;
    resetPin();
    dom.lock.classList.remove('hidden');
    dom.retry.hidden = true;
    let remaining = Math.max(1, Math.ceil(seconds || FALLBACK_LOCK_SECONDS));
    if (!isFinite(remaining)) remaining = FALLBACK_LOCK_SECONDS;
    const update = function () {
      dom.countdown.textContent = i18n.t('unlock_locked_countdown', { seconds: remaining });
      setStatus(i18n.t('unlock_temporarily_locked'), 'error');
    };
    update();
    if (state.countdownTimer) clearInterval(state.countdownTimer);
    state.countdownTimer = setInterval(function () {
      remaining -= 1;
      if (remaining <= 0) {
        clearInterval(state.countdownTimer);
        state.countdownTimer = null;
        state.blocked = false;
        dom.lock.classList.add('hidden');
        dom.countdown.textContent = '';
        setStatus(i18n.t('unlock_enter_6_digits'));
        updateDots();
        return;
      }
      update();
    }, 1000);
  }

  async function submit() {
    if (state.processing) return;
    state.processing = true;
    setStatus(i18n.t('unlock_now_verifying'));
    dom.pad.querySelectorAll('button').forEach(function (b) { b.disabled = true; });

    try {
      let res;
      try {
        res = await fetch(WS.url('api/unlock'), {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
          credentials: 'same-origin',
          body: JSON.stringify({ pin: state.pin })
        });
      } catch (e) {
        state.networkError = true;
        setStatus(i18n.t('unlock_network_error'), 'error');
        return;
      }

      let data = null;
      try { data = await res.json(); } catch (e) { data = null; }

      if (res.status === 429) {
        startLockCountdown(FALLBACK_LOCK_SECONDS);
        return;
      }
      if (!data || typeof data !== 'object') {
        setStatus(i18n.t('unlock_network_error') + ' (HTTP ' + res.status + ')', 'error');
        resetPin();
        return;
      }
      if (res.status >= 500) {
        setStatus((data.error || data.message || i18n.t('unlock_network_error')) + ' (HTTP ' + res.status + ')', 'error');
        resetPin();
        return;
      }
      handleResponse(data, res.status);
    } catch (e) {
      setStatus(i18n.t('unlock_network_error'), 'error');
      resetPin();
    } finally {
      state.processing = false;
      dom.pad.querySelectorAll('button').forEach(function (b) { b.disabled = false; });
      updateRetry();
    }
  }

  function handleResponse(data, status) {
    switch (data.result) {
      case 'success':
        setStatus(i18n.t('unlock_verify_success'), 'success');
        dom.pad.querySelectorAll('button').forEach(function (b) { b.disabled = true; });
        // Defensive: older builds wrote the JWT into localStorage (XSS surface).
        try { localStorage.removeItem('token'); } catch (e) { /* ignore */ }
        const next = (function () {
          try {
            const value = new URLSearchParams(location.search).get('next');
            if (!value || value.charAt(0) !== '/') return '/console';
            return value;
          } catch (e) { return '/console'; }
        })();
        setTimeout(function () { location.replace(next); }, 350);
        return;

      case 'failed': {
        resetPin();
        shake();
        const left = Number(data.leftTries);
        state.attempts = isFinite(left) ? left : null;
        if (isFinite(left) && left <= 0) {
          let seconds = FALLBACK_LOCK_SECONDS;
          if (data.lockUntil) {
            const until = new Date(data.lockUntil).getTime();
            if (isFinite(until)) seconds = Math.ceil((until - Date.now()) / 1000);
          }
          startLockCountdown(seconds);
        } else if (isFinite(left)) {
          setStatus(i18n.t('unlock_wrong_password', { leftTries: left }), 'error');
        } else {
          setStatus(data.message || i18n.t('unlock_wrong_password', { leftTries: '?' }), 'error');
        }
        return;
      }

      case 'error':
      default:
        resetPin();
        shake();
        setStatus(data.message || data.error || i18n.t('unlock_network_error'), 'error');
        return;
    }
  }

  function showForgot() {
    WS.dialog({
      title: i18n.t('unlock_forgot_title'),
      body: WS.el('div', { class: 'text-2', text: i18n.t('unlock_forgot_desc') + ' ' + i18n.t('unlock_forgot_desc_local') }),
      actions: [{ label: i18n.t('close'), primary: true }]
    });
  }

  function bind() {
    document.querySelectorAll('[data-digit]').forEach(function (btn) {
      btn.addEventListener('click', function () { addDigit(btn.dataset.digit); });
    });
    dom.delete.addEventListener('click', deleteDigit);
    dom.forgot.addEventListener('click', showForgot);
    dom.show.addEventListener('click', function () {
      state.reveal = !state.reveal;
      dom.show.textContent = i18n.t(state.reveal ? 'unlock_hide_pin' : 'unlock_show_pin');
      if (state.reveal) {
        setStatus(state.pin ? state.pin.split('').join(' ') : i18n.t('unlock_enter_6_digits'));
      } else {
        setStatus(i18n.t('unlock_enter_6_digits'));
      }
    });
    dom.retry.addEventListener('click', function () {
      state.networkError = false;
      updateRetry();
      resetPin();
      setStatus(i18n.t('unlock_enter_6_digits'));
    });

    document.addEventListener('keydown', function (ev) {
      if (state.blocked) return;
      if (ev.key >= '0' && ev.key <= '9') { ev.preventDefault(); addDigit(ev.key); }
      else if (ev.key === 'Backspace' || ev.key === 'Delete') { ev.preventDefault(); deleteDigit(); }
      else if (ev.key === 'Enter') { ev.preventDefault(); if (state.pin.length === PIN_LENGTH) submit(); }
    });

    dom.lang.value = i18n.lang;
    dom.lang.addEventListener('change', function () { i18n.setLang(dom.lang.value); });
    dom.theme.addEventListener('click', function () {
      const order = ['system', 'light', 'dark'];
      const next = order[(order.indexOf(WS.theme.current()) + 1) % order.length];
      WS.theme.set(next);
      updateThemeIcon();
    });
    window.addEventListener('ws:langchange', function () {
      dom.lang.value = i18n.lang;
      dom.show.textContent = i18n.t(state.reveal ? 'unlock_hide_pin' : 'unlock_show_pin');
      if (state.networkError) setStatus(i18n.t('unlock_network_error'), 'error');
      updateThemeIcon();
    });
    window.addEventListener('ws:themechange', updateThemeIcon);
  }

  function updateThemeIcon() {
    const mode = WS.theme.current();
    const name = mode === 'dark' ? 'moon' : mode === 'light' ? 'sun' : 'theme-auto';
    dom.theme.innerHTML = WS.icon(name);
    const label = i18n.t('theme') + ': ' + i18n.t('theme_' + mode);
    dom.theme.setAttribute('title', label);
    dom.theme.setAttribute('aria-label', label);
  }

  async function checkAuth() {
    try {
      const info = await WS.api('/api/auth/info', { timeoutMs: 6000, allow401: true });
      if (info && info.enabled === false) {
        setStatus(i18n.t('unlock_auth_disabled'), 'success');
        dom.pad.querySelectorAll('button').forEach(function (b) { b.disabled = true; });
        setTimeout(function () { location.replace(WS.url('console')); }, 600);
      }
    } catch (e) { /* ignore: the unlock form still works */ }
  }

  function boot() {
    dom = {
      dots: $('pinDots'), status: $('unlockStatus'), pad: $('pinPad'), delete: $('pinDelete'),
      forgot: $('pinForgot'), show: $('pinShowToggle'), retry: $('pinRetry'), lang: $('unlockLang'),
      theme: $('unlockTheme'), lock: $('unlockLock'), countdown: $('unlockCountdown')
    };
    i18n.apply();
    updateDots();
    updateThemeIcon();
    bind();
    checkAuth();
  }

  document.addEventListener('DOMContentLoaded', boot);
})();
