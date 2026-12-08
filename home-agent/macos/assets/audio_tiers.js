'use strict';

// Adaptive audio for the screen viewer: the Work PC's tagged audio records
// (see "Adaptive audio" in docs/screen-live-protocol.md) become one
// continuous 48 kHz stereo stream. Each stream (one per quality tier) is
// decoded on its own; when the Work PC switches tiers it sends the old and
// the new stream side by side for a while. Every record is stamped with the
// moment of the Work PC's sound it decodes to, and the decoder hands that
// moment back with its output, so the receiver crossfades from the old
// stream into the new one at the same moment and the switch cannot be
// heard. A port of AudioReceiver in
// internal/screenview/live_audio_tiers.go; samples here are Float32 in
// [-1, 1], interleaved stereo.

(function (root) {
  const OUTPUT_RATE = 48000;
  const TAG_AAC = 1, TAG_FLAC_CONFIG = 3, TAG_FLAC = 4;
  const RECORD_HEADER = 11;
  // Streams reach the viewer up to about 80 ms apart (a codec's own delay
  // plus the frames encoders and decoders wait for); see AudioReceiver in
  // internal/screenview/live_audio_tiers.go for the measurements.
  const HOLD = 4320;     // frames held back (90 ms), enough to crossfade into a stream that is behind
  const FADE = 960;      // 20 ms raised-cosine crossfade
  const WARMUP = 2048;   // a new stream's first frames may hold its codec's priming
  const RESYNC = 4096;   // a stamp this far past a stream's end means records were lost
  const STALLED = 9600;  // new-stream frames after the old one stopped before switching anyway

  // parseAudioRecord splits a tagged record: tag(1) stream(2) stamp(8) data;
  // the stamp (position) is the Work PC's 48 kHz frame its data decodes to.
  function parseAudioRecord(bytes) {
    const data = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
    if (data.length < RECORD_HEADER) return null;
    const view = new DataView(data.buffer, data.byteOffset, data.byteLength);
    const position = view.getUint32(3) * 4294967296 + view.getUint32(7);
    return { tag: data[0], stream: view.getUint16(1), position, data: data.subarray(RECORD_HEADER) };
  }

  // streamBefore reports whether stream a precedes b (ids wrap around).
  function streamBefore(a, b) { return ((((a - b) & 0xFFFF) << 16) >> 16) < 0; }

  // resampleToOutput converts planar audio at any rate and channel count to
  // interleaved 48 kHz stereo: mono is copied to both sides, the rate is
  // linearly interpolated (averaged when it falls), as ResamplePCM does.
  function resampleToOutput(planes, rate) {
    const frames = planes.length ? planes[0].length : 0;
    if (!frames) return new Float32Array(0);
    const left = planes[0], right = planes.length > 1 ? planes[1] : planes[0];
    if (rate === OUTPUT_RATE) {
      const out = new Float32Array(frames * 2);
      for (let i = 0; i < frames; i++) { out[2 * i] = left[i]; out[2 * i + 1] = right[i]; }
      return out;
    }
    const outFrames = Math.floor(frames * OUTPUT_RATE / rate);
    const out = new Float32Array(outFrames * 2);
    const step = Math.ceil(rate / OUTPUT_RATE);
    for (let i = 0; i < outFrames; i++) {
      const position = i * rate / OUTPUT_RATE;
      const base = Math.floor(position), fraction = position - base, next = Math.min(base + 1, frames - 1);
      for (let c = 0; c < 2; c++) {
        const plane = c ? right : left;
        let value;
        if (rate > OUTPUT_RATE) {
          value = 0;
          for (let k = 0; k < step; k++) value += plane[Math.min(base + k, frames - 1)];
          value /= step;
        } else {
          value = plane[base] * (1 - fraction) + plane[next] * fraction;
        }
        out[2 * i + c] = value;
      }
    }
    return out;
  }

  function monoMix(samples) {
    const out = new Float64Array(samples.length >> 1);
    for (let i = 0; i < out.length; i++) out[i] = (samples[2 * i] + samples[2 * i + 1]) / 2;
    return out;
  }

  // crossfade mixes fade frames of old (from its start) into fresh (from
  // frame continueAt) with a raised-cosine curve.
  function crossfade(old, fresh, continueAt, fade) {
    const out = new Float32Array(fade * 2);
    for (let i = 0; i < fade; i++) {
      const weight = 0.5 - 0.5 * Math.cos(Math.PI * i / fade);
      for (let c = 0; c < 2; c++) {
        const value = old[2 * i + c] * (1 - weight) + fresh[2 * (continueAt + i) + c] * weight;
        out[2 * i + c] = Math.max(-1, Math.min(1, value));
      }
    }
    return out;
  }

  function concat(a, b) {
    if (!a.length) return b;
    if (!b.length) return a;
    const out = new Float32Array(a.length + b.length);
    out.set(a); out.set(b, a.length);
    return out;
  }

  // AudioReceiver takes tagged records and plays a continuous stream.
  // openDecoder(tag, data, deliver) opens a stream's decoder from its first
  // record and returns { decode(tag, data, stamp), close() }; the decoder
  // calls deliver(interleaved48kStereo, stamp) with decoded sound in order,
  // possibly later (WebCodecs decodes asynchronously), where stamp is the
  // Work PC's 48 kHz frame of its first sample (from the decoder's output
  // timestamp; omitted, the sound follows on from the last), and
  // deliver(null) when it fails. output(interleaved48kStereo) plays sound.
  class AudioReceiver {
    constructor(openDecoder, output, options) {
      const settings = options || {};
      this.openDecoder = openDecoder;
      this.output = output;
      this.hold = settings.hold || HOLD;
      this.fade = settings.fade || FADE;
      this.onSwitch = settings.onSwitch || null;
      this.current = null;
      this.next = null;
      this.freshWhenOldGrew = 0;
    }

    close() {
      for (const stream of [this.current, this.next]) if (stream) this.closeStream(stream);
      this.current = null; this.next = null;
    }

    closeStream(stream) {
      stream.closed = true;
      try { if (stream.decoder) stream.decoder.close(); } catch (error) { /* already closed */ }
    }

    add(record) {
      const parsed = parseAudioRecord(record);
      if (!parsed) return false;
      const { tag, stream: id, position, data } = parsed;
      let stream;
      if (this.current && id === this.current.id) stream = this.current;
      else if (this.next && id === this.next.id) stream = this.next;
      else if (this.current && streamBefore(id, this.current.id)) return false; // an old stream's last records
      else {
        stream = { id, decoder: null, pcm: new Float32Array(0), first: position, start: position, started: false, closed: false, failed: false };
        try {
          stream.decoder = this.openDecoder(tag, data, (pcm, stamp) => this.deliver(stream, pcm, stamp));
        } catch (error) {
          stream.decoder = null;
        }
        if (!stream.decoder) stream.failed = true;
        if (!this.current) this.current = stream;
        else {
          if (this.next) this.closeStream(this.next);
          this.next = stream;
          this.freshWhenOldGrew = 0;
        }
      }
      if (stream.failed || stream.closed) return false;
      try { stream.decoder.decode(tag, data, position); } catch (error) { this.deliver(stream, null); return false; }
      return true;
    }

    deliver(stream, pcm, stamp) {
      if (stream.closed || (stream !== this.current && stream !== this.next)) return;
      if (pcm === null) {
        // A failed current stream is forgotten so its next record opens a
        // new decoder (AAC can start at any frame; FLAC waits for the next
        // stream's config). A failed next stream stays, so its later records
        // are ignored.
        stream.failed = true;
        this.closeStream(stream);
        if (stream === this.current && !this.next) this.current = null;
        return;
      }
      if (pcm.length) {
        const end = stream.start + stream.pcm.length / 2;
        if (!stream.started) {
          stream.started = true;
          if (typeof stamp === 'number') stream.start = stamp;
        } else if (typeof stamp === 'number' && stamp - end > RESYNC) {
          // Records were lost: keep the sound at its stamps with silence.
          const gap = stamp - end;
          if (gap > OUTPUT_RATE) {
            stream.pcm = new Float32Array(0);
            stream.start = stamp;
          } else {
            stream.pcm = concat(stream.pcm, new Float32Array(2 * gap));
          }
        }
        stream.pcm = concat(stream.pcm, pcm);
        if (stream === this.current && this.next) this.freshWhenOldGrew = this.next.pcm.length / 2;
      }
      if (this.next) this.trySwitch();
      this.flush();
    }

    // flush plays the current stream, keeping hold frames back so a switch
    // to a newer stream can crossfade from them.
    flush() {
      const stream = this.current;
      if (!stream || stream.failed) return;
      const hold = this.hold * 2;
      if (stream.pcm.length <= hold) return;
      const cut = stream.pcm.length - hold;
      this.output(stream.pcm.slice(0, cut));
      stream.start += cut / 2;
      stream.pcm = stream.pcm.slice(cut);
    }

    // trySwitch crossfades into the new stream at the stamp of the first
    // sound held back, once the new stream has decoded that moment (past its
    // codec's warm-up) and the crossfade after it.
    trySwitch() {
      const old = this.current, fresh = this.next;
      if (!fresh.started) return;
      const held = old.failed ? new Float32Array(0) : old.pcm;
      const freshEnd = fresh.start + fresh.pcm.length / 2;
      const fade = Math.min(this.fade, held.length / 2);
      const ready = Math.max(fresh.first + WARMUP, fresh.start);
      const stalled = old.failed || fresh.pcm.length / 2 - this.freshWhenOldGrew >= STALLED;
      let at = old.start;
      if (!(at >= ready && at + fade <= freshEnd)) {
        if (!stalled || ready + fade > freshEnd) return;
        // The old stream stopped before the new one reached the moment:
        // continue the new one from where it is ready.
        at = Math.min(Math.max(at, ready), freshEnd - fade);
      }
      const offset = at - fresh.start;
      if (this.onSwitch) this.onSwitch({ at, oldStart: old.start, freshStart: fresh.start, freshFirst: fresh.first, freshEnd, fade, stalled });
      if (fade > 0) this.output(crossfade(held, fresh.pcm, offset, fade));
      fresh.pcm = fresh.pcm.slice(2 * (offset + fade));
      fresh.start = at + fade;
      this.closeStream(old);
      this.current = fresh; this.next = null;
    }
  }

  // flacStreamInfo builds "fLaC" and a last STREAMINFO block for a FLAC
  // decoder's description: 960-sample blocks, 16 bits, unknown length.
  function flacStreamInfo(rate, channels) {
    const out = new Uint8Array(4 + 4 + 34);
    out.set([0x66, 0x4C, 0x61, 0x43], 0);        // "fLaC"
    out.set([0x80, 0x00, 0x00, 0x22], 4);        // last block, STREAMINFO, 34 bytes
    out.set([0x03, 0xC0, 0x03, 0xC0], 8);        // min and max block size 960
    // min and max frame size (6 bytes) stay 0: unknown.
    const bits = 16;
    out[18] = (rate >> 12) & 0xFF;
    out[19] = (rate >> 4) & 0xFF;
    out[20] = ((rate & 0x0F) << 4) | ((channels - 1) << 1) | ((bits - 1) >> 4);
    out[21] = ((bits - 1) & 0x0F) << 4;          // total samples (36 bits) stay 0
    // MD5 (16 bytes) stays 0: unknown.
    return out;
  }

  // aacSpecificConfig builds a two-byte AAC-LC AudioSpecificConfig.
  const AAC_RATES = [96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350];
  function aacSpecificConfig(rate, channels) {
    const index = AAC_RATES.indexOf(rate);
    const value = (2 << 11) | (index << 7) | (channels << 3);
    return new Uint8Array([value >> 8, value & 0xFF]);
  }

  // The AAC configurations the Work PC's tiers use.
  const AAC_PROBES = [[48000, 2], [32000, 2], [24000, 1]];

  // probeAudioCodecs asks WebCodecs which tier formats it decodes. It
  // returns { codecs: ['flac', 'aac'] (those supported), aacMode }, where
  // aacMode is 'raw' (ADTS headers stripped, AudioSpecificConfig as the
  // description) or 'adts' (ADTS frames as they are), whichever the browser
  // takes for all three AAC configurations. AAC counts only when all pass.
  async function probeAudioCodecs(AudioDecoderClass) {
    const result = { codecs: [], aacMode: '' };
    if (!AudioDecoderClass || typeof AudioDecoderClass.isConfigSupported !== 'function') return result;
    const supported = async config => {
      try { return !!(await AudioDecoderClass.isConfigSupported(config)).supported; } catch (error) { return false; }
    };
    if (await supported({ codec: 'flac', sampleRate: 48000, numberOfChannels: 2, description: flacStreamInfo(48000, 2) })) result.codecs.push('flac');
    for (const mode of ['raw', 'adts']) {
      let all = true;
      for (const [rate, channels] of AAC_PROBES) {
        const config = { codec: 'mp4a.40.2', sampleRate: rate, numberOfChannels: channels };
        if (mode === 'raw') config.description = aacSpecificConfig(rate, channels);
        if (!(await supported(config))) { all = false; break; }
      }
      if (all) { result.aacMode = mode; break; }
    }
    if (result.aacMode) result.codecs.push('aac');
    else result.codecs = []; // without every AAC tier, keep the fixed AAC stream
    return result;
  }

  const api = {
    OUTPUT_RATE, TAG_AAC, TAG_FLAC_CONFIG, TAG_FLAC, HOLD, FADE, WARMUP,
    parseAudioRecord, streamBefore, resampleToOutput, crossfade,
    AudioReceiver, flacStreamInfo, aacSpecificConfig, probeAudioCodecs
  };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.DeskFerryAudioTiers = api;
})(typeof window !== 'undefined' ? window : this);
