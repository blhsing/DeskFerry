'use strict';

// Adaptive audio for the screen viewer: the Work PC's tagged audio records
// (see "Adaptive audio" in docs/screen-live-protocol.md) become one
// continuous 48 kHz stereo stream. Each stream (one per quality tier) is
// decoded on its own; when the Work PC switches tiers it sends the old and
// the new stream side by side for a while, and the receiver lines the new
// stream up with what it played by their sound and crossfades, so the
// switch cannot be heard. A port of AudioReceiver in
// internal/screenview/live_audio_tiers.go; samples here are Float32 in
// [-1, 1], interleaved stereo.

(function (root) {
  const OUTPUT_RATE = 48000;
  const TAG_AAC = 1, TAG_FLAC_CONFIG = 3, TAG_FLAC = 4;
  const RECORD_HEADER = 11;
  // Tiers reach the viewer with different delays (their codecs' own plus the
  // frames encoders and decoders wait for), so a new stream can run up to
  // about 80 ms ahead of or behind the old one; see AudioReceiver in
  // internal/screenview/live_audio_tiers.go for the measurements.
  const HOLD = 4320;     // frames held back (90 ms), enough to crossfade into a stream that is behind
  const MATCH = 4800;    // 100 ms of played sound matched against a new stream
  const SLACK = 4800;    // the matched sound ends 100 ms before the newest, so a stream that is behind has it
  const NEED = 13440;    // 280 ms of a new stream decoded before switching
  const RETRY = 960;     // how much more of the new stream to wait for when it did not match yet
  const GIVE_UP = 24000; // stop waiting for a match after 500 ms of the new stream
  const MATCH_SCORE = 0.8;
  const FADE = 960;      // 20 ms raised-cosine crossfade
  const NO_MATCH = 'no-match', SILENT = 'silent'; // alignStreams results that are not a frame
  // Below this mean square (the reference's 100 in 16-bit units) the sound
  // is too quiet to line up.
  const QUIET = 100 / (32768 * 32768);

  // parseAudioRecord splits a tagged record: tag(1) stream(2) position(8) data.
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

  // alignStreams returns the frame of candidate where reference starts, by
  // normalised cross-correlation of their mono mixes over the match frames of
  // reference that end slack frames before its end; NO_MATCH when they do not
  // match, SILENT when the sound is too quiet to line up.
  function alignStreams(reference, candidate, match, slack) {
    match = match || MATCH;
    slack = slack === undefined ? SLACK : slack;
    const ref = monoMix(reference), cand = monoMix(candidate);
    const end = ref.length - slack;
    if (end <= 0 || cand.length < match) return NO_MATCH;
    const offset = Math.max(0, end - match);
    const window = ref.subarray(offset, end), n = window.length;
    let windowEnergy = 0;
    for (let i = 0; i < n; i++) windowEnergy += window[i] * window[i];
    if (windowEnergy < n * QUIET) return SILENT;
    // Running energy of the candidate under the window.
    let energy = 0;
    for (let i = 0; i < n; i++) energy += cand[i] * cand[i];
    let best = NO_MATCH, bestScore = MATCH_SCORE;
    for (let lag = 0; lag + n <= cand.length; lag++) {
      if (lag > 0) energy += cand[lag + n - 1] * cand[lag + n - 1] - cand[lag - 1] * cand[lag - 1];
      if (energy <= 0) continue;
      let dot = 0;
      for (let i = 0; i < n; i++) dot += window[i] * cand[lag + i];
      const score = dot / Math.sqrt(windowEnergy * energy);
      if (score > bestScore) { best = lag; bestScore = score; }
    }
    return best === NO_MATCH ? NO_MATCH : best - offset;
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
  // record and returns { decode(tag, data, position), close() }; the decoder
  // calls deliver(interleaved48kStereo) with decoded sound in order, possibly
  // later (WebCodecs decodes asynchronously), and deliver(null) when it
  // fails. output(interleaved48kStereo) plays sound.
  class AudioReceiver {
    constructor(openDecoder, output, options) {
      const settings = options || {};
      this.openDecoder = openDecoder;
      this.output = output;
      this.hold = settings.hold || HOLD;
      this.match = settings.match || MATCH;
      this.need = settings.need || NEED;
      this.slack = settings.slack === undefined ? SLACK : settings.slack;
      this.fade = settings.fade || FADE;
      this.nextTry = this.need;
      this.oldReceived = 0;
      this.onSwitch = settings.onSwitch || null;
      this.current = null;
      this.next = null;
      this.played = new Float32Array(0);
    }

    close() {
      for (const stream of [this.current, this.next]) if (stream) this.closeStream(stream);
      this.current = null; this.next = null;
      this.played = new Float32Array(0);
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
        stream = { id, decoder: null, pcm: new Float32Array(0), received: 0, closed: false, failed: false };
        try {
          stream.decoder = this.openDecoder(tag, data, pcm => this.deliver(stream, pcm));
        } catch (error) {
          stream.decoder = null;
        }
        if (!stream.decoder) stream.failed = true;
        if (!this.current) this.current = stream;
        else {
          if (this.next) this.closeStream(this.next);
          this.next = stream;
          this.nextTry = this.need;
        }
      }
      if (stream.failed || stream.closed) return false;
      try { stream.decoder.decode(tag, data, position); } catch (error) { this.deliver(stream, null); return false; }
      return true;
    }

    deliver(stream, pcm) {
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
        stream.pcm = concat(stream.pcm, pcm);
        stream.received += pcm.length / 2;
      }
      if (this.next && (this.current.failed || this.next.pcm.length / 2 >= this.nextTry)) this.switchStreams();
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
      this.play(stream.pcm.slice(0, cut));
      stream.pcm = stream.pcm.slice(cut);
    }

    play(samples) {
      if (!samples.length) return;
      const keep = (this.match + this.slack) * 2;
      const played = concat(this.played, samples);
      this.played = played.length > keep ? played.slice(played.length - keep) : played;
      this.output(samples);
    }

    switchStreams() {
      const old = this.current, fresh = this.next;
      const playedFrames = this.played.length / 2;
      const held = old.failed ? new Float32Array(0) : old.pcm;
      const start = alignStreams(concat(this.played, held), fresh.pcm, this.match, this.slack);
      const fade = Math.min(this.fade, held.length / 2);
      const freshFrames = fresh.pcm.length / 2;
      const matched = typeof start === 'number' && start + playedFrames >= 0 && start + playedFrames + fade <= freshFrames;
      let continueAt = matched ? start + playedFrames : 0;
      const oldFlowing = this.nextTry === this.need || old.received > this.oldReceived;
      if (!matched && start !== SILENT && !old.failed && freshFrames < GIVE_UP && oldFlowing) {
        // Not lined up yet (the new stream may still be warming up, or be
        // behind): keep playing the old stream and try again with more of
        // the new one.
        this.nextTry = freshFrames + RETRY;
        this.oldReceived = old.received;
        return;
      }
      if (!matched) {
        // No usable match (for example silence): cut at the end of the held
        // sound, which is inaudible in silence.
        continueAt = Math.max(0, Math.min(freshFrames - fade, playedFrames));
      }
      if (this.onSwitch) this.onSwitch({ played: playedFrames, held: held.length / 2, fresh: freshFrames, start, continueAt, fade });
      if (fade > 0) this.play(crossfade(held, fresh.pcm, continueAt, fade));
      fresh.pcm = fresh.pcm.slice(2 * (continueAt + fade));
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
    OUTPUT_RATE, TAG_AAC, TAG_FLAC_CONFIG, TAG_FLAC, HOLD, MATCH, SLACK, NEED, FADE, NO_MATCH, SILENT,
    parseAudioRecord, streamBefore, resampleToOutput, alignStreams, crossfade,
    AudioReceiver, flacStreamInfo, aacSpecificConfig, probeAudioCodecs
  };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.DeskFerryAudioTiers = api;
})(typeof window !== 'undefined' ? window : this);
