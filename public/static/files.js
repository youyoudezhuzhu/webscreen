/* ==========================================================================
   WebScreen files.js — device file manager for the workbench drawer.
   Uses doc/api.md §5: list / upload (multipart, progress) / download / rename /
   delete / install-apk. Every path comes from the server; names are rendered
   with textContent. 400/403/404/500/501 are surfaced with the server's message.
   ========================================================================== */
(function () {
  'use strict';

  const WS = window.WS;
  const state = {
    mounted: false,
    root: null,
    deviceID: '',
    path: '/sdcard',
    entries: [],
    loading: false,
    error: null,
    unsupported: false,
    uploading: false,
    installing: false,
    langHandler: null
  };
  const dom = {};

  function $(id) { return document.getElementById(id); }
  function errText(err) {
    if (!err) return i18n.t('unknown_error');
    if (err.notImplemented) return i18n.t('files_unavailable');
    if (err.status === 403) return i18n.t('files_forbidden') + ' ' + (err.message || '');
    return err.message || String(err);
  }
  function deviceID() {
    return String(state.deviceID || (window.streamCtx && window.streamCtx.deviceID) ||
      (window.deviceIdentifier || ''));
  }

  function joinPath(dir, name) {
    if (!dir || dir === '/') return '/' + name;
    return dir.replace(/\/+$/, '') + '/' + name;
  }
  function parentPath(path) {
    const cleaned = String(path || '/').replace(/\/+$/, '');
    if (!cleaned || cleaned === '/') return '/';
    if (cleaned === '/sdcard') return '/sdcard';
    const idx = cleaned.lastIndexOf('/');
    return idx <= 0 ? '/' : cleaned.slice(0, idx);
  }
  function formatSize(bytes) {
    const n = Number(bytes);
    if (!isFinite(n) || n <= 0) return '—';
    return WS.fmt.bytes(n);
  }

  function buildShell() {
    WS.clear(state.root);
    const wrap = document.createElement('div');
    wrap.className = 'files-panel';

    const toolbar = document.createElement('div');
    toolbar.className = 'files-toolbar';
    const back = document.createElement('button');
    back.type = 'button';
    back.className = 'btn btn--icon btn--sm';
    back.innerHTML = WS.icon('chevron-left');
    back.setAttribute('title', i18n.t('parent_dir'));
    back.setAttribute('aria-label', i18n.t('parent_dir'));
    back.addEventListener('click', function () { navigate(parentPath(state.path)); });

    const breadcrumb = document.createElement('nav');
    breadcrumb.className = 'files-breadcrumb';
    breadcrumb.setAttribute('aria-label', i18n.t('file_path'));

    const spacer = document.createElement('div');
    spacer.className = 'grow';

    const refresh = document.createElement('button');
    refresh.type = 'button';
    refresh.className = 'btn btn--icon btn--sm btn--subtle';
    refresh.innerHTML = WS.icon('refresh');
    refresh.setAttribute('title', i18n.t('file_refresh'));
    refresh.setAttribute('aria-label', i18n.t('file_refresh'));
    refresh.addEventListener('click', function () { load(state.path); });

    const uploadBtn = document.createElement('button');
    uploadBtn.type = 'button';
    uploadBtn.className = 'btn btn--sm';
    uploadBtn.innerHTML = WS.icon('upload') + '<span></span>';
    uploadBtn.querySelector('span').textContent = i18n.t('upload');
    const uploadInput = document.createElement('input');
    uploadInput.type = 'file';
    uploadInput.multiple = true;
    uploadInput.hidden = true;
    uploadInput.addEventListener('change', function () {
      if (uploadInput.files && uploadInput.files.length) uploadFiles(uploadInput.files);
      uploadInput.value = '';
    });
    uploadBtn.addEventListener('click', function () { uploadInput.click(); });

    const apkBtn = document.createElement('button');
    apkBtn.type = 'button';
    apkBtn.className = 'btn btn--sm';
    apkBtn.innerHTML = WS.icon('android') + '<span></span>';
    apkBtn.querySelector('span').textContent = i18n.t('install_apk');
    const apkInput = document.createElement('input');
    apkInput.type = 'file';
    apkInput.accept = '.apk,application/vnd.android.package-archive';
    apkInput.hidden = true;
    apkInput.addEventListener('change', function () {
      const file = apkInput.files && apkInput.files[0];
      apkInput.value = '';
      if (file) installApk(file);
    });
    apkBtn.addEventListener('click', function () { apkInput.click(); });

    toolbar.appendChild(back);
    toolbar.appendChild(breadcrumb);
    toolbar.appendChild(spacer);
    toolbar.appendChild(refresh);
    toolbar.appendChild(uploadBtn);
    toolbar.appendChild(apkBtn);
    wrap.appendChild(toolbar);
    wrap.appendChild(uploadInput);
    wrap.appendChild(apkInput);

    dom.breadcrumb = breadcrumb;
    dom.uploadBtn = uploadBtn;
    dom.apkBtn = apkBtn;

    const progress = document.createElement('div');
    progress.className = 'file-progress hidden';
    progress.innerHTML = '<div class="file-progress__bar"><span></span></div><div class="file-progress__label"></div>';
    dom.progress = progress;
    dom.progressBar = progress.querySelector('.file-progress__bar span');
    dom.progressLabel = progress.querySelector('.file-progress__label');
    wrap.appendChild(progress);

    const error = document.createElement('div');
    error.className = 'stack';
    dom.error = error;
    wrap.appendChild(error);

    const listWrap = document.createElement('div');
    listWrap.className = 'files-list';
    dom.list = listWrap;
    wrap.appendChild(listWrap);

    const drop = document.createElement('div');
    drop.className = 'files-drop hidden';
    drop.innerHTML = WS.icon('upload', 'icon--32');
    drop.appendChild(WS.el('div', { text: i18n.t('drop_files_here') }));
    wrap.appendChild(drop);
    dom.drop = drop;

    // Drag & drop upload.
    ['dragenter', 'dragover'].forEach(function (evt) {
      wrap.addEventListener(evt, function (ev) {
        if (!ev.dataTransfer) return;
        ev.preventDefault();
        drop.classList.remove('hidden');
      });
    });
    ['dragleave', 'drop'].forEach(function (evt) {
      wrap.addEventListener(evt, function (ev) {
        ev.preventDefault();
        drop.classList.add('hidden');
        if (evt === 'drop' && ev.dataTransfer && ev.dataTransfer.files && ev.dataTransfer.files.length) {
          uploadFiles(ev.dataTransfer.files);
        }
      });
    });

    state.root.appendChild(wrap);
    renderBreadcrumb();
    load(state.path);
  }

  function renderBreadcrumb() {
    if (!dom.breadcrumb) return;
    WS.clear(dom.breadcrumb);
    const parts = String(state.path || '/').split('/').filter(Boolean);
    const root = document.createElement('button');
    root.type = 'button';
    root.className = 'files-crumb';
    root.textContent = '/';
    root.addEventListener('click', function () { navigate('/'); });
    dom.breadcrumb.appendChild(root);
    let acc = '';
    parts.forEach(function (part, index) {
      acc += '/' + part;
      const target = acc;
      const sep = document.createElement('span');
      sep.className = 'files-crumb__sep';
      sep.textContent = '›';
      dom.breadcrumb.appendChild(sep);
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'files-crumb';
      btn.textContent = part;
      if (index === parts.length - 1) btn.setAttribute('aria-current', 'page');
      btn.addEventListener('click', function () { navigate(target); });
      dom.breadcrumb.appendChild(btn);
    });
  }

  function navigate(path) {
    state.path = path || '/sdcard';
    if (dom.breadcrumb) renderBreadcrumb();
    load(state.path);
  }

  async function load(path) {
    if (!deviceID()) {
      renderError(new Error(i18n.t('no_device_config')));
      return;
    }
    state.loading = true;
    if (dom.list) {
      WS.clear(dom.list);
      dom.list.appendChild(WS.el('div', { class: 'row', text: i18n.t('loading') }));
    }
    try {
      const data = await WS.api('/api/files/list?device_id=' + encodeURIComponent(deviceID()) +
        '&path=' + encodeURIComponent(path), { timeoutMs: 15000 });
      state.entries = (data && Array.isArray(data.entries)) ? data.entries : [];
      state.path = (data && data.path) || path;
      state.error = null;
      state.unsupported = false;
      renderList();
      renderBreadcrumb();
    } catch (e) {
      state.error = e;
      if (e && (e.notImplemented || e.status === 404)) state.unsupported = true;
      renderError(e);
    } finally {
      state.loading = false;
    }
  }

  function renderError(err) {
    if (!dom.error) return;
    WS.clear(dom.error);
    const bar = document.createElement('div');
    bar.className = 'info-bar info-bar--danger';
    bar.innerHTML = WS.icon('error');
    const body = document.createElement('div');
    body.className = 'info-bar__body';
    body.appendChild(WS.el('div', { text: state.unsupported ? i18n.t('files_unavailable') : errText(err) }));
    bar.appendChild(body);
    const retry = WS.el('button', { class: 'btn btn--sm', attrs: { type: 'button' }, text: i18n.t('retry') });
    retry.addEventListener('click', function () { load(state.path); });
    bar.appendChild(retry);
    dom.error.appendChild(bar);
  }

  function entryRow(entry) {
    const row = document.createElement('div');
    row.className = 'file-row' + (entry.dir ? ' is-dir' : '');
    row.tabIndex = 0;

    const iconEl = document.createElement('span');
    iconEl.className = 'file-row__icon';
    iconEl.innerHTML = WS.icon(entry.dir ? 'folder' : 'file');
    const name = document.createElement('div');
    name.className = 'file-row__name';
    name.textContent = entry.name || entry.path || '';

    const size = document.createElement('div');
    size.className = 'file-row__meta';
    size.textContent = entry.dir ? '' : formatSize(entry.size);
    const mtime = document.createElement('div');
    mtime.className = 'file-row__meta file-row__meta--time';
    mtime.textContent = entry.mtime ? WS.fmt.time(entry.mtime, { seconds: false }) : '';

    const actions = document.createElement('div');
    actions.className = 'file-row__actions';

    row.appendChild(iconEl);
    row.appendChild(name);
    row.appendChild(size);
    row.appendChild(mtime);
    row.appendChild(actions);

    const openDir = function () { if (entry.dir) navigate(entry.path); };
    row.addEventListener('click', function (ev) {
      if (ev.target.closest('button')) return;
      openDir();
    });
    row.addEventListener('keydown', function (ev) {
      if ((ev.key === 'Enter' || ev.key === ' ') && !ev.target.closest('button')) {
        ev.preventDefault();
        openDir();
      }
    });

    if (!entry.dir) {
      const download = document.createElement('button');
      download.type = 'button';
      download.className = 'btn btn--icon btn--sm btn--subtle';
      download.innerHTML = WS.icon('download');
      download.setAttribute('title', i18n.t('download'));
      download.setAttribute('aria-label', i18n.t('download'));
      download.addEventListener('click', function () { downloadEntry(entry); });
      actions.appendChild(download);
    }

    const rename = document.createElement('button');
    rename.type = 'button';
    rename.className = 'btn btn--icon btn--sm btn--subtle';
    rename.innerHTML = WS.icon('edit');
    rename.setAttribute('title', i18n.t('rename'));
    rename.setAttribute('aria-label', i18n.t('rename'));
    rename.addEventListener('click', function () { renameEntry(entry); });
    actions.appendChild(rename);

    const del = document.createElement('button');
    del.type = 'button';
    del.className = 'btn btn--icon btn--sm btn--subtle';
    del.innerHTML = WS.icon('trash');
    del.setAttribute('title', i18n.t('delete'));
    del.setAttribute('aria-label', i18n.t('delete'));
    del.addEventListener('click', function () { deleteEntry(entry); });
    actions.appendChild(del);

    return row;
  }

  function renderList() {
    if (!dom.list) return;
    WS.clear(dom.list);
    if (!state.entries.length) {
      const empty = document.createElement('div');
      empty.className = 'state';
      empty.style.padding = '26px 12px';
      empty.innerHTML = WS.icon('folder', 'icon--32');
      empty.appendChild(WS.el('div', { class: 'state__desc', text: i18n.t('empty_dir') }));
      dom.list.appendChild(empty);
      return;
    }
    state.entries.slice().sort(function (a, b) {
      if (!!a.dir !== !!b.dir) return a.dir ? -1 : 1;
      return String(a.name || '').localeCompare(String(b.name || ''));
    }).forEach(function (entry) {
      dom.list.appendChild(entryRow(entry));
    });
  }

  /* ------------------------------------------------------------ actions */
  async function downloadEntry(entry) {
    try {
      const res = await fetch(WS.url('api/files/download') + '?device_id=' + encodeURIComponent(deviceID()) +
        '&path=' + encodeURIComponent(entry.path), { credentials: 'same-origin' });
      if (res.status === 401) { WS.redirectToUnlock(); return; }
      if (!res.ok) {
        let msg = 'HTTP ' + res.status;
        try { const j = await res.json(); msg = j.error || j.message || msg; } catch (e) { /* ignore */ }
        throw new Error(msg);
      }
      const blob = await res.blob();
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = entry.name || 'download';
      document.body.appendChild(a);
      a.click();
      setTimeout(function () { URL.revokeObjectURL(url); a.remove(); }, 1000);
    } catch (e) {
      WS.toast(i18n.t('request_failed') + ': ' + errText(e), 'error');
    }
  }

  function renameEntry(entry) {
    WS.prompt({
      title: i18n.t('rename'),
      sub: entry.path,
      label: i18n.t('file_rename_prompt', { name: entry.name }),
      value: entry.name || '',
      confirmLabel: i18n.t('rename')
    }).then(function (newName) {
      if (!newName || newName === entry.name) return;
      if (newName.indexOf('/') >= 0 || newName.indexOf('..') >= 0) {
        WS.toast(i18n.t('file_name_invalid'), 'error');
        return;
      }
      const to = joinPath(parentPath(entry.path), newName);
      WS.api('/api/files/rename', {
        method: 'POST',
        body: { device_id: deviceID(), from: entry.path, to: to },
        timeoutMs: 20000
      }).then(function () {
        WS.toast(i18n.t('saved'), 'success');
        load(state.path);
      }).catch(function (e) {
        WS.toast(errText(e), 'error');
      });
    });
  }

  function deleteEntry(entry) {
    WS.confirm({
      title: i18n.t('delete'),
      message: i18n.t('file_delete_confirm', { name: entry.name }),
      confirmLabel: i18n.t('delete'),
      danger: true
    }).then(function (ok) {
      if (!ok) return;
      WS.api('/api/files/delete', {
        method: 'POST',
        body: { device_id: deviceID(), path: entry.path },
        timeoutMs: 20000
      }).then(function () {
        WS.toast(i18n.t('saved'), 'success');
        load(state.path);
      }).catch(function (e) {
        WS.toast(errText(e), 'error');
      });
    });
  }

  function uploadFiles(files) {
    if (!files || !files.length || state.uploading) return;
    if (!deviceID()) { WS.toast(i18n.t('no_device_config'), 'error'); return; }
    const form = new FormData();
    form.append('device_id', deviceID());
    form.append('path', state.path || '/sdcard');
    const list = Array.prototype.slice.call(files);
    list.forEach(function (file) { form.append('file', file, file.name); });

    state.uploading = true;
    const total = list.reduce(function (sum, f) { return sum + (f.size || 0); }, 0);
    dom.progress.classList.remove('hidden');
    dom.progressBar.style.width = '0%';
    dom.progressLabel.textContent = i18n.t('upload_progress', { name: list[0].name, percent: 0 });

    const xhr = new XMLHttpRequest();
    xhr.open('POST', WS.url('api/files/upload'), true);
    xhr.withCredentials = true;
    xhr.upload.addEventListener('progress', function (ev) {
      if (!ev.lengthComputable) return;
      const percent = Math.round((ev.loaded / ev.total) * 100);
      dom.progressBar.style.width = percent + '%';
      dom.progressLabel.textContent = i18n.t('upload_progress', {
        name: list.length > 1 ? list.length + ' ×' : list[0].name, percent: percent
      });
    });
    xhr.addEventListener('load', function () {
      state.uploading = false;
      dom.progress.classList.add('hidden');
      let data = null;
      try { data = JSON.parse(xhr.responseText); } catch (e) { data = null; }
      if (xhr.status >= 200 && xhr.status < 300) {
        WS.toast(i18n.t('upload_done'), 'success');
        load(state.path);
      } else if (xhr.status === 401) {
        WS.redirectToUnlock();
      } else {
        WS.toast(i18n.t('upload_failed') + ': ' + ((data && (data.error || data.message)) || ('HTTP ' + xhr.status)), 'error');
      }
    });
    xhr.addEventListener('error', function () {
      state.uploading = false;
      dom.progress.classList.add('hidden');
      WS.toast(i18n.t('upload_failed'), 'error');
    });
    xhr.addEventListener('abort', function () {
      state.uploading = false;
      dom.progress.classList.add('hidden');
    });
    void total;
    xhr.send(form);
  }

  function installApk(file) {
    if (!file) return;
    if (!/\.apk$/i.test(file.name || '')) {
      WS.toast(i18n.t('apk_only'), 'warning');
      return;
    }
    if (!deviceID() || state.installing) return;
    WS.confirm({
      title: i18n.t('install_apk'),
      message: file.name + ' · ' + formatSize(file.size),
      confirmLabel: i18n.t('install_apk')
    }).then(function (ok) {
      if (!ok) return;
      state.installing = true;
    dom.apkBtn.classList.add('is-loading');
    WS.toast(i18n.t('install_started'), 'info');
    const form = new FormData();
    form.append('device_id', deviceID());
    form.append('file', file, file.name);
    const xhr = new XMLHttpRequest();
    xhr.open('POST', WS.url('api/files/install-apk'), true);
    xhr.withCredentials = true;
    xhr.addEventListener('load', function () {
      state.installing = false;
      dom.apkBtn.classList.remove('is-loading');
      let data = null;
      try { data = JSON.parse(xhr.responseText); } catch (e) { data = null; }
      if (xhr.status >= 200 && xhr.status < 300) {
        WS.toast(i18n.t('install_done') + (data && data.package ? ' · ' + data.package : ''), 'success');
        load(state.path);
      } else if (xhr.status === 401) {
        WS.redirectToUnlock();
      } else if (xhr.status === 501) {
        WS.toast(i18n.t('files_unavailable'), 'warning');
      } else {
        WS.toast(i18n.t('install_failed') + ': ' + ((data && (data.error || data.message)) || ('HTTP ' + xhr.status)), 'error');
      }
    });
    xhr.addEventListener('error', function () {
      state.installing = false;
      dom.apkBtn.classList.remove('is-loading');
      WS.toast(i18n.t('install_failed'), 'error');
    });
      xhr.send(form);
    });
  }

  /* -------------------------------------------------------------- mount */
  function mount(container, ctx) {
    state.mounted = true;
    state.root = container;
    state.deviceID = (ctx && ctx.deviceID) || (window.streamCtx && window.streamCtx.deviceID) || '';
    state.path = '/sdcard';
    state.entries = [];
    state.error = null;
    state.unsupported = false;
    buildShell();
    if (!state.langHandler) {
      state.langHandler = function () { if (state.mounted && state.root) buildShell(); };
      window.addEventListener('ws:langchange', state.langHandler);
    }
  }

  function unmount() {
    state.mounted = false;
    if (state.root) WS.clear(state.root);
    state.root = null;
  }

  function refresh() { if (state.mounted) load(state.path); }

  window.WSFiles = { mount: mount, unmount: unmount, refresh: refresh, navigate: navigate };
})();
