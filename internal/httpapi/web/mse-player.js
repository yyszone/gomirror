/*
 * gomirror H.264 MSE fallback.
 * Builds fragmented MP4 from scrcpy Annex-B access units so browsers without
 * WebCodecs (or browsers opened over plain HTTP) can use native H.264 decoding.
 * This file has no runtime CDN or external dependency.
 */
(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.GomirrorMSEPlayer = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  'use strict';

  const textEncoder = typeof TextEncoder !== 'undefined' ? new TextEncoder() : null;
  const EMPTY = new Uint8Array(0);

  function bytes(...values) { return new Uint8Array(values); }
  function u16(v) { return bytes((v >>> 8) & 255, v & 255); }
  function u32(v) { return bytes((v >>> 24) & 255, (v >>> 16) & 255, (v >>> 8) & 255, v & 255); }
  function u64(v) {
    const n = Math.max(0, Math.floor(Number(v) || 0));
    const hi = Math.floor(n / 0x100000000);
    const lo = n - hi * 0x100000000;
    return join([u32(hi), u32(lo)]);
  }
  function ascii(s) {
    if (textEncoder) return textEncoder.encode(s);
    return Uint8Array.from(s, c => c.charCodeAt(0));
  }
  function join(parts) {
    let size = 0;
    for (const part of parts) size += part ? part.byteLength : 0;
    const out = new Uint8Array(size);
    let offset = 0;
    for (const part of parts) {
      if (!part || !part.byteLength) continue;
      out.set(part, offset); offset += part.byteLength;
    }
    return out;
  }
  function box(type, ...parts) {
    const body = join(parts);
    return join([u32(body.byteLength + 8), ascii(type), body]);
  }
  function fullBox(type, version, flags, ...parts) {
    return box(type, bytes(version, (flags >>> 16) & 255, (flags >>> 8) & 255, flags & 255), ...parts);
  }

  const MATRIX = join([
    u32(0x00010000), u32(0), u32(0),
    u32(0), u32(0x00010000), u32(0),
    u32(0), u32(0), u32(0x40000000)
  ]);

  function makeAVC1(width, height, avcC) {
    const compressor = new Uint8Array(32);
    const visualSampleEntry = join([
      new Uint8Array(6), u16(1), u16(0), u16(0), u32(0), u32(0), u32(0),
      u16(width), u16(height), u32(0x00480000), u32(0x00480000), u32(0),
      u16(1), compressor, u16(0x0018), u16(0xffff)
    ]);
    return box('avc1', visualSampleEntry, box('avcC', avcC));
  }

  function makeInitSegment(config, width, height) {
    if (!config || !config.description || !config.codec) throw new Error('缺少 H.264 SPS/PPS 配置');
    width = Math.max(1, Math.min(16384, Number(width) || 1080));
    height = Math.max(1, Math.min(16384, Number(height) || 1920));

    const mvhd = fullBox('mvhd', 0, 0,
      u32(0), u32(0), u32(1000000), u32(0), u32(0x00010000), u16(0x0100),
      new Uint8Array(10), MATRIX, new Uint8Array(24), u32(2));

    const tkhd = fullBox('tkhd', 0, 7,
      u32(0), u32(0), u32(1), u32(0), u32(0), new Uint8Array(8),
      u16(0), u16(0), u16(0), u16(0), MATRIX,
      u32(width * 65536), u32(height * 65536));

    const mdhd = fullBox('mdhd', 0, 0, u32(0), u32(0), u32(1000000), u32(0), u16(0x55c4), u16(0));
    const hdlr = fullBox('hdlr', 0, 0,
      u32(0), ascii('vide'), new Uint8Array(12), ascii('VideoHandler\0'));
    const vmhd = fullBox('vmhd', 0, 1, u16(0), u16(0), u16(0), u16(0));
    const url = fullBox('url ', 0, 1);
    const dref = fullBox('dref', 0, 0, u32(1), url);
    const dinf = box('dinf', dref);
    const stsd = fullBox('stsd', 0, 0, u32(1), makeAVC1(width, height, config.description));
    const stbl = box('stbl', stsd,
      fullBox('stts', 0, 0, u32(0)),
      fullBox('stsc', 0, 0, u32(0)),
      fullBox('stsz', 0, 0, u32(0), u32(0)),
      fullBox('stco', 0, 0, u32(0)));
    const minf = box('minf', vmhd, dinf, stbl);
    const mdia = box('mdia', mdhd, hdlr, minf);
    const trak = box('trak', tkhd, mdia);
    const trex = fullBox('trex', 0, 0, u32(1), u32(1), u32(0), u32(0), u32(0));
    const mvex = box('mvex', trex);
    const moov = box('moov', mvhd, trak, mvex);
    const ftyp = box('ftyp', ascii('iso6'), u32(1), ascii('iso6'), ascii('mp41'), ascii('avc1'));
    return join([ftyp, moov]);
  }

  function makeFragment(sequence, samples, firstDecodeTime) {
    if (!samples.length) return EMPTY;
    const payload = join(samples.map(sample => sample.data));
    const mfhd = fullBox('mfhd', 0, 0, u32(sequence));
    const tfhd = fullBox('tfhd', 0, 0x020000, u32(1));
    const tfdt = fullBox('tfdt', 1, 0, u64(firstDecodeTime));

    function makeTrun(dataOffset) {
      const entries = [];
      for (const sample of samples) {
        entries.push(u32(Math.max(1, Math.min(1000000, sample.duration | 0))));
        entries.push(u32(sample.data.byteLength));
        // sample_depends_on=2 for IDR, and non-sync flag for delta frames.
        entries.push(u32(sample.key ? 0x02000000 : 0x01010000));
      }
      return fullBox('trun', 0, 0x000701, u32(samples.length), u32(dataOffset), ...entries);
    }

    let moof = box('moof', mfhd, box('traf', tfhd, tfdt, makeTrun(0)));
    moof = box('moof', mfhd, box('traf', tfhd, tfdt, makeTrun(moof.byteLength + 8)));
    return join([moof, box('mdat', payload)]);
  }

  function splitNALUnits(data) {
    const result = [];
    let start = -1;
    for (let i = 0; i + 3 < data.length;) {
      if (data[i] === 0 && data[i + 1] === 0 && data[i + 2] === 1) {
        if (start >= 0 && i > start) result.push(data.subarray(start, i));
        start = i + 3; i += 3; continue;
      }
      if (i + 4 <= data.length && data[i] === 0 && data[i + 1] === 0 && data[i + 2] === 0 && data[i + 3] === 1) {
        if (start >= 0 && i > start) result.push(data.subarray(start, i));
        start = i + 4; i += 4; continue;
      }
      i++;
    }
    if (start >= 0 && start < data.length) result.push(data.subarray(start));
    if (!result.length && data.length) result.push(data);
    return result.map(nal => {
      let end = nal.length;
      while (end > 0 && nal[end - 1] === 0) end--;
      return nal.subarray(0, end);
    }).filter(nal => nal.length > 0);
  }

  function annexBToAVCC(data) {
    const nals = splitNALUnits(data).filter(nal => {
      const type = nal[0] & 31;
      return type !== 7 && type !== 8 && type !== 9 && type !== 10 && type !== 11;
    });
    let total = 0;
    for (const nal of nals) total += 4 + nal.byteLength;
    const out = new Uint8Array(total);
    let offset = 0;
    for (const nal of nals) {
      out.set(u32(nal.byteLength), offset); offset += 4;
      out.set(nal, offset); offset += nal.byteLength;
    }
    return out;
  }

  function getMediaSource() {
    if (typeof window === 'undefined') return null;
    return window.MediaSource || window.WebKitMediaSource || window.ManagedMediaSource || null;
  }

  class H264MSEPlayer {
    constructor(video, options = {}) {
      this.video = video;
      this.options = options;
      this.mediaSource = null;
      this.sourceBuffer = null;
      this.objectURL = '';
      this.queue = [];
      this.pendingSamples = [];
      this.sequence = 1;
      this.originPTS = null;
      this.lastPTS = null;
      this.lastDuration = 16667;
      this.fps = Math.max(1, Math.min(120, Number(options.fps) || 60));
      this.destroyed = false;
      this.opened = false;
      this.allowAppend = true;
      this.managedMediaSource = false;
      this.waitingKey = true;
      this.mime = '';
      this.cleanupAt = 0;
      this.maxQueue = Math.max(4, Number(options.maxQueue) || 12);
      this.onFrame = options.onFrame || function () {};
      this.onStatus = options.onStatus || function () {};
      this.onError = options.onError || function () {};
      this.handleVideoError = () => {
        if (!this.destroyed && this.video.error) this.fail(new Error(`浏览器视频播放失败（MediaError ${this.video.error.code || 'unknown'}）`));
      };
    }

    static isSupported(codec) {
      const MS = getMediaSource();
      if (!MS || typeof MS.isTypeSupported !== 'function') return false;
      return MS.isTypeSupported(`video/mp4; codecs="${codec}"`);
    }

    configure(config, width, height) {
      const MS = getMediaSource();
      if (!MS || typeof MS.isTypeSupported !== 'function') {
        throw new Error('浏览器不支持 Media Source Extensions，无法使用原生 H.264 兼容模式');
      }
      this.mime = `video/mp4; codecs="${config.codec}"`;
      if (!MS.isTypeSupported(this.mime)) {
        throw new Error(`浏览器原生解码不支持 ${config.codec}，请更换支持 H.264 MP4 的浏览器`);
      }
      this.destroy();
      this.destroyed = false;
      this.queue = [];
      this.pendingSamples = [];
      this.sequence = 1;
      this.originPTS = null;
      this.lastPTS = null;
      this.lastDuration = Math.round(1000000 / this.fps);
      this.waitingKey = true;
      this.mediaSource = new MS();
      const Managed = typeof window !== 'undefined' ? window.ManagedMediaSource : null;
      this.managedMediaSource = !!(Managed && this.mediaSource instanceof Managed);
      this.allowAppend = !this.managedMediaSource;
      this.video.muted = true;
      this.video.autoplay = true;
      this.video.playsInline = true;
      this.video.setAttribute('playsinline', '');
      this.video.setAttribute('webkit-playsinline', '');
      this.video.preload = 'auto';
      // Safari iPhone only activates ManagedMediaSource when remote playback
      // is disabled (or an AirPlay source is supplied). This is a local viewer.
      if (this.managedMediaSource) this.video.disableRemotePlayback = true;
      this.video.addEventListener('error', this.handleVideoError);
      this.mediaSource.addEventListener('sourceopen', () => {
        if (this.destroyed || !this.mediaSource) return;
        try {
          this.sourceBuffer = this.mediaSource.addSourceBuffer(this.mime);
          this.sourceBuffer.mode = 'segments';
          this.sourceBuffer.addEventListener('updateend', () => { this.trimBuffer(); this.drain(); });
          this.sourceBuffer.addEventListener('error', () => this.fail(new Error('浏览器 MSE 视频缓冲区发生错误')));
          // Init segment must precede media fragments that may have arrived
          // while the asynchronous sourceopen event was pending.
          this.queue.unshift(makeInitSegment(config, width, height));
          this.opened = true;
          this.drain();
          this.onStatus('MSE 原生 H.264 解码已就绪');
        } catch (error) { this.fail(error); }
      }, { once: true });
      if (this.managedMediaSource) {
        this.mediaSource.addEventListener('startstreaming', () => {
          this.allowAppend = true;
          this.drain();
        });
        this.mediaSource.addEventListener('endstreaming', () => {
          this.allowAppend = false;
        });
      }
      this.objectURL = URL.createObjectURL(this.mediaSource);
      this.video.src = this.objectURL;
      // Mobile browsers may reject autoplay until the first media segment or
      // a user gesture. Retry after appending data and on a video tap.
      this.onStatus('播放器正在准备视频流');
      return true;
    }

    feed(annexB, timestampUS, keyFrame) {
      if (this.destroyed) return;
      const data = annexBToAVCC(annexB);
      if (!data.byteLength) return;
      if (this.waitingKey && !keyFrame) return;
      if (keyFrame) this.waitingKey = false;
      let pts = Number(timestampUS);
      if (!Number.isFinite(pts) || pts < 0) pts = this.lastPTS === null ? 0 : this.lastPTS + this.lastDuration;
      if (this.originPTS === null) this.originPTS = pts;
      pts = Math.max(0, pts - this.originPTS);
      const sample = { data, timestamp: pts, duration: this.lastDuration, key: !!keyFrame };

      if (this.lastPTS !== null && this.pendingSamples.length) {
        const previous = this.pendingSamples[this.pendingSamples.length - 1];
        const delta = pts - previous.timestamp;
        if (delta > 0 && delta <= 250000) previous.duration = Math.max(1, Math.min(250000, Math.round(delta)));
      }
      this.pendingSamples.push(sample);
      this.lastPTS = pts;
      this.lastDuration = Math.round(1000000 / this.fps);
      this.onFrame();

      // Two samples per fragment keeps append overhead small without adding
      // the 0.5s batching delay commonly seen in generic MSE players.
      if (this.pendingSamples.length >= 2) this.flushSamples(2);
    }

    flushSamples(count) {
      if (!this.pendingSamples.length || this.destroyed) return;
      const amount = Math.min(this.pendingSamples.length, Math.max(1, count | 0));
      const samples = this.pendingSamples.splice(0, amount);
      const fragment = makeFragment(this.sequence++, samples, samples[0].timestamp);
      if (this.queue.length >= this.maxQueue) {
        // MSE is slower than input. Keep the stream bounded; resume on the
        // next IDR rather than allowing unbounded latency and memory growth.
        this.queue.length = 0;
        this.pendingSamples.length = 0;
        this.waitingKey = true;
        this.onStatus('浏览器解码速度不足，正在等待下一关键帧恢复');
        return;
      }
      this.queue.push(fragment);
      this.drain();
    }

    drain() {
      if (this.destroyed || !this.allowAppend || !this.sourceBuffer || this.sourceBuffer.updating || !this.queue.length) return;
      const next = this.queue.shift();
      try {
        this.sourceBuffer.appendBuffer(next);
      } catch (error) {
        if (error && error.name === 'QuotaExceededError') {
          // Do not keep retrying the rejected fragment: that would create a
          // permanent append loop on devices with small MSE quotas.
          this.queue.length = 0;
          this.pendingSamples.length = 0;
          this.waitingKey = true;
          this.trimBuffer(true);
          this.onStatus('浏览器媒体缓冲区已满，正在等待关键帧恢复');
          return;
        }
        this.fail(error);
      }
    }

    trimBuffer(force = false) {
      const sb = this.sourceBuffer;
      if (!sb || sb.updating || !sb.buffered || !sb.buffered.length) return;
      const current = this.video.currentTime || 0;
      const start = sb.buffered.start(0);
      const end = sb.buffered.end(sb.buffered.length - 1);
      if (current - start > (force ? 1.2 : 5)) {
        try { sb.remove(start, Math.max(start, current - 1)); } catch {}
        return;
      }
      // Only jump when playback falls far behind; frequent small seeks cause
      // visible stutter on mobile hardware decoders.
      if (end - current > 1.5 && !this.video.seeking) {
        try { this.video.currentTime = Math.max(0, end - 0.35); } catch {}
      }
      const now = Date.now();
      if (now - this.cleanupAt > 800) {
        this.cleanupAt = now;
        if (this.video.paused && sb.buffered.length) this.video.play().catch(() => this.onStatus('点击视频画面开始播放'));
      }
    }

    fail(error) {
      if (this.destroyed) return;
      this.onError(error instanceof Error ? error : new Error(String(error)));
    }

    destroy() {
      this.destroyed = true;
      this.opened = false;
      this.allowAppend = false;
      this.queue = [];
      this.pendingSamples = [];
      if (this.video) {
        this.video.removeEventListener('error', this.handleVideoError);
        try { this.video.pause(); } catch {}
        this.video.removeAttribute('src');
        try { this.video.load(); } catch {}
      }
      if (this.mediaSource && this.mediaSource.readyState === 'open') {
        try { this.mediaSource.endOfStream(); } catch {}
      }
      if (this.objectURL) {
        try { URL.revokeObjectURL(this.objectURL); } catch {}
      }
      this.sourceBuffer = null;
      this.mediaSource = null;
      this.objectURL = '';
    }
  }

  return {
    H264MSEPlayer,
    makeInitSegment,
    makeFragment,
    splitNALUnits,
    annexBToAVCC
  };
});
