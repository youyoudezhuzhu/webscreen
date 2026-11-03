/* ==========================================================================
   WSVideoPlayer — decode raw Annex-B H.264 frames received over the WebSocket
   transport (remote / FN Connect compatible mode) and feed them into the
   existing <video> element as a MediaStream.

   Why: WebRTC media cannot traverse an HTTP(S)-only relay such as the fnOS
   FN Connect tunnel; the same session is then served over the signaling
   WebSocket. Chrome/Edge (and Safari 16.4+) can decode H.264 with WebCodecs in
   a secure context, which is exactly the situation for remote HTTPS access.
   ========================================================================== */
(function () {
  'use strict';

  function isSupported() {
    return typeof VideoDecoder !== 'undefined' &&
      typeof MediaStreamTrackGenerator !== 'undefined' &&
      typeof MediaStream !== 'undefined';
  }

  function hex2(n) { return (n < 16 ? '0' : '') + n.toString(16).toUpperCase(); }

  /** Split an Annex-B byte stream into NAL units. */
  function splitNals(bytes) {
    const nals = [];
    let i = 0;
    let start = -1;
    const len = bytes.length;
    while (i + 2 < len) {
      if (bytes[i] === 0 && bytes[i + 1] === 0 && bytes[i + 2] === 1) {
        if (start >= 0) nals.push(bytes.subarray(start, i));
        i += 3;
        start = i;
      } else {
        i += 1;
      }
    }
    if (start >= 0 && start < len) nals.push(bytes.subarray(start, len));
    if (!nals.length && len > 1) {
      // MediaCodec (H.264) on many devices emits a *raw* single NAL unit
      // without an Annex-B start code after the first frame. Treat the whole
      // buffer as one NAL when its header looks like a valid slice/parameter
      // set (forbidden_zero_bit = 0, type 1..23).
      const type = bytes[0] & 0x1f;
      const forbidden = (bytes[0] & 0x80) !== 0;
      if (!forbidden && type >= 1 && type <= 23) nals.push(bytes);
    }
    return nals;
  }

  function nalType(nal) { return nal.length ? (nal[0] & 0x1f) : 0; }

  /** AVCDecoderConfigurationRecord built from SPS/PPS. */
  function buildAvcC(sps, pps) {
    const size = 11 + sps.length + pps.length;
    const out = new Uint8Array(size);
    let o = 0;
    out[o++] = 1; // configurationVersion
    out[o++] = sps[1]; // AVCProfileIndication
    out[o++] = sps[2]; // profile_compatibility
    out[o++] = sps[3]; // AVCLevelIndication
    out[o++] = 0xff; // 111111 + lengthSizeMinusOne(3)
    out[o++] = 0xe1; // 111 + numOfSequenceParameterSets(1)
    out[o++] = (sps.length >> 8) & 0xff;
    out[o++] = sps.length & 0xff;
    out.set(sps, o); o += sps.length;
    out[o++] = 1; // numOfPictureParameterSets
    out[o++] = (pps.length >> 8) & 0xff;
    out[o++] = pps.length & 0xff;
    out.set(pps, o);
    return out;
  }

  /** Convert one Annex-B NAL to AVCC (4-byte length prefix). */
  function toAvcc(nal) {
    const out = new Uint8Array(4 + nal.length);
    out[0] = (nal.length >>> 24) & 0xff;
    out[1] = (nal.length >>> 16) & 0xff;
    out[2] = (nal.length >>> 8) & 0xff;
    out[3] = nal.length & 0xff;
    out.set(nal, 4);
    return out;
  }

  function WSVideoPlayer(video, opts) {
    this.video = video;
    this.opts = opts || {};
    this.sps = null;
    this.pps = null;
    this.configured = false;
    this.decoder = null;
    this.generator = null;
    this.writer = null;
    this.timestampUs = 0;
    this.frames = 0;
    this.bytes = 0;
    this.lastSize = null;
    this._lastDropLog = 0;
    this._started = false;
  }

  WSVideoPlayer.isSupported = isSupported;

  WSVideoPlayer.prototype.start = function () {
    if (this._started) return true;
    try {
      this.generator = new MediaStreamTrackGenerator({ kind: 'video' });
      this.writer = this.generator.writable.getWriter();
      this.video.srcObject = new MediaStream([this.generator]);
      const p = this.video.play();
      if (p && p.catch) p.catch(function () { /* autoplay is blocked until a user gesture */ });
      this._started = true;
      return true;
    } catch (e) {
      this._error('无法初始化视频输出：' + (e && e.message));
      return false;
    }
  };

  WSVideoPlayer.prototype._error = function (message) {
    if (this.opts.onError) this.opts.onError(message);
  };

  WSVideoPlayer.prototype._configure = function () {
    const sps = this.sps;
    const pps = this.pps;
    if (!sps || !pps) return false;
    if (sps.length < 4 || pps.length < 2) return false;
    const self = this;
    const config = {
      codec: 'avc1.' + hex2(sps[1]) + hex2(sps[2]) + hex2(sps[3]),
      description: buildAvcC(sps, pps).buffer,
      optimizeForLatency: true
    };
    // Configure synchronously: the current packet is usually the key frame
    // that made configuration possible, and it must be decoded right away
    // (a static remote screen may not produce another key frame for a long
    // time). Waiting for isConfigSupported() would silently drop it.
    try {
      this.decoder = new VideoDecoder({
        output: function (frame) { self._onFrame(frame); },
        error: function (e) { self._onDecoderError(e); }
      });
      this.decoder.configure(config);
      this.configured = true;
      if (self.opts.onConfigured) self.opts.onConfigured(config.codec);
    } catch (e) {
      this._error('视频解码初始化失败：' + (e && e.message));
      try { if (this.decoder) this.decoder.close(); } catch (ignored) { /* ignore */ }
      this.decoder = null;
      return false;
    }
    return true;
  };

  WSVideoPlayer.prototype._onDecoderError = function (e) {
    this._error('视频解码错误：' + (e && e.message));
    // Recover by dropping the decoder; the next SPS/PPS + key frame reconfigures.
    try { if (this.decoder) this.decoder.close(); } catch (ignored) { /* ignore */ }
    this.decoder = null;
    this.configured = false;
    this.sps = null;
    this.pps = null;
  };

  WSVideoPlayer.prototype._onFrame = function (frame) {
    const self = this;
    this.frames += 1;
    if (this.opts.onStats) {
      this.opts.onStats({ frames: this.frames, bytes: this.bytes });
    }
    if (!this.lastSize || this.lastSize.w !== frame.displayWidth || this.lastSize.h !== frame.displayHeight) {
      this.lastSize = { w: frame.displayWidth, h: frame.displayHeight };
      if (this.opts.onSize) this.opts.onSize(frame.displayWidth, frame.displayHeight);
    }
    try {
      this.writer.write(frame).catch(function () {
        try { frame.close(); } catch (ignored) { /* ignore */ }
      });
    } catch (e) {
      try { frame.close(); } catch (ignored) { /* ignore */ }
    }
  };

  /** push one binary WS frame (already stripped of the transport header). */
  WSVideoPlayer.prototype.push = function (payload) {
    if (!payload || !payload.byteLength) return;
    const bytes = payload instanceof Uint8Array ? payload : new Uint8Array(payload);
    this.bytes += bytes.length;

    const nals = splitNals(bytes);
    if (!nals.length) return;

    let hasKey = false;
    for (let i = 0; i < nals.length; i++) {
      const t = nalType(nals[i]);
      if (t === 7) this.sps = nals[i];
      else if (t === 8) this.pps = nals[i];
      else if (t === 5) hasKey = true; // IDR slice
    }

    if (!this.configured) {
      if (this.sps && this.pps && hasKey) this._configure();
      // Until the decoder is configured only SPS/PPS + a key frame are useful.
      if (!this.configured) return;
    }
    if (!this.decoder) return;

    // Drop non-key frames while the decoder is far behind (protects latency on
    // slow remote links; the next key frame restores the picture).
    const maxQueue = this.opts && this.opts.lowLatency ? 6 : 20;
    if (!hasKey && this.decoder.decodeQueueSize > maxQueue) return;

    const chunks = [];
    for (let i = 0; i < nals.length; i++) {
      const t = nalType(nals[i]);
      if (t === 7 || t === 8) continue; // parameter sets go in the description
      chunks.push(toAvcc(nals[i]));
    }
    if (!chunks.length) return;

    let total = 0;
    for (let i = 0; i < chunks.length; i++) total += chunks[i].length;
    const data = new Uint8Array(total);
    let off = 0;
    for (let i = 0; i < chunks.length; i++) { data.set(chunks[i], off); off += chunks[i].length; }

    this.timestampUs += 33333; // 30fps presentation clock is enough for decode
    try {
      this.decoder.decode(new EncodedVideoChunk({
        type: hasKey ? 'key' : 'delta',
        timestamp: this.timestampUs,
        data: data
      }));
    } catch (e) {
      if (Date.now() - this._lastDropLog > 3000) {
        this._lastDropLog = Date.now();
        if (window.WS && window.WS.addLog) window.WS.addLog('warning', 'ws-media', 'decode chunk dropped: ' + (e && e.message));
      }
    }
  };

  WSVideoPlayer.prototype.destroy = function () {
    try { if (this.decoder) this.decoder.close(); } catch (e) { /* ignore */ }
    try { if (this.writer) this.writer.close(); } catch (e) { /* ignore */ }
    try { if (this.generator) this.generator.stop(); } catch (e) { /* ignore */ }
    this.decoder = null;
    this.configured = false;
    this.sps = null;
    this.pps = null;
    if (this.video && this.video.srcObject) {
      try { this.video.srcObject = null; } catch (e) { /* ignore */ }
    }
    this._started = false;
  };

  /* ------------------------------------------------------------------------
   WSAudioPlayer — Opus frames received over the WebSocket transport.
   Video is rendered as soon as it decodes; audio is deliberately scheduled
   ~250ms ahead so a jittery relay cannot make it stutter (the user asked for
   "video low latency, sound slightly delayed"). */
  function WSAudioPlayer(opts) {
    this.opts = opts || {};
    this.ctx = null;
    this.decoder = null;
    this.configured = false;
    this.description = null;
    this.nextTime = 0;
    this.frames = 0;
    this.samples = 0;
    this.bufferSec = (opts && opts.bufferSec) || 0.25;
    this._ts = 0;
    this._failed = false;
  }

  WSAudioPlayer.isSupported = function () {
    return typeof AudioDecoder !== 'undefined' && typeof AudioContext !== 'undefined';
  };

  WSAudioPlayer.prototype.start = function () {
    if (this.ctx) return true;
    try {
      this.ctx = new AudioContext({ latencyHint: 'interactive' });
      if (window.__wsdbg) window.__wsAudioPlayer = this;
      if (this.ctx.state === 'suspended') this.ctx.resume().catch(function () {});
      return true;
    } catch (e) {
      this._fail('AudioContext: ' + (e && e.message));
      return false;
    }
  };

  WSAudioPlayer.prototype._fail = function (msg) {
    if (this._failed) return;
    this._failed = true;
    if (this.opts.onError) this.opts.onError(msg);
  };

  WSAudioPlayer.prototype._configure = function () {
    if (this.decoder || this._failed) return;
    if (typeof AudioDecoder === 'undefined') { this._fail('AudioDecoder unavailable'); return; }
    const self = this;
    const make = function (withDescription) {
      const cfg = { codec: 'opus', sampleRate: 48000, numberOfChannels: 2 };
      if (withDescription && self.description) cfg.description = self.description;
      const dec = new AudioDecoder({
        output: function (data) { self._onData(data); },
        error: function (e) { self._fail('audio decode: ' + (e && e.message)); }
      });
      dec.configure(cfg);
      return dec;
    };
    try {
      this.decoder = make(true);
    } catch (e) {
      try { this.decoder = make(false); } catch (e2) { this._fail('audio configure: ' + (e2 && e2.message)); return; }
    }
    this.configured = true;
    if (this.opts.onConfigured) this.opts.onConfigured();
  };

  WSAudioPlayer.prototype._onData = function (data) {
    if (!this.ctx) return;
    try {
      const ch = data.numberOfChannels;
      const frames = data.numberOfFrames;
      const rate = data.sampleRate;
      const buf = this.ctx.createBuffer(ch, frames, rate);
      for (let c = 0; c < ch; c++) {
        const arr = new Float32Array(frames);
        data.copyTo(arr, { planeIndex: c, format: 'f32-planar' });
        buf.copyToChannel(arr, c);
      }
      const src = this.ctx.createBufferSource();
      src.buffer = buf;
      src.connect(this.ctx.destination);
      const minStart = this.ctx.currentTime + this.bufferSec;
      const when = Math.max(minStart, this.nextTime || 0);
      src.start(when);
      this.nextTime = when + frames / rate;
      this.frames += 1;
      this.samples += frames;
    } catch (e) {
      this._fail('audio playback: ' + (e && e.message));
    } finally {
      try { data.close(); } catch (ignored) { /* ignore */ }
    }
  };

  WSAudioPlayer.prototype.push = function (payload) {
    if (!payload || !payload.byteLength || this._failed) return;
    const bytes = payload instanceof Uint8Array ? payload : new Uint8Array(payload);
    // scrcpy sends the OggOpus header as the first audio packet.
    const isOpusHead = bytes.length >= 8 &&
      bytes[0] === 0x4f && bytes[1] === 0x70 && bytes[2] === 0x75 && bytes[3] === 0x73 &&
      bytes[4] === 0x48 && bytes[5] === 0x65 && bytes[6] === 0x61 && bytes[7] === 0x64;
    if (isOpusHead) {
      if (!this.description) this.description = payload.slice(0);
      return;
    }
    if (!this.ctx) this.start();
    if (!this.configured) this._configure();
    if (!this.decoder || this._failed) return;
    this._ts += 20000; // 20ms mono/stereo packet clock (metadata only)
    try {
      this.decoder.decode(new EncodedAudioChunk({ type: 'key', timestamp: this._ts, data: payload }));
    } catch (e) {
      this._fail('audio chunk: ' + (e && e.message));
    }
  };

  WSAudioPlayer.prototype.destroy = function () {
    try { if (this.decoder) this.decoder.close(); } catch (e) { /* ignore */ }
    try { if (this.ctx) this.ctx.close(); } catch (e) { /* ignore */ }
    this.decoder = null;
    this.ctx = null;
    this.configured = false;
  };

  window.WSVideoPlayer = WSVideoPlayer;
  window.WSAudioPlayer = WSAudioPlayer;
})();
