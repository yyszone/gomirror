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

  function getMediaSource(codec) {
    if (typeof window === 'undefined') return null;
    const mime = codec ? `video/mp4; codecs="${codec}"` : '';
    // On iOS, ManagedMediaSource is the preferred streaming implementation.
    // Select by actual codec support instead of stopping at the first defined API.
    const candidates = [window.ManagedMediaSource, window.MediaSource, window.WebKitMediaSource];
    for (const Candidate of candidates) {
      if (typeof Candidate !== 'function') continue;
      if (!codec || (typeof Candidate.isTypeSupported === 'function' && Candidate.isTypeSupported(mime))) return Candidate;
    }
    return null;
  }

  class H264MSEPlayer {
    constructor(video, options = {}) {
      this.video = video;
      this.options = options;
      this.mediaSource = null;
      this.sourceBuffer = null;
      this.objectURL = '';
      this.initSegment = null;
      this.queue = [];
      // Hold the newest access unit until the next scrcpy PTS arrives. Scrcpy
      // is change-driven on many devices; using a fixed 16.7ms sample duration
      // creates timeline holes at e.g. 17 FPS and MSE freezes on its first frame.
      this.pendingSample = null;
      this.readySamples = [];
      this.sequence = 1;
      this.originPTS = null;
      this.lastPTS = null;
      this.lastDuration = 100000;
      this.nextDecodeTime = 0;
      this.fps = Math.max(1, Math.min(120, Number(options.fps) || 60));
      this.destroyed = false;
      this.opened = false;
      this.allowAppend = true;
      this.managedMediaSource = false;
      this.waitingKey = true;
      this.mime = '';
      this.cleanupAt = 0;
      this.flushTimer = 0;
      this.idleTimer = 0;
      this.maxQueue = Math.max(4, Number(options.maxQueue) || 10);
      // MSE append-per-frame is especially unstable on mobile Safari/Chromium:
      // it keeps the buffered edge only a few milliseconds ahead and causes
      // repeated waiting/playing transitions. Batch a few access units into
      // one fMP4 fragment while keeping a bounded live latency.
      this.batchSize = Math.max(1, Math.min(6, Number(options.batchSize) || 2));
      this.batchDelayMs = Math.max(25, Math.min(180, Number(options.batchDelayMs) || 60));
      this.appendingMedia = false;
      this.waitingForData = false;
      this.quotaRetryCount = 0;
      this.appendedFragments = 0;
      this.appendedSamples = 0;
      this.lastFrameAt = 0;
      this.lastAppendAt = 0;
      this.lastRecoveryAt = 0;
      this.recoveryTimer = 0;
      this.onFrame = options.onFrame || function () {};
      this.onStatus = options.onStatus || function () {};
      this.onStats = options.onStats || function () {};
      this.onError = options.onError || function () {};
      this.handleVideoError = () => {
        if (!this.destroyed && this.video.error) this.fail(new Error(`浏览器视频播放失败（MediaError ${this.video.error.code || 'unknown'}）`));
      };
    }

    static isSupported(codec) {
      const MS = getMediaSource(codec);
      return !!(MS && typeof MS.isTypeSupported === 'function' && MS.isTypeSupported(`video/mp4; codecs="${codec}"`));
    }

    configure(config, width, height) {
      const MS = getMediaSource(config && config.codec);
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
      this.pendingSample = null;
      this.readySamples = [];
      this.appendingMedia = false;
      this.sequence = 1;
      this.originPTS = null;
      this.lastPTS = null;
      // Use a conservative initial frame duration; subsequent samples replace
      // it with the encoder's measured PTS delta.
      this.lastDuration = Math.max(50000, Math.round(1000000 / this.fps));
      this.nextDecodeTime = 0;
      this.appendingMedia = false;
      this.waitingForData = false;
      this.quotaRetryCount = 0;
      this.initSegment = makeInitSegment(config, width, height);
      this.appendedFragments = 0;
      this.appendedSamples = 0;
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
      this.video.controls = false;
      this.video.disablePictureInPicture = true;
      // Safari iPhone only activates ManagedMediaSource when remote playback
      // is disabled (or an AirPlay source is supplied). This is a local viewer.
      if (this.managedMediaSource) this.video.disableRemotePlayback = true;
      this.video.addEventListener('error', this.handleVideoError);
      this.mediaSource.addEventListener('sourceopen', () => {
        if (this.destroyed || !this.mediaSource) return;
        try {
          this.sourceBuffer = this.mediaSource.addSourceBuffer(this.mime);
          this.sourceBuffer.mode = 'segments';
          this.sourceBuffer.addEventListener('updateend', () => {
            if (this.appendingMedia) {
              this.appendedFragments++;
              this.quotaRetryCount = 0;
              this.appendingMedia = false;
              this.lastAppendAt = performance.now();
            }
            this.trimBuffer();
            this.drain();
            this.resumePlaybackIfReady();
            this.onStats(this.stats());
          });
          this.sourceBuffer.addEventListener('error', () => this.fail(new Error('浏览器 MSE 视频缓冲区发生错误')));
          // Init segment must precede media fragments that may have arrived
          // while the asynchronous sourceopen event was pending.
          this.queue.unshift(this.initSegment);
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
      // Mobile MediaSource implementations may report `waiting` while new
      // append() data is already available. A small watchdog repairs the
      // playhead if it fell outside every buffered range after eviction.
      this.recoveryTimer = setInterval(() => {
        if (!this.destroyed) {
          this.trimBuffer();
          this.resumePlaybackIfReady();
        }
      }, 500);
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

      if (this.pendingSample) {
        const delta = pts - this.pendingSample.timestamp;
        if (delta > 0 && delta <= 1000000) {
          // Use the real inter-frame interval (scrcpy PTS is in microseconds).
          this.pendingSample.duration = Math.max(1000, Math.min(1000000, Math.round(delta)));
          this.lastDuration = Math.round(this.lastDuration * 0.75 + this.pendingSample.duration * 0.25);
        } else {
          this.pendingSample.duration = this.lastDuration;
        }
        this.readySamples.push(this.pendingSample);
      }
      this.pendingSample = sample;
      this.lastPTS = pts;
      this.lastFrameAt = performance.now();
      this.onFrame();

      // Batch complete samples (normally 3 frames, about 50-180 ms depending
      // on device FPS) so MSE has enough contiguous media ahead to avoid
      // starving the native decoder on mobile browsers.
      if (this.readySamples.length >= this.batchSize) {
        this.flushReadySamples(this.batchSize);
      } else if (this.readySamples.length && !this.flushTimer) {
        this.flushTimer = setTimeout(() => {
          this.flushTimer = 0;
          this.flushReadySamples();
        }, this.batchDelayMs);
      }

      // A static/change-driven screen may pause for seconds. Flush the tail
      // quickly so the latest image is visible; the next batch resumes from
      // the contiguous decode timeline when the screen changes again.
      if (this.idleTimer) clearTimeout(this.idleTimer);
      this.idleTimer = setTimeout(() => {
        this.idleTimer = 0;
        if (this.pendingSample && !this.destroyed) {
          this.pendingSample.duration = Math.max(50000, Math.min(250000, this.lastDuration));
          this.readySamples.push(this.pendingSample);
          this.pendingSample = null;
        }
        this.flushReadySamples();
      }, 120);
    }

    flushReadySamples(count) {
      if (this.flushTimer) { clearTimeout(this.flushTimer); this.flushTimer = 0; }
      if (!this.readySamples.length || this.destroyed) return;
      if (this.queue.length >= this.maxQueue) {
        this.queue.length = 0;
        this.readySamples.length = 0;
        this.pendingSample = null;
        this.waitingKey = true;
        this.onStatus(`MSE 追加队列达到上限 ${this.maxQueue}，已清理积压帧并等待下一关键帧`);
        return;
      }

      const requested = count == null ? this.readySamples.length : Math.max(1, count | 0);
      const amount = Math.min(this.readySamples.length, requested);
      const samples = this.readySamples.splice(0, amount);

      // MSE's segmented timeline must remain contiguous. Real PTS is used to
      // determine durations, while tfdt uses a monotonic decode clock. This
      // handles long idle gaps without leaving unbuffered holes in the video.
      const currentUS = Number(this.video.currentTime || 0) * 1000000;
      const hasBufferedRange = !!(this.sourceBuffer && this.sourceBuffer.buffered && this.sourceBuffer.buffered.length);
      // If browser eviction removed every range, the media element may stay
      // parked at the previous live edge while tfdt keeps increasing. Rebase
      // the next fragment close to the playhead instead of creating a gap that
      // can never be crossed by the native decoder.
      if (!hasBufferedRange && this.appendedSamples > 0 && Number.isFinite(currentUS) &&
          Math.abs(this.nextDecodeTime - currentUS) > 500000) {
        this.nextDecodeTime = Math.max(0, Math.round(currentUS + 20000));
        this.onStatus('检测到 MSE 缓冲区为空，已将视频时间线重新对齐到当前播放位置');
      } else if (Number.isFinite(currentUS) && currentUS > this.nextDecodeTime + 120000) {
        this.nextDecodeTime = Math.ceil(currentUS + 20000);
      }
      const fragment = makeFragment(this.sequence++, samples, this.nextDecodeTime);
      let duration = 0;
      for (const item of samples) duration += Math.max(1000, item.duration || this.lastDuration);
      this.nextDecodeTime += duration;
      this.appendedSamples += samples.length;
      this.queue.push(fragment);
      this.drain();
    }

    stats() {
      const sb = this.sourceBuffer;
      let buffered = [];
      if (sb && sb.buffered) {
        for (let i = 0; i < sb.buffered.length; i++) {
          buffered.push([Number(sb.buffered.start(i).toFixed(3)), Number(sb.buffered.end(i).toFixed(3))]);
        }
      }
      return {
        currentTime: Number((this.video.currentTime || 0).toFixed(3)),
        readyState: this.video.readyState,
        paused: this.video.paused,
        seeking: this.video.seeking,
        mediaSourceState: this.mediaSource ? this.mediaSource.readyState : 'none',
        sourceUpdating: !!(sb && sb.updating),
        buffered,
        queueDepth: this.queue.length,
        readySamples: this.readySamples.length,
        bufferAhead: buffered.length ? Number((buffered[buffered.length - 1][1] - (this.video.currentTime || 0)).toFixed(3)) : 0,
        videoWidth: this.video.videoWidth || 0,
        videoHeight: this.video.videoHeight || 0,
        hasPendingSample: !!this.pendingSample,
        appendedFragments: this.appendedFragments,
        appendedSamples: this.appendedSamples,
        nextDecodeTime: Number((this.nextDecodeTime / 1000000).toFixed(3)),
        lastFrameAgeMs: this.lastFrameAt ? Math.round(performance.now() - this.lastFrameAt) : null,
        lastAppendAgeMs: this.lastAppendAt ? Math.round(performance.now() - this.lastAppendAt) : null
      };
    }

    drain() {
      if (this.destroyed || !this.allowAppend || !this.sourceBuffer || this.sourceBuffer.updating || !this.queue.length) return;
      const next = this.queue.shift();
      try {
        this.appendingMedia = next !== this.initSegment;
        this.sourceBuffer.appendBuffer(next);
      } catch (error) {
        if (error && error.name === 'QuotaExceededError') {
          // Preserve the rejected fragment. Reclaim old media first, then
          // retry after SourceBuffer emits updateend; silently discarding it
          // can leave the screen frozen until the next encoder keyframe.
          this.appendingMedia = false;
          this.quotaRetryCount++;
          if (this.quotaRetryCount <= 2) {
            this.queue.unshift(next);
            const removed = this.trimBuffer(true);
            if (removed) {
              this.onStatus(`浏览器媒体缓冲区达到上限，正在回收旧数据并重试（${this.quotaRetryCount}/2）`);
              return;
            }
            this.queue.shift();
          }
          this.readySamples.length = 0;
          this.pendingSample = null;
          this.waitingKey = true;
          this.fail(new Error('浏览器媒体缓冲区已满，且当前没有可回收的旧数据；请降低投屏分辨率/码率或刷新投屏'));
          return;
        }
        this.fail(error);
      }
    }

    resumePlaybackIfReady() {
      if (this.destroyed || !this.video) return;
      const sb = this.sourceBuffer;
      if (!sb || !sb.buffered || !sb.buffered.length) return;
      const end = sb.buffered.end(sb.buffered.length - 1);
      const ahead = end - (this.video.currentTime || 0);
      // If currentTime is outside the buffered ranges (a common outcome after
      // aggressive mobile MSE eviction), seek to the newest decodable edge.
      let containsCurrent = false;
      const current = this.video.currentTime || 0;
      for (let i = 0; i < sb.buffered.length; i++) {
        if (current >= sb.buffered.start(i) - 0.05 && current <= sb.buffered.end(i) + 0.05) {
          containsCurrent = true;
          break;
        }
      }
      if (!containsCurrent && end > 0.05 && performance.now() - this.lastRecoveryAt > 500) {
        const start = sb.buffered.start(sb.buffered.length - 1);
        const target = Math.max(start + 0.02, end - 0.20);
        if (Number.isFinite(target) && Math.abs(target - current) > 0.08) {
          try {
            this.video.currentTime = target;
            this.lastRecoveryAt = performance.now();
            this.onStatus(`播放位置脱离缓冲区，已追到最新画面（${target.toFixed(2)}s）`);
          } catch {}
        }
      }
      // A video element can become paused after mobile tab suspension or a
      // decoder starvation event. The previous paused guard prevented it
      // from ever being resumed after new MSE data arrived.
      if (ahead > 0.02 && (this.video.paused || this.waitingForData || this.video.readyState < 3)) {
        this.waitingForData = false;
        this.video.play().catch(() => this.onStatus('浏览器暂不允许自动播放；轻触投屏画面恢复播放'));
      }
    }

    trimBuffer(force = false) {
      const sb = this.sourceBuffer;
      if (!sb || sb.updating || !sb.buffered || !sb.buffered.length) return false;
      const current = this.video.currentTime || 0;
      const last = sb.buffered.length - 1;
      const start = sb.buffered.start(0);
      const end = sb.buffered.end(last);
      const now = performance.now();

      // Never remove through the live edge. The old calculation used only
      // currentTime; when currentTime had advanced beyond buffered.end(),
      // remove(start, currentTime - 2.2) could erase the entire SourceBuffer.
      // Preserve at least 2.5s of the newest media under all circumstances.
      const historyLimit = force ? 6.0 : 10.0;
      if (current - start > historyLimit && end - start > 4.0) {
        const removeEnd = Math.min(current - 4.0, end - 2.5);
        if (removeEnd > start + 0.5) {
          try { sb.remove(start, removeEnd); return true; } catch {}
        }
      }

      // Keep the player near the live edge, but only seek when it is truly
      // outside the playable range or more than 2.5s behind. Avoid repeated
      // currentTime assignments, which themselves cause decoder stalls.
      let inRange = false;
      for (let i = 0; i < sb.buffered.length; i++) {
        if (current >= sb.buffered.start(i) - 0.05 && current <= sb.buffered.end(i) + 0.05) {
          inRange = true;
          break;
        }
      }
      if (!this.video.seeking && now - this.lastRecoveryAt > 700 &&
          ((!inRange && Math.abs(end - current) > 0.08) || end - current > 2.5)) {
        const liveStart = sb.buffered.start(last);
        const target = Math.max(liveStart + 0.02, end - 0.25);
        try {
          this.video.currentTime = target;
          this.lastRecoveryAt = now;
          this.onStatus(`MSE 播放延迟已纠正，追到最新缓冲位置 ${target.toFixed(2)}s`);
        } catch {}
      }
      return false;
    }

    resync() {
      if (this.destroyed) return;
      this.waitingKey = true;
      this.pendingSample = null;
      this.readySamples = [];
      this.queue = [];
      if (this.flushTimer) { clearTimeout(this.flushTimer); this.flushTimer = 0; }
      if (this.idleTimer) { clearTimeout(this.idleTimer); this.idleTimer = 0; }
      this.waitingForData = true;
    }

    fail(error) {
      if (this.destroyed) return;
      this.onError(error instanceof Error ? error : new Error(String(error)));
      this.waitingForData = true;
    }

    destroy() {
      this.destroyed = true;
      this.opened = false;
      this.allowAppend = false;
      this.queue = [];
      this.pendingSample = null;
      this.readySamples = [];
      this.appendingMedia = false;
      if (this.flushTimer) { clearTimeout(this.flushTimer); this.flushTimer = 0; }
      if (this.idleTimer) { clearTimeout(this.idleTimer); this.idleTimer = 0; }
      if (this.recoveryTimer) { clearInterval(this.recoveryTimer); this.recoveryTimer = 0; }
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
      this.initSegment = null;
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
