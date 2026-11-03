/* ==========================================================================
   WebScreen session.js — one WebRTC session, with a real lifecycle.
   Fixes audit FE-03/FE-04/FE-20/FE-38:
   - start() is idempotent and always disposes the previous PeerConnection,
     WebSocket, timers and track bindings first;
   - automatic reconnection with exponential backoff (1s,2s,4s…30s, max 8),
     explicit state transitions and a manual retry entry point;
   - a single reusable audio element and all statistics state per session;
   - browser getStats() summary posted to /api/session/stats every 2s
     (10s while the tab is hidden), as documented in doc/api.md;
   - teardown() on pagehide/reconnect releases everything, including UHID
     devices via the capability modules.
   ========================================================================== */
(function () {
  'use strict';

  const P = window.WSProto;
  const MAX_RECONNECT = 8;
  const RECONNECT_BASE_MS = 1000;
  const RECONNECT_MAX_MS = 30000;
  const STATS_INTERVAL_MS = 2000;
  const STATS_INTERVAL_HIDDEN_MS = 10000;
  const ICE_GATHER_TIMEOUT_MS = 6000;
  const CONNECT_TIMEOUT_MS = 32000;

  function now() { return (typeof performance !== 'undefined' && performance.now) ? performance.now() : Date.now(); }

  function normalizeConfig(raw) {
    raw = raw || {};
    const driver = {};
    const rawDriver = raw.driver_config || {};
    Object.keys(rawDriver).forEach(function (k) {
      const v = rawDriver[k];
      if (v === undefined || v === null || v === '') return;
      driver[k] = String(v);
    });
    if (driver.audio === undefined) driver.audio = 'true';
    if (driver.control === undefined) driver.control = 'true';
    if (driver.video_codec === undefined) driver.video_codec = 'h264';
    if (driver.video_bit_rate === undefined) driver.video_bit_rate = '8000000';
    return {
      device_name: raw.device_name ? String(raw.device_name) : (raw.name ? String(raw.name) : ''),
      device_type: String(raw.device_type || 'android'),
      device_id: String(raw.device_id || ''),
      device_ip: String(raw.device_ip || '0'),
      device_port: String(raw.device_port === undefined || raw.device_port === null ? '0' : raw.device_port),
      av_sync: !!raw.av_sync,
      use_local_timestamp: !!raw.use_local_timestamp,
      driver_config: driver
    };
  }

  function reformatSdp(sdp) {
    let formatted = String(sdp)
      .split(/\r\n|\r|\n/)
      .map(function (line) { return line.trim(); })
      .filter(function (line) { return line.length > 0; })
      .join('\r\n');
    if (!formatted.endsWith('\r\n')) formatted += '\r\n';
    return formatted;
  }

  class StreamSession {
    constructor(options) {
      this.options = options || {};
      this.config = normalizeConfig(this.options.config);
      // Transport modes (settings → 传输方式):
      //   linked  : audio + video on the same transport (relay adds a little delay)
      //   split   : video takes the fastest path, audio is buffered ~350ms apart
      //   noaudio : video only, lowest latency (WebRTC first, quick WS fallback)
      // Legacy values from older builds are mapped onto these three.
      const normalizeMode = function (v) {
        switch (v) {
          case 'auto': case 'linked': case 'split': case 'noaudio': return v;
          case 'lowlatency': return 'noaudio';
          default: return 'auto';
        }
      };
      const requested = this.options.transport;
      this.requestedMode = normalizeMode(requested);
      const gatewayAccess = !!(typeof window.__WS_BASE__ === 'string' && window.__WS_BASE__.indexOf('/app/') === 0);
      this.gatewayAccess = gatewayAccess;
      // Default behaviour requested by the operator:
      //   LAN direct access      -> one link, low latency for BOTH video+audio
      //   fnOS gateway on HTTPS  -> video first (split), audio buffered ~350ms
      const remoteGateway = gatewayAccess && location.protocol === 'https:';
      this.remoteGateway = remoteGateway;
      this.mode = this.requestedMode === 'auto' ? (remoteGateway ? 'split' : 'linked') : this.requestedMode;
      // Audio buffering: tiny on the LAN, larger when the picture must stay fast.
      if (this.mode === 'split') this.audioBufferSec = 0.35;
      else if (this.requestedMode === 'auto' && !remoteGateway) this.audioBufferSec = 0.05;
      else this.audioBufferSec = 0.25;
      this.lowLatencyMode = this.mode === 'noaudio' || this.mode === 'split';
      if (this.mode === 'noaudio') {
        this.config.driver_config = Object.assign({}, this.config.driver_config, { audio: 'false' });
      }
      this.fastFallback = this.lowLatencyMode || this.gatewayAccess;
      this.video = this.options.video || document.getElementById('remoteVideo');
      this.audioEl = this.options.audio || document.getElementById('remoteAudio');

      this.state = 'idle'; // idle | connecting | connected | reconnecting | failed | closed
      this.stateMessage = '';
      this.attempt = 0;
      this.reconnectTimer = null;
      this.reconnectDeadline = 0;
      this.countdownTimer = null;
      this.statsTimer = null;
      this.statsBudget = STATS_INTERVAL_MS;
      this.connectTimer = null;
      this.graceTimer = null;
      this.destroyed = false;
      this.deliberate = false;
      this.starting = false;
      this.hasMeta = false;

      // Always try WebRTC first: it is the native low-latency path. If ICE
      // cannot complete (e.g. an HTTP(S)-only relay), the session falls back to
      // WebSocket media automatically.
      this.initialTransport = (requested === 'websocket') ? 'ws' : 'webrtc';
      this.autoTransport = true;
      this.transport = this.initialTransport;
      this.wsFallbackUsed = false;
      this.wsPlayer = null;
      this.wsAudio = null;
      this._wsPending = [];
      this._hadConnected = false;

      this.pc = null;
      this.ws = null;
      this.dataOrdered = null;
      this.dataUnordered = null;
      this.receipt = 0;
      this.deviceIdentifier = '';
      this.mediaMeta = null;
      this.capabilities = null;
      this.lastRemoteState = '';

      // stats deltas
      this._prev = {
        time: 0, videoBytes: 0, audioBytes: 0, frames: 0, audioFrames: 0,
        packetsLost: 0, packetsReceived: 0
      };
      this.stats = null;
      this.statsPosted = 'pending';
      this.statsAt = 0;
    }

    /* ---------------------------------------------------------- public */
    get connected() { return this.state === 'connected'; }
    get identifier() { return this.deviceIdentifier; }

    async start() {
      if (this.destroyed) return;
      if (this.starting || this.state === 'connecting' || this.state === 'connected') return;
      this.deliberate = false;
      this.attempt = 0;
      this.transport = this.initialTransport;
      this.wsFallbackUsed = false;
      await this._connect();
    }

    retryNow() {
      if (this.destroyed) return;
      this._clearReconnect();
      this.attempt = 0;
      this._connect();
    }

    /**
     * Apply new streaming parameters. The driver config is only read at session
     * start (doc/api.md §6), so this rebuilds the session and reconnects.
     */
    applyConfig(partialDriver, partialTop) {
      this.config.driver_config = Object.assign({}, this.config.driver_config, partialDriver || {});
      this.config = normalizeConfig(Object.assign({}, this.config, partialTop || {}));
      this.retryNow();
    }

    setLatencyMode(lowLatency) {
      this.lowLatency = lowLatency !== false;
      this._applyLatency();
    }

    requestKeyframe() {
      if (this.deviceIdentifier) {
        window.WS.api('/api/session/keyframe', {
          method: 'POST',
          body: { device_identifier: this.deviceIdentifier }
        }).catch(function () { /* 404 is fine: the session may be gone */ });
      }
      P.requestKeyframe();
    }

    destroy(reason) {
      this.destroyed = true;
      this.deliberate = true;
      this._teardown();
      this._setState('closed', reason || 'session destroyed');
    }

    /* --------------------------------------------------------- internal */
    _setState(state, message, extra) {
      this.state = state;
      this.stateMessage = message || '';
      if (this.options.onState) {
        try {
          this.options.onState(Object.assign({
            state: state,
            message: message || '',
            attempt: this.attempt,
            maxAttempts: MAX_RECONNECT,
            remainingMs: Math.max(0, this.reconnectDeadline - now())
          }, extra || {}));
        } catch (e) { /* listener errors must not break the session */ }
      }
    }

    _clearReconnect() {
      if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
      if (this.countdownTimer) { clearInterval(this.countdownTimer); this.countdownTimer = null; }
      this.reconnectDeadline = 0;
    }

    async _connect() {
      if (this.destroyed) return;
      if (this.starting) return;
      this.starting = true;
      this.hasMeta = false;
      this._setState('connecting', i18n.t('conn_connecting'));
      this._teardownTransport();

      if (this.transport === 'ws') {
        this.starting = false;
        await this._connectWS();
        return;
      }

      try {
        if (typeof RTCPeerConnection === 'undefined' || typeof WebSocket === 'undefined') {
          this.starting = false;
          this._setState('failed', i18n.t('unsupported_browser'));
          return;
        }

        const pc = new RTCPeerConnection();
        this.pc = pc;

        pc.addTransceiver('video', { direction: 'recvonly' });
        if (String(this.config.driver_config && this.config.driver_config.audio) !== 'false') {
          pc.addTransceiver('audio', { direction: 'recvonly' });
        }

        const ordered = pc.createDataChannel('control-ordered', { ordered: true });
        const unordered = pc.createDataChannel('control-unordered', { ordered: false });
        this.dataOrdered = ordered;
        this.dataUnordered = unordered;
        window.dataChannelOrdered = ordered;
        window.dataChannelUnordered = unordered;
        unordered.addEventListener('message', (ev) => this._onDataMessage(ev));
        ordered.addEventListener('message', (ev) => this._onDataMessage(ev));

        pc.ontrack = (ev) => this._onTrack(ev);

        pc.onconnectionstatechange = () => {
          const st = pc.connectionState;
          this.lastRemoteState = st;
          if (st === 'connected') {
            this._clearGrace();
            if (this.hasMeta) this._onConnected();
          } else if (st === 'failed') {
            if (!this._maybeFallbackToWS('ice ' + st)) {
              this._scheduleReconnect(i18n.t('ice_failed') + ' (' + st + ')');
            }
          } else if (st === 'disconnected') {
            this._clearGrace();
            this.graceTimer = setTimeout(() => {
              if (this.pc === pc && pc.connectionState === 'disconnected') {
                this._scheduleReconnect(i18n.t('conn_closed'));
              }
            }, 4000);
          }
        };
        pc.oniceconnectionstatechange = () => {
          const st = pc.iceConnectionState;
          if (st === 'failed' && !this._maybeFallbackToWS('ice failed')) {
            this._scheduleReconnect(i18n.t('ice_failed'));
          }
        };

        const offer = await pc.createOffer();
        await pc.setLocalDescription(offer);
        await new Promise((resolve) => {
          if (pc.iceGatheringState === 'complete') { resolve(); return; }
          const done = () => { pc.removeEventListener('icegatheringstatechange', check); resolve(); };
          const check = () => { if (pc.iceGatheringState === 'complete') done(); };
          pc.addEventListener('icegatheringstatechange', check);
          // Bounded: some NATs never emit the final empty candidate.
          setTimeout(done, this.fastFallback ? 3000 : ICE_GATHER_TIMEOUT_MS);
        });
        if (this.destroyed || this.pc !== pc) return;

        const protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
        const ws = new WebSocket(protocol + '//' + location.host + (window.WS ? WS.url('screen/ws') : '/screen/ws'));
        this.ws = ws;
        window.ws = ws;
        ws.binaryType = 'arraybuffer';

        ws.onopen = () => {
          if (this.ws !== ws) return;
          const payload = Object.assign({}, this.config, {
            device_type: String(this.config.device_type),
            device_id: String(this.config.device_id),
            device_ip: String(this.config.device_ip),
            device_port: String(this.config.device_port),
            sdp: pc.localDescription.sdp
          });
          try { ws.send(JSON.stringify(payload)); }
          catch (e) { this._scheduleReconnect('send failed: ' + e.message); }
        };

        ws.onmessage = (ev) => {
          if (this.ws !== ws) return;
          this._onSignalingMessage(ev);
        };

        ws.onerror = () => {
          // onclose always follows; reconnection is scheduled there.
          if (window.WS) window.WS.addLog('warning', 'webrtc', 'signalling socket error');
        };

        ws.onclose = () => {
          if (this.ws !== ws) return;
          if (this.deliberate || this.destroyed) return;
          if (this.state === 'connected' || this.hasMeta || this.state === 'connecting') {
            this._scheduleReconnect(i18n.t('ws_error'));
          }
        };

        this.connectTimer = setTimeout(() => {
          if (this.hasMeta || this.destroyed) return;
          if (!this._maybeFallbackToWS('webrtc connect timeout')) {
            this._scheduleReconnect(i18n.t('conn_connecting') + ' timeout');
          }
        }, this.fastFallback ? 8000 : CONNECT_TIMEOUT_MS);
      } catch (e) {
        if (window.WS) window.WS.addLog('error', 'webrtc', 'connect failed: ' + (e && e.message));
        if (!this._maybeFallbackToWS((e && e.message) || 'webrtc exception')) {
          this._scheduleReconnect((e && e.message) || i18n.t('conn_failed'));
        }
      } finally {
        this.starting = false;
      }
    }

    /* ------------------------------------------------ WebSocket transport */
    _wsMediaAvailable() {
      return !!(window.WSVideoPlayer && window.WSVideoPlayer.isSupported && window.WSVideoPlayer.isSupported());
    }

    _maybeFallbackToWS(reason) {
      if (this.transport === 'ws') return false;
      if (!this.autoTransport || this.wsFallbackUsed || this.destroyed) return false;
      // Without WebCodecs (plain HTTP origin) WebSocket media would just fail;
      // keep retrying WebRTC instead of switching to an unusable transport.
      if (!this._wsMediaAvailable()) return false;
      if (this._hadConnected) return false; // it worked before: a transient drop, retry WebRTC
      this.wsFallbackUsed = true;
      this.transport = 'ws';
      if (window.WS) window.WS.addLog('warning', 'webrtc', 'switching to WebSocket transport: ' + reason);
      if (this.options.onTransportNotice) {
        try { this.options.onTransportNotice('websocket', reason); } catch (e) { /* ignore */ }
      }
      this._setState('connecting', i18n.t('ws_fallback_connecting'));
      if (this.connectTimer) { clearTimeout(this.connectTimer); this.connectTimer = null; }
      this._teardownTransport();
      this._connectWS();
      return true;
    }

    async _connectWS() {
      if (this.destroyed) return;
      this.starting = true;
      this.hasMeta = false;
      this._setState('connecting', i18n.t('ws_fallback_connecting'));
      this._teardownTransport();
      try {
        if (!window.WSVideoPlayer || !window.WSVideoPlayer.isSupported()) {
          this.starting = false;
          if (this.autoTransport) {
            // The transport was chosen automatically: fall back to WebRTC
            // (e.g. LAN over plain HTTP where WebCodecs is unavailable).
            this.transport = 'webrtc';
            this.wsFallbackUsed = true;
            if (window.WS) window.WS.addLog('warning', 'ws-media', 'WebCodecs unavailable, falling back to WebRTC');
            this._connect();
            return;
          }
          this._fail(i18n.t('ws_unsupported'));
          return;
        }
        const protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
        const ws = new WebSocket(protocol + '//' + location.host + (window.WS ? WS.url('screen/ws') : '/screen/ws') + '?transport=ws');
        this.ws = ws;
        window.ws = ws;
        window.wsTransport = true;
        ws.binaryType = 'arraybuffer';

        ws.onopen = () => {
          if (this.ws !== ws) return;
          try {
            ws.send(JSON.stringify(Object.assign({}, this.config, {
              device_type: String(this.config.device_type),
              device_id: String(this.config.device_id),
              device_ip: String(this.config.device_ip),
              device_port: String(this.config.device_port),
              sdp: '',
              transport: 'ws'
            })));
          } catch (e) {
            this._scheduleReconnect('send failed: ' + e.message);
          }
        };
        ws.onmessage = (ev) => {
          if (this.ws !== ws) return;
          if (typeof ev.data === 'string') {
            let message;
            try { message = JSON.parse(ev.data); } catch (e) { return; }
            this._onWSControl(message);
          } else {
            this._onWSBinary(ev.data);
          }
        };
        ws.onerror = () => {
          if (window.WS) window.WS.addLog('warning', 'ws-media', 'signalling socket error');
        };
        ws.onclose = () => {
          if (this.ws !== ws || this.deliberate || this.destroyed) return;
          this._scheduleReconnect(i18n.t('ws_error'));
        };

        this.connectTimer = setTimeout(() => {
          if (this.hasMeta || this.destroyed) return;
          this._scheduleReconnect(i18n.t('ws_media_timeout'));
        }, this.fastFallback ? 8000 : CONNECT_TIMEOUT_MS);
      } catch (e) {
        this._scheduleReconnect((e && e.message) || i18n.t('conn_failed'));
      } finally {
        this.starting = false;
      }
    }

    _onWSControl(message) {
      if (!message) return;
      if (message.status === 'error') {
        if (window.WS) window.WS.addLog('error', 'ws-media', (message.stage || 'ws') + ': ' + (message.message || 'error'));
        if (this.options.onServerError) {
          try { this.options.onServerError(message); } catch (e) { /* ignore */ }
        }
        if (message.stage === 'ws_start' || message.stage === 'ws_init') {
          this._fail(message.message || message.stage);
        } else {
          this._scheduleReconnect(message.message || message.stage);
        }
        return;
      }
      if (message.status !== 'ok') return;
      if (message.stage === 'webrtc_metainfo') {
        this._setupWSPlayer();
        const pending = this._wsPending;
        this._wsPending = [];
        for (let i = 0; i < pending.length; i++) {
          if (this.wsPlayer) this.wsPlayer.push(pending[i]);
        }
        this._transportActive = message.transport || 'websocket';
        this._onSignalingMessage({ data: JSON.stringify(message) });
      }
    }

    _onWSBinary(buf) {
      const bytes = new Uint8Array(buf);
      if (!bytes.length) return;
      const tag = bytes[0];
      if (tag === 0x00) {
        const payload = buf.slice(1);
        if (this.wsPlayer) this.wsPlayer.push(payload);
        else if (this._wsPending.length < 40) this._wsPending.push(payload);
      } else if (tag === 0x01) {
        // Control feedback (clipboard / text message) shares the same socket.
        this._onDataMessage({ data: buf.slice(1) });
      } else if (tag === 0x02) {
        // Opus audio: played with a small buffer so video stays low latency.
        if (!this.wsAudio) this._setupWSAudio();
        if (this.wsAudio) this.wsAudio.push(buf.slice(1));
      }
    }

    _setupWSAudio() {
      if (this.wsAudio) return;
      if (!window.WSAudioPlayer || !window.WSAudioPlayer.isSupported()) {
        if (window.WS) window.WS.addLog('warning', 'ws-audio', 'WebCodecs AudioDecoder unavailable; audio disabled');
        return;
      }
      const self = this;
      this.wsAudio = new window.WSAudioPlayer({
        bufferSec: this.audioBufferSec,
        onError: function (m) { if (window.WS) window.WS.addLog('warning', 'ws-audio', m); },
        onConfigured: function () { if (window.WS) window.WS.addLog('info', 'ws-audio', 'audio decoder ready (~250ms buffer)'); }
      });
    }

    _setupWSPlayer() {
      if (this.wsPlayer) return;
      const self = this;
      this.wsPlayer = new window.WSVideoPlayer(this.video, {
        lowLatency: this.lowLatencyMode,
        bufferSec: this.audioBufferSec,
        onSize: function (w, h) {
          if (!w || !h) return;
          self.mediaMeta = Object.assign({}, self.mediaMeta || {}, { width: w, height: h });
          if (self.options.onMeta) {
            try { self.options.onMeta(self.mediaMeta, self.capabilities); } catch (e) { /* ignore */ }
          }
        },
        onError: function (message) {
          if (window.WS) window.WS.addLog('error', 'ws-media', message);
          if (self.options.onServerError) {
            try { self.options.onServerError({ status: 'error', message: message, stage: 'ws_decode' }); } catch (e) { /* ignore */ }
          }
        }
      });
      this.wsPlayer.start();
    }

    _onTrack(ev) {
      const track = ev.track;
      if (track.kind === 'video') {
        if (this.video) {
          try {
            this.video.srcObject = ev.streams[0] || new MediaStream([track]);
            const playPromise = this.video.play();
            if (playPromise && playPromise.catch) playPromise.catch(function () { /* user gesture needed */ });
          } catch (e) { /* ignore */ }
        }
      } else if (track.kind === 'audio') {
        if (!this.audioEl) {
          this.audioEl = document.createElement('audio');
          this.audioEl.autoplay = true;
          this.audioEl.id = 'remoteAudio';
          document.body.appendChild(this.audioEl);
        }
        try {
          this.audioEl.srcObject = ev.streams[0] || new MediaStream([track]);
          this.audioEl.muted = false;
          this.audioEl.volume = 1;
          const playPromise = this.audioEl.play();
          if (playPromise && playPromise.catch) playPromise.catch(function () { /* autoplay blocked */ });
        } catch (e) { /* ignore */ }
      }
      if (this.options.onTrack) this.options.onTrack(track.kind);
    }

    _onDataMessage(ev) {
      const data = ev.data;
      if (!(data instanceof ArrayBuffer)) return;
      const view = new Uint8Array(data);
      if (!view.length) return;
      switch (view[0]) {
        case P.TYPE.CLIPBOARD_DATA: {
          const text = new TextDecoder().decode(view.slice(1));
          if (window.WSClipboard) window.WSClipboard.handleIncoming(text);
          break;
        }
        case P.TYPE.TEXT_MESSAGE: {
          const text = new TextDecoder().decode(view.slice(1));
          if (window.WSToast) window.WSToast(text, 'info');
          if (this.options.onText) this.options.onText(text);
          break;
        }
        default:
          break;
      }
    }

    async _onSignalingMessage(ev) {
      let message;
      try {
        message = typeof ev.data === 'string' ? JSON.parse(ev.data) : null;
      } catch (e) { return; }
      if (!message) return;

      if (message.status === 'error') {
        const stage = message.stage || 'webrtc_init';
        if (window.WS) window.WS.addLog('error', 'webrtc', stage + ': ' + (message.message || 'error'));
        if (this.options.onServerError) this.options.onServerError(message);
        if (stage === 'webrtc_metainfo' || stage === 'webrtc_start') {
          // A failed start is not retryable silently: report it and let the
          // user retry (a scrcpy agent that refuses to start will keep failing).
          this._fail(message.message || stage);
        } else {
          this._scheduleReconnect(message.message || stage);
        }
        return;
      }

      if (message.status !== 'ok') return;

      if (message.stage === 'webrtc_init') {
        const answer = message.sdp || '';
        if (!answer.length) {
          this._fail(i18n.t('empty_sdp'));
          return;
        }
        try {
          await this.pc.setRemoteDescription(new RTCSessionDescription({
            type: 'answer',
            sdp: reformatSdp(answer)
          }));
        } catch (e) {
          this._scheduleReconnect('setRemoteDescription: ' + e.message);
        }
        return;
      }

      if (message.stage === 'webrtc_metainfo') {
        this.hasMeta = true;
        if (this.connectTimer) { clearTimeout(this.connectTimer); this.connectTimer = null; }
        this.deviceIdentifier = message.device_identifier || '';
        this.receipt = message.receipt || 0;
        this.capabilities = message.capabilities || {};
        this.mediaMeta = message.media_meta || null;
        this._applyLatency();
        if (this.pc) {
          try {
            this.pc.getReceivers().forEach((receiver) => {
              if (receiver.track && receiver.track.kind === 'video') {
                if (this.lowLatency === false) {
                  if ('jitterBufferTarget' in receiver) receiver.jitterBufferTarget = 250;
                } else if ('jitterBufferTarget' in receiver) {
                  receiver.jitterBufferTarget = 0;
                }
              }
            });
          } catch (e) { /* older browsers */ }
        }
        if (this.options.onMeta) {
          try { this.options.onMeta(this.mediaMeta, this.capabilities); } catch (e) { /* ignore */ }
        }
        this.attempt = 0;
        this._clearReconnect();
        this._onConnected();
        this._startStats();
        return;
      }
    }

    _applyLatency() {
      if (!this.pc) return;
      try {
        this.pc.getReceivers().forEach((receiver) => {
          if (!receiver.track) return;
          // Video: as little jitter buffer as the browser allows.
          if (receiver.track.kind === 'video' && 'jitterBufferTarget' in receiver) {
            receiver.jitterBufferTarget = this.lowLatency === false ? 250 : 0;
          }
          // Audio: deliberately buffered a bit (video first, sound follows).
          // The user explicitly prefers a slightly delayed soundtrack over
          // audio stutter on remote/relayed connections.
          if (receiver.track.kind === 'audio' && 'jitterBufferTarget' in receiver) {
            receiver.jitterBufferTarget = Math.round((this.audioBufferSec || 0.25) * 1000);
          }
        });
      } catch (e) { /* ignore */ }
    }

    _onConnected() {
      this._hadConnected = true;
      const wasReconnecting = this.state === 'reconnecting';
      this._setState('connected', i18n.t('conn_connected'));
      if (wasReconnecting && window.WSToast) window.WSToast(i18n.t('conn_recovered'), 'success');
      if (this.options.onConnected) {
        try { this.options.onConnected({ recovered: wasReconnecting }); } catch (e) { /* ignore */ }
      }
    }

    _fail(message) {
      this._clearReconnect();
      this._setState('failed', message || i18n.t('conn_failed'));
    }

    _scheduleReconnect(reason) {
      if (this.destroyed || this.deliberate) return;
      if (this.reconnectTimer) return; // already scheduled
      if (this.connectTimer) { clearTimeout(this.connectTimer); this.connectTimer = null; }
      if (this.attempt >= MAX_RECONNECT) {
        this._fail(reason || i18n.t('conn_failed'));
        return;
      }
      this.attempt += 1;
      const delay = Math.min(RECONNECT_MAX_MS, RECONNECT_BASE_MS * Math.pow(2, this.attempt - 1));
      this.reconnectDeadline = now() + delay;
      this._setState('reconnecting', i18n.t('conn_reconnecting', { n: this.attempt }), {
        reason: reason || '', delayMs: delay
      });
      if (window.WS) window.WS.addLog('warning', 'webrtc', 'reconnect attempt ' + this.attempt + '/' + MAX_RECONNECT + ' in ' + delay + 'ms: ' + (reason || ''));
      if (this.countdownTimer) clearInterval(this.countdownTimer);
      this.countdownTimer = setInterval(() => {
        const remaining = Math.max(0, this.reconnectDeadline - now());
        if (this.options.onState) {
          try {
            this.options.onState({
              state: 'reconnecting',
              message: i18n.t('conn_reconnecting', { n: this.attempt }),
              attempt: this.attempt,
              maxAttempts: MAX_RECONNECT,
              remainingMs: remaining,
              reason: reason || ''
            });
          } catch (e) { /* ignore */ }
        }
        if (remaining <= 0) {
          clearInterval(this.countdownTimer);
          this.countdownTimer = null;
        }
      }, 500);
      this.reconnectTimer = setTimeout(() => {
        this.reconnectTimer = null;
        this._connect();
      }, delay);
    }

    _clearGrace() {
      if (this.graceTimer) { clearTimeout(this.graceTimer); this.graceTimer = null; }
    }

    /* ------------------------------------------------------------ stats */
    _startStats() {
      this._stopStats();
      if (!this.pc) {
        this._startWSStats();
        return;
      }
      this._statsTick();
      this._scheduleStats();
      if (!this._visibilityBound) {
        this._visibilityBound = true;
        this._onVisibility = () => {
          if (!this.destroyed && this.state === 'connected') {
            this._stopStats();
            this._startStats();
          }
        };
        document.addEventListener('visibilitychange', this._onVisibility);
      }
    }

    _scheduleStats() {
      this._stopStats();
      const interval = document.visibilityState === 'hidden' ? STATS_INTERVAL_HIDDEN_MS : STATS_INTERVAL_MS;
      this.statsTimer = setTimeout(() => {
        if (this.destroyed || this.state !== 'connected') return;
        this._statsTick();
        this._scheduleStats();
      }, interval);
    }

    _stopStats() {
      if (this.statsTimer) { clearTimeout(this.statsTimer); this.statsTimer = null; }
      if (this.wsStatsTimer) { clearInterval(this.wsStatsTimer); this.wsStatsTimer = null; }
    }

    _startWSStats() {
      if (this.wsStatsTimer) return;
      const self = this;
      let lastFrames = 0;
      let lastBytes = 0;
      let lastAt = now();
      this.wsStatsTimer = setInterval(function () {
        if (self.destroyed || self.state !== 'connected' || !self.wsPlayer) return;
        const t = now();
        const dt = Math.max(0.001, (t - lastAt) / 1000);
        const frames = self.wsPlayer.frames || 0;
        const bytes = self.wsPlayer.bytes || 0;
        const stats = {
          rtt_ms: 0, jitter_ms: 0, packet_loss_percent: 0,
          fps: Math.round(Math.max(0, (frames - lastFrames) / dt) * 10) / 10,
          bitrate_kbps: Math.round(Math.max(0, ((bytes - lastBytes) * 8) / dt / 1000) * 10) / 10,
          video_width: 0, video_height: 0,
          frames_decoded: frames, frames_dropped: 0, freeze_count: 0, audio_bitrate_kbps: 0
        };
        if (self.mediaMeta) {
          stats.video_width = self.mediaMeta.width || 0;
          stats.video_height = self.mediaMeta.height || 0;
        }
        lastFrames = frames;
        lastBytes = bytes;
        lastAt = t;
        self.stats = stats;
        self.statsAt = Date.now();
        if (self.options.onStats) {
          try { self.options.onStats({ stats: stats, at: self.statsAt, posted: self.statsPosted }); } catch (e) { /* ignore */ }
        }
      }, STATS_INTERVAL_MS);
    }

    async _statsTick() {
      if (!this.pc || this.state !== 'connected') return;
      let reports;
      try {
        reports = await this.pc.getStats();
      } catch (e) { return; }
      if (!reports) return;

      const t = now();
      const prev = this._prev;
      const dt = prev.time ? (t - prev.time) / 1000 : 1;
      const stats = {
        rtt_ms: 0, jitter_ms: 0, packet_loss_percent: 0, fps: 0, bitrate_kbps: 0,
        video_width: 0, video_height: 0, frames_decoded: 0, frames_dropped: 0,
        freeze_count: 0, audio_bitrate_kbps: 0
      };
      let videoBytes = 0, audioBytes = 0, frames = 0, audioFrames = 0;
      let lost = 0, received = 0;
      let rtt = 0;

      reports.forEach((report) => {
        if (report.type === 'inbound-rtp' && report.kind === 'video') {
          videoBytes = report.bytesReceived || 0;
          frames = report.framesDecoded || 0;
          lost += report.packetsLost || 0;
          received += report.packetsReceived || 0;
          stats.jitter_ms = report.jitter ? report.jitter * 1000 : stats.jitter_ms;
          stats.video_width = report.frameWidth || stats.video_width;
          stats.video_height = report.frameHeight || stats.video_height;
          stats.frames_decoded = frames;
          stats.frames_dropped = report.framesDropped || 0;
          stats.freeze_count = report.freezeCount || 0;
          if (report.framesPerSecond !== undefined) stats.fps = report.framesPerSecond;
        } else if (report.type === 'inbound-rtp' && report.kind === 'audio') {
          audioBytes = report.bytesReceived || 0;
          audioFrames = report.packetsReceived || 0;
          lost += report.packetsLost || 0;
          received += report.packetsReceived || 0;
        } else if (report.type === 'candidate-pair' && (report.selected || report.state === 'succeeded')) {
          if (report.currentRoundTripTime !== undefined) rtt = report.currentRoundTripTime * 1000;
        } else if (report.type === 'remote-inbound-rtp' && report.kind === 'video') {
          if (!rtt && report.roundTripTime !== undefined) rtt = report.roundTripTime * 1000;
          if (report.fractionLost !== undefined && !stats.packet_loss_percent) {
            stats.packet_loss_percent = report.fractionLost * 100;
          }
        }
      });

      if (prev.time && dt > 0) {
        if (!stats.fps) stats.fps = Math.max(0, (frames - prev.frames) / dt);
        stats.bitrate_kbps = Math.max(0, ((videoBytes - prev.videoBytes) * 8) / dt / 1000);
        stats.audio_bitrate_kbps = Math.max(0, ((audioBytes - prev.audioBytes) * 8) / dt / 1000);
      }
      if (!stats.packet_loss_percent && (lost + received) > 0) {
        stats.packet_loss_percent = (lost / (lost + received)) * 100;
      }
      stats.packet_loss_percent = Math.max(0, Math.min(100, stats.packet_loss_percent));
      stats.rtt_ms = rtt;

      // Keep one decimal for the small values, integers for counters.
      ['rtt_ms', 'jitter_ms', 'packet_loss_percent', 'fps', 'bitrate_kbps', 'audio_bitrate_kbps'].forEach(function (k) {
        stats[k] = Math.round(stats[k] * 10) / 10;
      });

      this._prev = { time: t, videoBytes, audioBytes, frames, audioFrames, packetsLost: lost, packetsReceived: received };
      this.stats = stats;
      this.statsAt = Date.now();
      if (this.options.onStats) {
        try {
          this.options.onStats({ stats: stats, at: this.statsAt, posted: this.statsPosted });
        } catch (e) { /* ignore */ }
      }

      // Report back to the server (doc/api.md §1). The receipt identifies this
      // subscription; a 404 simply means the session already went away.
      if (this.deviceIdentifier) {
        try {
          await window.WS.api('/api/session/stats', {
            method: 'POST',
            timeoutMs: 5000,
            body: {
              device_identifier: this.deviceIdentifier,
              receipt: this.receipt,
              stats: stats
            }
          });
          this.statsPosted = 'ok';
        } catch (e) {
          this.statsPosted = 'failed';
          if (e && e.status === 404) this.statsPosted = 'gone';
        }
        if (this.options.onStatsPosted) {
          try { this.options.onStatsPosted(this.statsPosted); } catch (e2) { /* ignore */ }
        }
      }
    }

    /* ---------------------------------------------------------- teardown */
    _teardownTransport() {
      this._clearReconnect();
      this._clearGrace();
      if (this.connectTimer) { clearTimeout(this.connectTimer); this.connectTimer = null; }

      (window.__WS_MODULES__ || []).forEach(function (mod) {
        if (mod.releaseAll) { try { mod.releaseAll(); } catch (e) { /* ignore */ } }
      });
      if (this.ws) {
        const ws = this.ws;
        this.ws = null;
        if (window.ws === ws) window.ws = null;
        window.wsTransport = false;
        ws.onopen = null; ws.onmessage = null; ws.onerror = null; ws.onclose = null;
        try { ws.close(); } catch (e) { /* ignore */ }
      }
      if (this.dataOrdered) { try { this.dataOrdered.close(); } catch (e) { /* ignore */ } this.dataOrdered = null; }
      if (this.dataUnordered) { try { this.dataUnordered.close(); } catch (e) { /* ignore */ } this.dataUnordered = null; }
      if (window.dataChannelOrdered) window.dataChannelOrdered = null;
      if (window.dataChannelUnordered) window.dataChannelUnordered = null;
      if (this.wsPlayer) {
        try { this.wsPlayer.destroy(); } catch (e) { /* ignore */ }
        this.wsPlayer = null;
      }
      if (this.wsAudio) {
        try { this.wsAudio.destroy(); } catch (e) { /* ignore */ }
        this.wsAudio = null;
      }
      this._wsPending = [];
      if (this._transportActive) this._transportActive = null;
      if (this.pc) {
        const pc = this.pc;
        this.pc = null;
        pc.ontrack = null;
        pc.onconnectionstatechange = null;
        pc.oniceconnectionstatechange = null;
        try { pc.close(); } catch (e) { /* ignore */ }
      }
      if (this.video) {
        try { this.video.srcObject = null; } catch (e) { /* ignore */ }
      }
      if (this.audioEl) {
        try { this.audioEl.pause(); this.audioEl.srcObject = null; } catch (e) { /* ignore */ }
      }
      this._stopStats();
    }

    _teardown() {
      this._teardownTransport();
      if (this._onVisibility) {
        document.removeEventListener('visibilitychange', this._onVisibility);
        this._onVisibility = null;
        this._visibilityBound = false;
      }
    }
  }

  window.StreamSession = StreamSession;
  window.normalizeStreamConfig = normalizeConfig;
})();
