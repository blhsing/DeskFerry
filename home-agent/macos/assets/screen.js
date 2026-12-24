'use strict';
// DeskFerry live screen viewer.
//
// The page talks to the macOS Home agent over one local WebSocket,
// api/screen/ws (docs/screen-live-protocol.md, "macOS Home viewer socket").
// Every live update arrives on that socket; nothing is polled over HTTP.
// URLs are relative because the page is served under a random token path.
//
// The first half of this file is pure helpers (message parsing, key mapping,
// coordinate and wheel conversion); they are exported at the bottom for tests.

// ---------------------------------------------------------------- protocol

const MSG_FRAME_START = 0x01, MSG_RECT = 0x02, MSG_FRAME_END = 0x03;
// Audio: 0x04 carries the Work PC's sound (ADTS AAC) to the page; 0x05
// carries this Mac's microphone (16-bit little-endian mono PCM) to the agent;
// 0x06 carries one tagged audio record (adaptive audio, see audio_tiers.js).
const MSG_AUDIO = 0x04, MSG_MIC = 0x05, MSG_AUDIO_RECORD = 0x06;
const ENC_SOLID = 0, ENC_PNG = 1, ENC_JPEG = 2;
const MAX_CANVAS_SIDE = 16384;

// parseBinaryMessage decodes one binary socket message (big-endian) or
// returns null when it is malformed or of an unknown type.
function parseBinaryMessage(data) {
  const bytes = data instanceof Uint8Array ? data : new Uint8Array(data);
  if (bytes.length < 1) return null;
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  switch (bytes[0]) {
    case MSG_FRAME_START:
      if (bytes.length < 14) return null;
      return { kind: 'start', seq: view.getUint32(1), width: view.getUint32(5), height: view.getUint32(9), keyframe: bytes[13] !== 0 };
    case MSG_RECT:
      if (bytes.length < 10) return null;
      return { kind: 'rect', x: view.getUint16(1), y: view.getUint16(3), w: view.getUint16(5), h: view.getUint16(7), enc: bytes[9], data: bytes.subarray(10) };
    case MSG_FRAME_END:
      if (bytes.length < 6) return null;
      return { kind: 'end', seq: view.getUint32(1), flags: bytes[5], lossless: (bytes[5] & 1) !== 0 };
    case MSG_AUDIO:
      if (bytes.length < 2) return null;
      return { kind: 'audio', data: bytes.subarray(1) };
    case MSG_AUDIO_RECORD:
      if (bytes.length < 12) return null;
      return { kind: 'audio_record', data: bytes.subarray(1) };
    default:
      return null;
  }
}

// solidColor turns a solid rect's R,G,B,A bytes into a canvas fill style.
function solidColor(data) {
  if (!data || data.length < 3) return null;
  const alpha = data.length > 3 ? data[3] : 255;
  if (alpha === 255) return 'rgb(' + data[0] + ',' + data[1] + ',' + data[2] + ')';
  return 'rgba(' + data[0] + ',' + data[1] + ',' + data[2] + ',' + Math.round(alpha / 255 * 1000) / 1000 + ')';
}

// Encoding 3 is a JPEG at reduced resolution; drawImage stretches it to the rect.
function rectMimeType(enc) { return enc === ENC_PNG ? 'image/png' : (enc === ENC_JPEG || enc === 3) ? 'image/jpeg' : ''; }

// Encoding 4 is one access unit of an H.264 (Annex B) stream for its rect;
// the first byte holds flags (1 = a new stream starts).
const ENC_H264 = 4;

// annexBNalTypes lists the NAL unit types in an Annex B byte stream.
function annexBNalTypes(bytes) {
  const types = [];
  for (let i = 0; i + 3 < bytes.length; i++) {
    if (bytes[i] === 0 && bytes[i + 1] === 0 && (bytes[i + 2] === 1 || (bytes[i + 2] === 0 && bytes[i + 3] === 1))) {
      const start = bytes[i + 2] === 1 ? i + 3 : i + 4;
      if (start < bytes.length) types.push({ type: bytes[start] & 0x1f, offset: start });
      i = start;
    }
  }
  return types;
}

// avcCodecString builds the WebCodecs codec string from the stream's SPS.
function avcCodecString(bytes) {
  const sps = annexBNalTypes(bytes).find(nal => nal.type === 7);
  if (!sps || sps.offset + 3 >= bytes.length) return '';
  const hex = value => value.toString(16).padStart(2, '0').toUpperCase();
  return 'avc1.' + hex(bytes[sps.offset + 1]) + hex(bytes[sps.offset + 2]) + hex(bytes[sps.offset + 3]);
}

// parseMinFps accepts "0 (lossless)", "30" or "30 fps"; it returns null when invalid.
function parseMinFps(text) {
  const match = /^\s*(\d+)/.exec(String(text));
  if (!match) return null;
  const value = Number(match[1]);
  return value >= 0 && value <= 120 ? value : null;
}

// backoffDelay is the reconnect wait: 0.5 s doubling to a 10 s ceiling.
function backoffDelay(attempt) { return Math.min(10000, 500 * Math.pow(2, Math.max(0, Math.min(attempt, 16)))); }

const ERROR_TEXT = {
  human_active: 'Someone is using the Work PC, so your input was not sent.',
  screen_locked: 'The Work PC is locked.',
  control_not_allowed: 'Control is turned off on the Work PC.',
  control_not_enabled: 'Control is not active. Turn Control on again.'
};

// errorCode extracts the "<code>" of a "<code>: <message>" error.
function errorCode(raw) {
  const match = /^([a-z][a-z0-9_]*):/.exec(String(raw || ''));
  return match ? match[1] : '';
}

// friendlyError turns "<code>: <message>" into one plain sentence.
function friendlyError(raw) {
  const text = String(raw || '').trim();
  if (!text) return 'The request failed.';
  const code = errorCode(text);
  if (ERROR_TEXT[code]) return ERROR_TEXT[code];
  const message = code ? text.slice(code.length + 1).trim() : text;
  if (!message) return 'The request failed (' + code.replace(/_/g, ' ') + ').';
  return message.charAt(0).toUpperCase() + message.slice(1);
}

// ---------------------------------------------------------------- keyboard

// KEY_TABLE maps KeyboardEvent.code (a physical key, by US-layout position)
// to a Windows virtual-key code and its extended-key flag.
const KEY_TABLE = (() => {
  const table = Object.create(null);
  const add = (code, vk, ext) => { table[code] = { vk, ext: ext === true }; };
  for (let i = 0; i < 26; i++) add('Key' + String.fromCharCode(65 + i), 0x41 + i);
  for (let i = 0; i < 10; i++) { add('Digit' + i, 0x30 + i); add('Numpad' + i, 0x60 + i); }
  for (let i = 1; i <= 24; i++) add('F' + i, 0x6F + i);

  add('Backspace', 0x08); add('Tab', 0x09); add('Enter', 0x0D); add('Escape', 0x1B); add('Space', 0x20);

  // Navigation cluster: all extended keys.
  add('PageUp', 0x21, true); add('PageDown', 0x22, true); add('End', 0x23, true); add('Home', 0x24, true);
  add('ArrowLeft', 0x25, true); add('ArrowUp', 0x26, true); add('ArrowRight', 0x27, true); add('ArrowDown', 0x28, true);
  add('Insert', 0x2D, true); add('Delete', 0x2E, true);
  add('Help', 0x2D, true); // The Help key of Apple keyboards sits where Insert is.

  // Numeric keypad.
  add('NumpadMultiply', 0x6A); add('NumpadAdd', 0x6B); add('NumpadSubtract', 0x6D); add('NumpadDecimal', 0x6E);
  add('NumpadDivide', 0x6F, true); add('NumpadEnter', 0x0D, true);
  add('NumpadEqual', 0xBB); add('NumpadComma', 0xBC);
  add('NumLock', 0x90, true); // Also the Clear key of Apple keypads.

  // Punctuation (OEM keys) by US-layout position.
  add('Semicolon', 0xBA); add('Equal', 0xBB); add('Comma', 0xBC); add('Minus', 0xBD); add('Period', 0xBE);
  add('Slash', 0xBF); add('Backquote', 0xC0); add('BracketLeft', 0xDB); add('Backslash', 0xDC);
  add('BracketRight', 0xDD); add('Quote', 0xDE);
  add('IntlBackslash', 0xE2); add('IntlRo', 0xC1); add('IntlYen', 0xDC);

  // Modifiers.
  add('ShiftLeft', 0xA0); add('ShiftRight', 0xA1);
  add('ControlLeft', 0xA2); add('ControlRight', 0xA3, true);
  add('AltLeft', 0xA4); add('AltRight', 0xA5, true);
  add('MetaLeft', 0x5B, true); add('MetaRight', 0x5C, true);
  add('OSLeft', 0x5B, true); add('OSRight', 0x5C, true);

  // Locks and system keys.
  add('CapsLock', 0x14); add('ScrollLock', 0x91); add('Pause', 0x13);
  add('PrintScreen', 0x2C, true); add('ContextMenu', 0x5D, true);

  // Input-method keys.
  add('KanaMode', 0x15); add('Lang1', 0x15); add('Lang2', 0x19); add('Convert', 0x1C); add('NonConvert', 0x1D);

  // Browser and media keys.
  add('BrowserBack', 0xA6, true); add('BrowserForward', 0xA7, true); add('BrowserRefresh', 0xA8, true);
  add('BrowserStop', 0xA9, true); add('BrowserSearch', 0xAA, true); add('BrowserFavorites', 0xAB, true);
  add('BrowserHome', 0xAC, true);
  add('AudioVolumeMute', 0xAD, true); add('AudioVolumeDown', 0xAE, true); add('AudioVolumeUp', 0xAF, true);
  add('MediaTrackNext', 0xB0, true); add('MediaTrackPrevious', 0xB1, true); add('MediaStop', 0xB2, true);
  add('MediaPlayPause', 0xB3, true);
  return table;
})();

const VK_CONTROL = 0x11;
const MODIFIER_VKS = new Set([0x10, 0x11, 0x12, 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5, 0x5B, 0x5C]);
const CONTROL_VKS = new Set([0x11, 0xA2, 0xA3]);

function isMetaCode(code) { return code === 'MetaLeft' || code === 'MetaRight' || code === 'OSLeft' || code === 'OSRight'; }

// codeToKey returns { vk, ext } for a KeyboardEvent.code, or null when the
// key has no Windows equivalent. With metaAsCtrl, the Command (Meta) keys
// become Control instead of the Windows keys.
function codeToKey(code, metaAsCtrl) {
  if (metaAsCtrl && isMetaCode(code)) return { vk: VK_CONTROL, ext: false };
  const entry = KEY_TABLE[code];
  return entry ? { vk: entry.vk, ext: entry.ext } : null;
}

// keyEvent builds the protocol input event for a resolved key.
function keyEvent(entry, down) {
  if (entry.c !== undefined) return { t: 'char_key', c: entry.c, down };
  const event = { t: 'key', vk: entry.vk, down };
  if (entry.ext) event.ext = true;
  return event;
}

// isControlToggle recognizes Ctrl+Alt+Shift+C, the one combination that is
// never forwarded: it takes or releases control.
function isControlToggle(event) {
  return event.code === 'KeyC' && event.ctrlKey === true && event.altKey === true && event.shiftKey === true && !event.metaKey;
}

// ------------------------------------------------------------------- mouse

const BUTTON_NAMES = ['left', 'middle', 'right', 'x1', 'x2'];       // by MouseEvent.button
const BUTTON_BITS = [1, 4, 2, 8, 16];                                // matching MouseEvent.buttons bits

function buttonName(button) { return BUTTON_NAMES[button] || ''; }

// mapPoint converts a pointer position in CSS client pixels to framebuffer
// pixels. rect is the canvas's bounding client rect, which already reflects
// zoom, scrolling and the canvas's offset in the page.
function mapPoint(clientX, clientY, rect, fbWidth, fbHeight) {
  if (!rect || !(rect.width > 0) || !(rect.height > 0) || !(fbWidth > 0) || !(fbHeight > 0)) return null;
  const x = Math.floor((clientX - rect.left) * fbWidth / rect.width);
  const y = Math.floor((clientY - rect.top) * fbHeight / rect.height);
  return { x: Math.max(0, Math.min(fbWidth - 1, x)), y: Math.max(0, Math.min(fbHeight - 1, y)) };
}

const WHEEL_UNITS_PER_NOTCH = 120, WHEEL_PIXELS_PER_NOTCH = 100, WHEEL_LINES_PER_NOTCH = 3, WHEEL_MAX_UNITS = 120 * 40;

// wheelToNotchUnits converts one wheel delta to 1/120 notches, keeping the
// browser's sign (positive = down or right).
function wheelToNotchUnits(delta, deltaMode) {
  if (!Number.isFinite(delta) || delta === 0) return 0;
  const notches = deltaMode === 1 ? delta / WHEEL_LINES_PER_NOTCH : deltaMode === 2 ? delta : delta / WHEEL_PIXELS_PER_NOTCH;
  return Math.max(-WHEEL_MAX_UNITS, Math.min(WHEEL_MAX_UNITS, notches * WHEEL_UNITS_PER_NOTCH));
}

// wheelDelta converts a wheel event to protocol units. Positive dy scrolls
// up, so the browser's deltaY is negated; dx keeps its direction.
function wheelDelta(event) {
  return { dx: wheelToNotchUnits(event.deltaX, event.deltaMode), dy: -wheelToNotchUnits(event.deltaY, event.deltaMode) || 0 };
}

// drainWheel takes the whole units out of an accumulator and leaves the
// fraction for the next event, so slow trackpad scrolling is not lost.
function drainWheel(acc) {
  const dx = Math.trunc(acc.dx) || 0, dy = Math.trunc(acc.dy) || 0;
  acc.dx -= dx; acc.dy -= dy;
  return { dx, dy };
}

// -------------------------------------------------------------------- zoom

const ZOOM_MIN = .1, ZOOM_MAX = 16;
const ZOOM_STEPS = [.1, .25, .33, .5, .67, .75, .9, 1, 1.1, 1.25, 1.5, 1.75, 2, 2.5, 3, 4, 6, 8, 12, 16];

function clampZoom(value) { return Math.max(ZOOM_MIN, Math.min(ZOOM_MAX, value)); }
function formatZoom(value) { return value === 0 ? 'Auto Fit' : (Math.round(value * 1000) / 10).toString().replace(/\.0$/, '') + '%'; }

// parseZoomText returns 0 for Auto Fit, a scale for 10% through 1600%, or
// null when the text is neither.
function parseZoomText(text) {
  const value = String(text || '').trim();
  if (/^(auto( fit)?|fit)$/i.test(value)) return 0;
  if (!/^\d+(\.\d+)?\s*%?$/.test(value)) return null;
  const percent = Number(value.replace('%', '').trim());
  return Number.isFinite(percent) && percent >= 10 && percent <= 1600 ? percent / 100 : null;
}

function fitScale(viewWidth, viewHeight, width, height) {
  if (!(viewWidth > 0) || !(viewHeight > 0) || !(width > 0) || !(height > 0)) return 1;
  return Math.min(viewWidth / width, viewHeight / height);
}

function nextZoomStep(current, direction) {
  const next = direction > 0 ? ZOOM_STEPS.find(z => z > current * 1.01) : [...ZOOM_STEPS].reverse().find(z => z < current * .99);
  return next || clampZoom(current);
}

// ------------------------------------------------------------------- stats

function formatRate(kbps) {
  if (!Number.isFinite(kbps) || kbps < 0) return '— kbps';
  if (kbps >= 1000) return (kbps / 1000).toFixed(kbps >= 10000 ? 0 : 1) + ' Mbps';
  return Math.round(kbps) + ' kbps';
}

// ------------------------------------------------------------------- audio

const ADTS_RATES = [96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350];
const AAC_FRAME_SAMPLES = 1024;

// splitAdts splits ADTS AAC data into frames. Each frame has its header
// fields and payload (the raw AAC data after the header). Bytes before a
// sync word are skipped; an incomplete frame at the end is dropped.
function splitAdts(data) {
  const bytes = data instanceof Uint8Array ? data : new Uint8Array(data);
  const frames = [];
  let offset = 0;
  while (offset + 7 <= bytes.length) {
    if (bytes[offset] !== 0xFF || (bytes[offset + 1] & 0xF6) !== 0xF0) { offset++; continue; }
    const b2 = bytes[offset + 2], b3 = bytes[offset + 3];
    const headerLength = (bytes[offset + 1] & 1) ? 7 : 9;
    const frameLength = ((b3 & 3) << 11) | (bytes[offset + 4] << 3) | (bytes[offset + 5] >> 5);
    const rateIndex = (b2 >> 2) & 0x0F;
    if (frameLength <= headerLength || rateIndex >= ADTS_RATES.length) { offset++; continue; }
    if (offset + frameLength > bytes.length) break;
    frames.push({
      objectType: ((b2 >> 6) & 3) + 1,
      rateIndex,
      sampleRate: ADTS_RATES[rateIndex],
      channels: ((b2 & 1) << 2) | (b3 >> 6),
      blocks: (bytes[offset + 6] & 3) + 1,
      payload: bytes.subarray(offset + headerLength, offset + frameLength),
      frame: bytes.subarray(offset, offset + frameLength),
    });
    offset += frameLength;
  }
  return frames;
}

// adtsAudioSpecificConfig builds the two-byte AudioSpecificConfig that a
// WebCodecs AAC decoder takes as its description for raw (header-less) frames.
function adtsAudioSpecificConfig(frame) {
  const value = (frame.objectType << 11) | (frame.rateIndex << 7) | (frame.channels << 3);
  return new Uint8Array([value >> 8, value & 0xFF]);
}

// scheduleAudio places a decoded chunk on the playback timeline (seconds on
// the AudioContext clock). After an underrun it starts again a little ahead
// of now; a chunk that would end more than maxAhead after now is dropped, so
// latency never grows beyond it.
function scheduleAudio(now, playhead, duration, lead, maxAhead) {
  lead = lead === undefined ? 0.06 : lead;
  maxAhead = maxAhead === undefined ? 0.25 : maxAhead;
  const start = playhead > now + 0.005 ? playhead : now + lead;
  if (start + duration - now > maxAhead) return { drop: true, start, playhead };
  return { drop: false, start, playhead: start + duration };
}

// floatToInt16 converts one sample in [-1, 1] to 16-bit PCM.
function floatToInt16(value) {
  const sample = Math.max(-1, Math.min(1, Number(value) || 0));
  return sample < 0 ? Math.round(sample * 0x8000) : Math.round(sample * 0x7FFF);
}

// micMessage frames 16-bit samples as a microphone message (little-endian).
function micMessage(samples) {
  const bytes = new Uint8Array(1 + samples.length * 2);
  const view = new DataView(bytes.buffer);
  bytes[0] = MSG_MIC;
  for (let i = 0; i < samples.length; i++) view.setInt16(1 + i * 2, samples[i], true);
  return bytes;
}

// createMicEncoder turns microphone samples at inRate into microphone
// messages of chunkSamples 16-bit mono samples at outRate (320 = 20 ms at
// 16 kHz). Each output sample averages the input samples it covers, which
// also filters out what the lower rate cannot carry.
function createMicEncoder(inRate, outRate, chunkSamples) {
  outRate = outRate || 16000;
  chunkSamples = chunkSamples || Math.round(outRate / 50);
  const ratio = inRate > 0 ? inRate / outRate : 1;
  const chunk = new Int16Array(chunkSamples);
  let fill = 0, sum = 0, count = 0, phase = 0, last = 0;
  return {
    push(input) {
      const messages = [];
      for (let i = 0; i < input.length; i++) {
        sum += input[i]; count++; phase += 1;
        while (phase >= ratio) {
          phase -= ratio;
          if (count) { last = sum / count; sum = 0; count = 0; }
          chunk[fill++] = floatToInt16(last);
          if (fill === chunkSamples) { messages.push(micMessage(chunk)); fill = 0; }
        }
      }
      return messages;
    }
  };
}

// MIC_WORKLET collects microphone samples on the audio thread and posts them
// to the page in blocks of about 20 ms.
const MIC_WORKLET = `
class DeskFerryMic extends AudioWorkletProcessor {
  constructor() { super(); this.block = new Float32Array(1024); this.fill = 0; }
  process(inputs) {
    const input = inputs[0] && inputs[0][0];
    if (input) {
      for (let i = 0; i < input.length; i++) {
        this.block[this.fill++] = input[i];
        if (this.fill === this.block.length) { this.port.postMessage(this.block.slice(0)); this.fill = 0; }
      }
    }
    return true;
  }
}
registerProcessor('deskferry-mic', DeskFerryMic);
`;

// =================================================================== viewer

function initViewer() {
  const $ = id => document.getElementById(id);
  const view = $('view'), viewport = $('viewport'), screenBox = $('screen'), canvas = $('canvas');
  const cursorImg = $('cursor'), zoomInput = $('zoom'), toasts = $('toasts'), kbdMenu = $('kbdMenu');
  const ctx = canvas.getContext('2d', { alpha: false });

  const isMac = /Mac|iPhone|iPad/i.test(navigator.platform || navigator.userAgent || '');
  const TOGGLE_KEYS = isMac ? '⌃⌥⇧C' : 'Ctrl+Alt+Shift+C';
  const META_SETTING = 'deskferry.screen.metaAsCtrl';
  const SHAPE_PREFIX = 'data:image/png;base64,';

  // Socket and session.
  let ws = null, socketUp = false, everConnected = false, generation = 0, attempt = 0;
  let state = null, stateAt = 0, startPending = false, startTimer = 0, wantLive = true;
  const control = { want: false, confirmed: false };

  // Frames.
  let frame = null, chain = Promise.resolve(), hasFrame = false, lastLossless = false, refreshAt = 0;
  let framesShown = 0, bytesIn = 0, localFps = 0, localKbps = 0;

  // View.
  let zoom = 0, shownScale = 1, gestureBase = 1, drag = null, keyboardLocked = false;
  // monitors shows the Work PC's monitors in windows of their own (monitors.js).
  let monitors = null;

  // Input.
  const held = new Map();          // KeyboardEvent.code -> resolved key that is down on the Work PC
  const buttonsDown = new Set();   // button names that are down on the Work PC
  const wheelAcc = { dx: 0, dy: 0 };
  let pendingMove = null, wheelPoint = null, flushQueued = false, lastLocalMove = 0;
  let metaAsCtrl = true;
  try { metaAsCtrl = localStorage.getItem(META_SETTING) !== '0'; } catch (error) { /* storage is unavailable */ }

  // Remote cursor.
  const cursor = { x: 0, y: 0, hotX: 0, hotY: 0, visible: false, shapeId: null, shapes: new Map() };

  // ------------------------------------------------------------- notices

  const toastTimers = new WeakMap();
  function dismissToast(toast) {
    clearTimeout(toastTimers.get(toast));
    toast.classList.add('leaving');
    setTimeout(() => toast.remove(), 220);
  }
  // notice shows a transient message over the top of the viewport.
  function notice(text, kind) {
    const message = String(text || '').trim();
    if (!message) return;
    let toast = [...toasts.children].find(item => item.dataset.text === message && !item.classList.contains('leaving'));
    if (!toast) {
      toast = document.createElement('div');
      toast.className = 'toast ' + (kind || 'info');
      toast.dataset.text = message;
      toast.textContent = message;
      toasts.appendChild(toast);
      while (toasts.children.length > 3) toasts.firstElementChild.remove();
    }
    // Confirmations leave quickly; warnings and errors stay a little longer.
    clearTimeout(toastTimers.get(toast));
    toastTimers.set(toast, setTimeout(() => dismissToast(toast), kind === 'danger' || kind === 'warning' ? 5000 : 3000));
  }

  // -------------------------------------------------------------- socket

  function send(message) {
    if (!ws || ws.readyState !== 1) return false;
    ws.send(JSON.stringify(message));
    return true;
  }

  function connect() {
    const url = new URL('api/screen/ws', location.href);
    url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
    let socket;
    try { socket = new WebSocket(url.href); } catch (error) { scheduleReconnect(); return; }
    socket.binaryType = 'arraybuffer';
    ws = socket;
    socket.onopen = () => {
      if (ws !== socket) return;
      socketUp = true; everConnected = true; attempt = 0;
      generation++; frame = null; state = null;
      send({ type: 'sound', enable: soundOn() });
      send({ type: 'clipboard_sync', enable: clipSync });
      // The audio formats this browser decodes decide whether the Work PC
      // sends adaptive audio, so they go before the session starts.
      audioCodecsReady.then(codecs => {
        if (ws !== socket) return;
        send({ type: 'audio_codecs', codecs });
        if (wantLive) startLive();
        render();
      });
      render();
    };
    socket.onmessage = event => {
      if (ws !== socket) return;
      if (typeof event.data === 'string') onText(event.data); else onBinary(event.data);
    };
    socket.onclose = () => {
      if (ws !== socket) return;
      ws = null; socketUp = false;
      generation++; frame = null;
      clearStartPending();
      clearInput();
      stopMic(false, '');
      closeAudioDecoder();
      showClipStatus('', '');
      scheduleReconnect();
      render();
    };
    socket.onerror = () => { /* a close event follows */ };
  }

  // Reconnect with bounded exponential backoff (0.5 s doubling to 10 s).
  function scheduleReconnect() { setTimeout(connect, backoffDelay(attempt++)); }

  // Min fps: the frame rate below which the Work PC compresses changing areas;
  // 0 asks for lossless only. Remembered in this browser.
  const MIN_FPS_SETTING = 'deskferry.minFps';
  let minFps = 30;
  try {
    const saved = parseMinFps(localStorage.getItem(MIN_FPS_SETTING) || '');
    if (saved !== null) minFps = saved;
  } catch (error) { /* storage is unavailable */ }
  const minFpsInput = document.getElementById('minFps');
  function formatMinFps(value) { return value === 0 ? '0 (lossless)' : String(value); }
  if (minFpsInput) {
    minFpsInput.value = formatMinFps(minFps);
    minFpsInput.addEventListener('focus', () => minFpsInput.select());
    minFpsInput.addEventListener('keydown', event => { if (event.key === 'Enter') minFpsInput.blur(); });
    minFpsInput.addEventListener('change', () => {
      const value = parseMinFps(minFpsInput.value);
      if (value === null) {
        minFpsInput.value = formatMinFps(minFps);
        return;
      }
      minFps = value;
      minFpsInput.value = formatMinFps(minFps);
      try { localStorage.setItem(MIN_FPS_SETTING, String(minFps)); } catch (error) { /* storage is unavailable */ }
      send({ type: 'min_fps', value: minFps });
    });
  }

  function startLive() {
    wantLive = true;
    if (!send({ type: 'start', min_fps: minFps, video: typeof VideoDecoder === 'function' && typeof EncodedVideoChunk === 'function' })) return;
    startPending = true;
    clearTimeout(startTimer);
    startTimer = setTimeout(() => { startPending = false; render(); }, 6000);
  }
  function clearStartPending() { startPending = false; clearTimeout(startTimer); }

  function stopLive() {
    wantLive = false;
    clearStartPending();
    setControl(false);
    send({ type: 'stop' });
    render();
  }

  // ------------------------------------------------------------ toggles

  // Toggles are remembered per destination in this browser: sound, clipboard
  // sync, control, the privacy screen and the microphone. Only your own clicks
  // change them; the Work PC ending control or the privacy screen leaves the
  // choice as it was. Full screen is not put back: browsers allow it only
  // from a click or key press.
  const TOGGLES_PREFIX = 'deskferry.screen.toggles.';
  let togglesFor = null, restoredSession = false;

  function togglesKey() { return TOGGLES_PREFIX + String((state && state.destination) || ''); }

  function loadToggles() {
    try { return JSON.parse(localStorage.getItem(togglesKey()) || '{}') || {}; } catch (error) { return {}; }
  }

  function saveToggle(name, on) {
    if (!state || !state.destination) return;
    const toggles = loadToggles();
    toggles[name] = on;
    try { localStorage.setItem(togglesKey(), JSON.stringify(toggles)); } catch (error) { /* storage is unavailable */ }
  }

  // restoreToggles puts back this destination's sound and clipboard sync
  // when the destination becomes known, and control, the privacy screen and
  // the microphone when each session goes live.
  // Screenshots go to the clipboard or to PNG files, as chosen with the
  // arrow beside the camera, per destination.
  function screenshotToClipboard() { return loadToggles().screenshot_to_clipboard === true; }

  function showScreenshotChoice() {
    const toClipboard = screenshotToClipboard();
    $('saveLabel').textContent = toClipboard ? 'Copy' : 'Save PNG';
    $('save').title = toClipboard ? 'Copy the current screen to the clipboard as an image' : 'Save the current screen as a PNG image';
    $('save').setAttribute('aria-label', toClipboard ? 'Copy screenshot' : 'Save screenshot as PNG');
    $('shotToClip').setAttribute('aria-checked', toClipboard ? 'true' : 'false');
    $('shotToPng').setAttribute('aria-checked', toClipboard ? 'false' : 'true');
  }

  // Gather windows: the Work PC moves the windows on its other monitors to
  // the one being viewed; with several in one picture you choose which.
  function gatherBlockReason() {
    if (phaseNow() !== 'live') return 'Start the live view to gather windows.';
    if (((state && state.displays) || []).length < 2) return 'The Work PC has one monitor.';
    if (state.control_allowed !== true) return 'Control is turned off on the Work PC.';
    if (state.gather_windows !== true) return 'This Work PC cannot move windows between its monitors. Update DeskFerry on it.';
    if (!isControlling()) return 'Take control to gather windows.';
    return '';
  }

  function displayName(id) {
    const found = ((state && state.displays) || []).find(d => String(d.id).toLowerCase() === String(id).toLowerCase());
    return found ? String(found.label || found.name || id) : String(id);
  }

  function gatherWindows(id) {
    const reason = gatherBlockReason();
    if (reason) { notice(reason, 'warning'); return; }
    const viewed = id || state.display || 'all';
    if (viewed !== 'all') {
      if (!send({ type: 'gather_windows', display: String(viewed) })) notice('Not connected to DeskFerry Home.', 'warning');
      return;
    }
    const rows = $('gatherRows');
    rows.replaceChildren();
    for (const display of state.displays) {
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'pick';
      button.textContent = displayName(display.id) + ' ' + display.width + '×' + display.height;
      button.addEventListener('click', () => { $('gatherDialog').close(); gatherWindows(String(display.id)); });
      rows.appendChild(button);
    }
    try { window.focus(); } catch (error) { /* not allowed */ }
    if (!$('gatherDialog').open) $('gatherDialog').showModal();
  }

  function onWindowsGathered(message) {
    const name = displayName(message.display), moved = Number(message.moved) || 0, failed = Number(message.failed) || 0;
    const count = n => n === 1 ? '1 window' : n + ' windows';
    if (!moved && !failed) notice('Every window is already on ' + name + '.', 'info');
    else if (!failed) notice('Moved ' + count(moved) + ' to ' + name + '.', 'success');
    else notice((moved ? 'Moved ' + count(moved) + ' to ' + name + '; ' : '') + count(failed) + ' did not move.', 'warning');
  }

  // Match resolution: while you control the Work PC in full screen, its
  // monitors use the resolutions of the screens showing them. The Work PC
  // gives its own back when control ends, so taking control asks again. One
  // request is out at a time; a change made meanwhile is sent after it.
  const match = { wanted: [], applied: '', busy: false, asked: '' };

  function setMatch(targets) { match.wanted = targets || []; syncMatch(); }

  function syncMatch() {
    if (phaseNow() !== 'live' || !isControlling() || !state || state.control_active !== true) { match.applied = ''; match.busy = false; return; }
    const key = match.wanted.length ? JSON.stringify(match.wanted) : '';
    if (match.busy || key === match.applied) return;
    if (state.match_displays !== true) {
      match.applied = key;
      if (key) notice('The Work PC\'s resolution cannot be matched. Update DeskFerry on it.', 'warning');
      return;
    }
    if (send({ type: 'match_displays', targets: match.wanted })) { match.busy = true; match.asked = key; }
  }

  function onDisplaysMatched(message) {
    const asked = match.asked ? JSON.parse(match.asked) : [];
    match.busy = false;
    match.applied = match.asked;
    const problems = [];
    (message.displays || []).forEach((result, index) => {
      if (!asked[index] || result.match === 'exact') return;
      const name = displayName(result.display), wanted = asked[index].width + '×' + asked[index].height, now = result.width + '×' + result.height;
      if (result.match === 'same_shape') problems.push(name + ' does not offer ' + wanted + ' and uses ' + now + '.');
      else if (result.match === 'none') problems.push(name + ' offers no resolution like ' + wanted + ' and stays at ' + now + '.');
      else problems.push(name + ' could not change to ' + wanted + ': ' + (result.error || 'refused') + '.');
    });
    if (problems.length) notice(problems.join(' '), 'warning');
    syncMatch();
  }

  function copyScreenshot() {
    if (!hasFrame) { notice('There is no screen image to copy yet.', 'warning'); return; }
    if (!send({ type: 'copy_screenshot' })) notice('Not connected to DeskFerry Home.', 'warning');
  }

  function restoreToggles(previous) {
    if (!state || !state.destination) return;
    const toggles = loadToggles();
    if (togglesFor !== state.destination) {
      togglesFor = state.destination;
      showScreenshotChoice();
      if (typeof toggles.sound === 'boolean' && toggles.sound !== soundWant && soundSupported) applySound(toggles.sound);
      if (typeof toggles.clipboard_sync === 'boolean' && toggles.clipboard_sync !== clipSync) {
        clipSync = toggles.clipboard_sync;
        send({ type: 'clipboard_sync', enable: clipSync });
      }
    }
    const phase = state.phase;
    if (phase !== 'live') { restoredSession = false; return; }
    if (!previous || previous.phase !== 'live') restoredSession = false;
    if (restoredSession) {
      // The microphone needs control, which the Work PC confirms later.
      if (toggles.microphone === true && !mic.want && state.control_active === true && isControlling() && !micBlockReason()) startMic();
      return;
    }
    restoredSession = true;
    if (state.control_allowed !== true) {
      if (toggles.control === true || toggles.privacy === true || toggles.microphone === true) {
        notice('Remote control is turned off on the Work PC, so your saved control, privacy screen and microphone choices wait until it is allowed.', 'info');
      }
      return;
    }
    if (toggles.control === true && !control.want) setControl(true);
    if (toggles.privacy === true && state.privacy_available === true && state.privacy !== true) send({ type: 'privacy', enable: true });
  }

  function phaseNow() {
    if (!socketUp) return 'offline';
    const phase = (state && state.phase) || 'idle';
    return startPending && (phase === 'idle' || phase === 'stopped' || phase === 'error') ? 'connecting' : phase;
  }
  function liveNow() { const phase = phaseNow(); return phase === 'live' || phase === 'legacy'; }

  function onText(text) {
    let message;
    try { message = JSON.parse(text); } catch (error) { return; }
    if (!message || typeof message !== 'object') return;
    switch (message.type) {
      case 'state': onState(message); break;
      case 'cursor': onCursor(message); break;
      case 'clipboard_progress': showClipStatus(String(message.text || ''), ''); break;
      case 'clipboard_copied': onClipboardCopied(message); break;
      case 'windows_gathered': onWindowsGathered(message); break;
      case 'displays_matched': onDisplaysMatched(message); break;
      case 'screenshot_copied': notice('Screenshot copied to the clipboard.', 'success'); break;
      case 'error': onError(message); break;
    }
  }

  function onState(next) {
    const previous = state;
    state = next; stateAt = performance.now();
    const phase = next.phase;
    if (phase === 'connecting' || phase === 'live' || phase === 'legacy' || phase === 'error') clearStartPending();
    // A new session numbers its audio streams from the start again.
    if (phase !== 'live') closeTierReceiver();
    syncSoundQuality();
    syncDisplays();

    if (control.want) {
      if (phase === 'legacy') {
        dropControl('Read-only: the Work PC runs an older DeskFerry.');
      } else if (phase === 'live' && next.control_allowed !== true) {
        dropControl('Control is turned off on the Work PC.');
      } else if (phase === 'live') {
        if (next.control_active) control.confirmed = true;
        else if (control.confirmed && previous && previous.phase === 'live') dropControl('Control was ended by the Work PC.');
        else if (!previous || previous.phase !== 'live') { control.confirmed = false; send({ type: 'control', enable: true }); }
      } else {
        // The session is reconnecting or stopped: nothing is held any more.
        control.confirmed = false;
        clearInput();
      }
    }
    // The microphone lives only as long as control: the Work PC ends it with
    // control, and with the session.
    if (mic.want) {
      if (!isControlling()) stopMic(true, '');
      else if (next.mic_active === true) mic.confirmed = true;
      else if (mic.confirmed) stopMic(false, 'The Work PC ended your microphone.');
    }
    restoreToggles(previous);
    syncMatch();
    render();
  }

  function onError(message) {
    const raw = String(message.error || '');
    if (message.for === 'gather_windows') {
      notice('Could not gather the windows: ' + friendlyError(raw), 'danger');
      return;
    }
    if (message.for === 'match_displays') {
      // Not asked again until something changes.
      match.busy = false; match.applied = match.asked;
      notice('Could not match the Work PC\'s resolution: ' + friendlyError(raw), 'danger');
      syncMatch();
      return;
    }
    if (message.for === 'copy_screenshot') {
      notice('Could not copy the screenshot: ' + friendlyError(raw), 'danger');
      return;
    }
    if (message.for === 'privacy') {
      saveToggle('privacy', !!(state && state.privacy === true));
      notice('Could not change the privacy screen: ' + friendlyError(raw), 'danger');
      render();
      return;
    }
    if (message.for === 'mic' || message.for === 'sound' || message.for === 'audio_quality') {
      // Audio errors leave control and the clipboard alone.
      if (message.for === 'mic') stopMic(false, '');
      notice(friendlyError(raw), 'danger');
      render();
      return;
    }
    if (message.for === 'clipboard' || message.for === 'clipboard_sync' || message.for === 'clipboard_unavailable') {
      // Clipboard sync runs beside the screen session: its errors leave
      // control alone.
      onClipboardError(message);
      render();
      return;
    }
    const code = errorCode(raw);
    const inputOnly = code === 'human_active' || code === 'screen_locked';
    if (control.want && (code === 'control_not_allowed' || code === 'control_not_enabled' || (!control.confirmed && !inputOnly))) {
      control.want = false; control.confirmed = false;
      stopMic(true, '');
      clearInput();
    }
    notice(friendlyError(raw), 'danger');
    render();
  }

  // -------------------------------------------------------------- frames

  function onBinary(data) {
    const message = parseBinaryMessage(data);
    if (!message) return;
    bytesIn += data.byteLength;
    if (message.kind === 'audio') {
      onAudio(message.data);
    } else if (message.kind === 'audio_record') {
      onAudioRecord(message.data);
    } else if (message.kind === 'start') {
      frame = { seq: message.seq, width: message.width, height: message.height, keyframe: message.keyframe, rects: [] };
    } else if (message.kind === 'rect') {
      if (frame) frame.rects.push(prepareRect(message));
    } else {
      const done = frame && frame.seq === message.seq ? frame : null;
      const socketGeneration = generation;
      frame = null;
      // Frames are presented strictly in arrival order, one after another.
      chain = chain.then(() => present(done, message, socketGeneration)).catch(error => console.error('screen frame', error));
    }
  }

  // prepareRect starts decoding an image rect immediately; the decoded
  // bitmap is applied later, in order, when its frame is presented.
  function prepareRect(message) {
    const rect = { x: message.x, y: message.y, w: message.w, h: message.h, enc: message.enc, color: null, image: null };
    if (message.enc === ENC_H264) {
      rect.video = new Uint8Array(message.data);
    } else if (message.enc === ENC_SOLID) {
      rect.color = solidColor(message.data);
    } else {
      const type = rectMimeType(message.enc);
      if (type && typeof createImageBitmap === 'function') {
        rect.image = createImageBitmap(new Blob([message.data], { type })).catch(() => null);
      }
    }
    return rect;
  }

  // present draws every rect of one frame in a single task, so the frame
  // appears at once, and only then acknowledges it.
  async function present(done, end, socketGeneration) {
    let failed = 0;
    if (done) {
      const images = await Promise.all(done.rects.map(rect => rect.image));
      const usable = done.width > 0 && done.height > 0 && done.width <= MAX_CANVAS_SIDE && done.height <= MAX_CANVAS_SIDE;
      if (socketGeneration === generation && usable) {
        const resized = !hasFrame || canvas.width !== done.width || canvas.height !== done.height;
        if (resized) {
          canvas.width = done.width; canvas.height = done.height;   // also clears to black
          ctx.imageSmoothingEnabled = false;
        } else if (done.keyframe) {
          ctx.fillStyle = '#000';
          ctx.fillRect(0, 0, canvas.width, canvas.height);
        }
        done.rects.forEach((rect, index) => {
          const image = images[index];
          if (rect.enc === ENC_H264) {
            if (!feedVideo(rect)) failed++;
          } else if (rect.enc === ENC_SOLID && rect.color) {
            ctx.fillStyle = rect.color;
            ctx.fillRect(rect.x, rect.y, rect.w, rect.h);
          } else if (image) {
            ctx.drawImage(image, rect.x, rect.y, rect.w || image.width, rect.h || image.height);
          } else {
            failed++;
          }
        });
        lastLossless = end.lossless;
        framesShown++;
        if (!hasFrame || resized) { hasFrame = true; screenBox.hidden = false; applyZoom(); render(); }
        if (monitors) monitors.notify();
      }
      for (const image of images) if (image && image.close) image.close();
    }
    if (socketGeneration !== generation) return;
    send({ type: 'ack', seq: end.seq });
    if (failed) requestRefresh();
  }

  // Video: one WebCodecs decoder per stream; decoded pictures are drawn into
  // the rect of the access unit they came from.
  let videoDecoder = null;
  let videoRect = null;
  let videoTimestamp = 0;

  function closeVideo() {
    if (videoDecoder) {
      try { videoDecoder.close(); } catch (error) { /* already closed */ }
    }
    videoDecoder = null;
  }

  // feedVideo queues one access unit; it reports false when the picture
  // cannot be shown (no decoder support, or the stream start was missed).
  function feedVideo(rect) {
    if (typeof VideoDecoder !== 'function' || !rect.video || rect.video.length < 2) return false;
    const start = (rect.video[0] & 1) !== 0;
    const payload = rect.video.subarray(1);
    if (start) closeVideo();
    if (!videoDecoder) {
      if (!start) return true; // wait for the next stream; refinement fills the area
      const decoder = new VideoDecoder({
        output: picture => {
          if (videoRect && decoder === videoDecoder) {
            ctx.drawImage(picture, 0, 0, videoRect.w, videoRect.h, videoRect.x, videoRect.y, videoRect.w, videoRect.h);
            if (monitors) monitors.notify();
          }
          picture.close();
        },
        error: () => { if (decoder === videoDecoder) videoDecoder = null; requestRefresh(); },
      });
      try {
        decoder.configure({ codec: avcCodecString(payload) || 'avc1.42E01F', optimizeForLatency: true });
      } catch (error) {
        return false;
      }
      videoDecoder = decoder;
    }
    videoRect = { x: rect.x, y: rect.y, w: rect.w, h: rect.h };
    const key = annexBNalTypes(payload).some(nal => nal.type === 5);
    try {
      videoDecoder.decode(new EncodedVideoChunk({ type: key ? 'key' : 'delta', timestamp: (videoTimestamp += 33333), data: payload }));
    } catch (error) {
      closeVideo();
      return false;
    }
    return true;
  }

  // requestRefresh asks for a full redraw, at most once every two seconds.
  function requestRefresh() {
    const now = performance.now();
    if (now - refreshAt < 2000) return false;
    refreshAt = now;
    return send({ type: 'refresh' });
  }

  // --------------------------------------------------------------- audio

  // Sound: the Work PC's ADTS AAC frames are decoded with WebCodecs and
  // scheduled on an AudioContext a little ahead of now (see scheduleAudio).
  const SOUND_SETTING = 'deskferry.screen.sound';
  const AudioContextClass = typeof window !== 'undefined' ? (window.AudioContext || window.webkitAudioContext) : undefined;
  const soundSupported = typeof AudioDecoder === 'function' && typeof EncodedAudioChunk === 'function' && typeof AudioContextClass === 'function';
  let soundWant = true;
  try { soundWant = localStorage.getItem(SOUND_SETTING) !== '0'; } catch (error) { /* storage is unavailable */ }
  let audioCtx = null, audioDecoder = null, audioConfig = '', audioTimestamp = 0, playhead = 0, soundHintShown = false;

  function soundOn() { return soundWant && soundSupported; }

  // ensureAudioContext creates the shared AudioContext. Browsers start it
  // suspended until the user interacts with the page.
  function ensureAudioContext() {
    if (!audioCtx && typeof AudioContextClass === 'function') {
      try { audioCtx = new AudioContextClass({ latencyHint: 'interactive' }); } catch (error) { audioCtx = null; }
    }
    return audioCtx;
  }
  function resumeAudio() {
    if (audioCtx && audioCtx.state === 'suspended' && (soundOn() || mic.want)) audioCtx.resume().catch(() => { /* needs a user gesture */ });
  }
  document.addEventListener('pointerdown', resumeAudio, true);
  document.addEventListener('keydown', resumeAudio, true);

  function closeAudioDecoder() {
    if (audioDecoder) {
      try { audioDecoder.close(); } catch (error) { /* already closed */ }
    }
    audioDecoder = null; audioConfig = ''; playhead = 0;
    closeTierReceiver();
  }

  // Adaptive audio: when this browser decodes the Work PC's FLAC and every
  // AAC tier, the Work PC picks the sound's quality from the connection and
  // sends tagged records (0x06). DeskFerryAudioTiers.AudioReceiver decodes
  // each stream, crossfades tier switches at the same moment by the
  // records' stamps (passed through WebCodecs as timestamps), and hands
  // 48 kHz stereo to playPcm, which schedules it like the fixed AAC stream.
  const Tiers = typeof window !== 'undefined' ? window.DeskFerryAudioTiers : undefined;
  const NO_CODECS = { codecs: [], aacMode: '' };
  const audioProbe = soundSupported && Tiers ? Tiers.probeAudioCodecs(AudioDecoder).catch(() => NO_CODECS) : Promise.resolve(NO_CODECS);
  let aacMode = '', tierReceiver = null;
  audioProbe.then(result => { aacMode = result.aacMode; });
  // A slow probe must not hold the screen up: after 2 s the fixed AAC
  // stream is used for this session.
  const audioCodecsReady = Promise.race([audioProbe, new Promise(resolve => setTimeout(() => resolve(NO_CODECS), 2000))])
    .then(result => result.codecs.slice());

  function closeTierReceiver() {
    if (tierReceiver) tierReceiver.close();
    tierReceiver = null;
  }

  // flacConfig reads the rate and channels from a "fLaC" + STREAMINFO record.
  function flacConfig(data) {
    if (data.length < 22 || data[0] !== 0x66 || data[1] !== 0x4C || data[2] !== 0x61 || data[3] !== 0x43) return null;
    const rate = (data[18] << 12) | (data[19] << 4) | (data[20] >> 4);
    return { codec: 'flac', sampleRate: rate || 48000, numberOfChannels: ((data[20] >> 1) & 7) + 1, description: data.slice() };
  }

  // audioToOutput copies decoded audio (first two channels) and converts it
  // to interleaved 48 kHz stereo.
  function audioToOutput(audio) {
    const frames = audio.numberOfFrames, channels = Math.min(2, audio.numberOfChannels);
    const planes = [];
    for (let channel = 0; channel < channels; channel++) {
      const plane = new Float32Array(frames);
      audio.copyTo(plane, { planeIndex: channel, format: 'f32-planar' });
      planes.push(plane);
    }
    return Tiers.resampleToOutput(planes, audio.sampleRate);
  }

  // openTierDecoder opens one stream's WebCodecs decoder from its first
  // record: a FLAC config, or ADTS AAC (configured from the frame headers;
  // headers stripped with an AudioSpecificConfig, or kept, as the probe
  // found the browser wants). A FLAC stream joined without its config
  // cannot be decoded; it waits for the next stream.
  function openTierDecoder(tag, data, deliver) {
    let decoder = null, configured = '';
    const make = () => new AudioDecoder({
      output: audio => {
        let pcm = null;
        // The timestamp is the record's stamp in microseconds: back to the
        // Work PC's 48 kHz frame.
        const stamp = Math.round(audio.timestamp * 48000 / 1e6);
        try { pcm = audioToOutput(audio); } catch (error) { pcm = new Float32Array(0); } finally { audio.close(); }
        deliver(pcm, stamp);
      },
      error: () => deliver(null),
    });
    if (tag === Tiers.TAG_FLAC_CONFIG) {
      const config = flacConfig(data);
      if (!config) return null;
      decoder = make();
      decoder.configure(config);
      configured = 'flac';
    } else if (tag !== Tiers.TAG_AAC || !aacMode) {
      return null;
    }
    return {
      decode(recordTag, recordData, stamp) {
        const timestamp = Math.round(stamp * 1e6 / 48000);
        if (recordTag === Tiers.TAG_FLAC) {
          // A decoder that falls behind drops sound rather than delaying it.
          if (configured !== 'flac' || decoder.decodeQueueSize > 8) return;
          decoder.decode(new EncodedAudioChunk({ type: 'key', timestamp, data: recordData }));
          return;
        }
        if (recordTag !== Tiers.TAG_AAC) return;
        // Each ADTS frame decodes to 1024 samples at its rate: count them in
        // 48 kHz frames before converting, so rounding never adds up.
        let frames48 = 0;
        for (const frame of splitAdts(recordData)) {
          if (frame.blocks !== 1 || frame.channels < 1) continue;
          const key = frame.objectType + '/' + frame.sampleRate + '/' + frame.channels;
          if (configured !== key) {
            if (decoder) { try { decoder.close(); } catch (error) { /* already closed */ } }
            decoder = make();
            const config = { codec: 'mp4a.40.2', sampleRate: frame.sampleRate, numberOfChannels: frame.channels };
            if (aacMode === 'raw') config.description = adtsAudioSpecificConfig(frame);
            decoder.configure(config);
            configured = key;
          }
          if (decoder.decodeQueueSize <= 8) {
            decoder.decode(new EncodedAudioChunk({ type: 'key', timestamp: Math.round((stamp + frames48) * 1e6 / 48000), data: aacMode === 'raw' ? frame.payload : frame.frame }));
          }
          frames48 += AAC_FRAME_SAMPLES * 48000 / frame.sampleRate;
        }
      },
      close() {
        if (decoder) { try { decoder.close(); } catch (error) { /* already closed */ } }
        decoder = null;
      },
    };
  }

  function onAudioRecord(data) {
    if (!soundOn() || !Tiers) return;
    if (!tierReceiver) tierReceiver = new Tiers.AudioReceiver(openTierDecoder, playPcm);
    tierReceiver.add(data);
  }

  // playPcm schedules interleaved 48 kHz stereo on the AudioContext, with
  // the same latency gate as the fixed AAC stream (scheduleAudio).
  function playPcm(samples) {
    const context = soundOn() ? ensureAudioContext() : null;
    if (!context || !samples.length) return;
    if (context.state !== 'running') {
      if (!soundHintShown) { soundHintShown = true; notice('Click the screen to hear the Work PC.', 'info'); }
      return;
    }
    try {
      const frames = samples.length / 2;
      const buffer = context.createBuffer(2, frames, 48000);
      const left = new Float32Array(frames), right = new Float32Array(frames);
      for (let i = 0; i < frames; i++) { left[i] = samples[2 * i]; right[i] = samples[2 * i + 1]; }
      buffer.copyToChannel(left, 0);
      buffer.copyToChannel(right, 1);
      const plan = scheduleAudio(context.currentTime, playhead, buffer.duration);
      playhead = plan.playhead;
      if (plan.drop) return;
      const source = context.createBufferSource();
      source.buffer = buffer;
      source.connect(context.destination);
      source.start(plan.start);
    } catch (error) {
      // An unplayable chunk is skipped.
    }
  }

  // Sound quality: "Adaptive" follows the connection, or one tier is kept.
  // Remembered per destination in this browser and sent again for each
  // socket and destination; the agent applies it at every session start.
  const QUALITY_PREFIX = 'deskferry.screen.soundQuality.';
  const qualitySelect = $('soundQuality');
  let qualitySent = null;
  function qualityKey() { return QUALITY_PREFIX + String((state && state.destination) || ''); }
  function qualityOptions() { return state && Array.isArray(state.audio_qualities) ? state.audio_qualities.map(String) : []; }
  function savedQuality(options) {
    let value = 'adaptive';
    try { value = localStorage.getItem(qualityKey()) || 'adaptive'; } catch (error) { /* storage is unavailable */ }
    return options.includes(value) ? value : 'adaptive';
  }
  function sendQuality(tier) {
    qualitySent = { generation, key: qualityKey(), tier };
    send({ type: 'audio_quality', tier });
  }
  function syncSoundQuality() {
    const options = qualityOptions();
    const signature = options.join('|');
    if (qualitySelect.dataset.options !== signature) {
      qualitySelect.replaceChildren(...(options.length ? options : ['adaptive']).map(name => {
        const option = document.createElement('option');
        option.value = name;
        option.textContent = name === 'adaptive' ? 'Adaptive' : name;
        return option;
      }));
      qualitySelect.dataset.options = signature;
    }
    qualitySelect.disabled = !options.length;
    if (!options.length) return;
    const want = savedQuality(options);
    if (qualitySelect.value !== want && document.activeElement !== qualitySelect) qualitySelect.value = want;
    if (!qualitySent || qualitySent.generation !== generation || qualitySent.key !== qualityKey() || qualitySent.tier !== want) sendQuality(want);
  }
  qualitySelect.addEventListener('change', () => {
    const tier = qualitySelect.value;
    try { localStorage.setItem(qualityKey(), tier); } catch (error) { /* storage is unavailable */ }
    sendQuality(tier);
  });

  // Display: every monitor of the Work PC (the default) or one, remembered
  // per destination in this browser and applied at every session start by
  // the agent.
  const DISPLAY_PREFIX = 'deskferry.screen.display.';
  const displaySelect = $('display');
  let displaySent = null;
  function displayKey() { return DISPLAY_PREFIX + String((state && state.destination) || ''); }
  function savedDisplay() {
    try { return localStorage.getItem(displayKey()) || 'all'; } catch (error) { return 'all'; }
  }
  function sendDisplay(id) {
    displaySent = { generation, key: displayKey(), id };
    send({ type: 'display', display: id });
  }
  function syncDisplays() {
    const displays = state && Array.isArray(state.displays) ? state.displays : [];
    const signature = displays.map(d => d.id + '=' + d.label).join('|');
    if (displaySelect.dataset.options !== signature) {
      const options = [['all', 'All monitors']].concat(displays.map(d => [String(d.id), String(d.label)]));
      displaySelect.replaceChildren(...options.map(([value, label]) => {
        const option = document.createElement('option');
        option.value = value;
        option.textContent = label;
        return option;
      }));
      displaySelect.dataset.options = signature;
    }
    // While monitors are shown in windows of their own, every monitor is shared.
    const elsewhere = !!(monitors && monitors.isElsewhere());
    displaySelect.disabled = displays.length < 2 || elsewhere;
    if (!displays.length || elsewhere) return;
    const want = savedDisplay();
    const known = want === 'all' || displays.some(d => d.id === want);
    const shown = (state && state.display) || 'all';
    if (displaySelect.value !== shown && document.activeElement !== displaySelect) displaySelect.value = shown;
    if (known && want !== shown && (!displaySent || displaySent.generation !== generation || displaySent.key !== displayKey() || displaySent.id !== want)) sendDisplay(want);
  }
  displaySelect.addEventListener('change', () => {
    const id = displaySelect.value;
    try { localStorage.setItem(displayKey(), id); } catch (error) { /* storage is unavailable */ }
    sendDisplay(id);
  });

  function onAudio(data) {
    if (!soundOn()) return;
    for (const frame of splitAdts(data)) {
      if (frame.blocks !== 1 || frame.channels < 1) continue;
      const key = frame.objectType + '/' + frame.sampleRate + '/' + frame.channels;
      if (!audioDecoder || audioConfig !== key) {
        closeAudioDecoder();
        const decoder = new AudioDecoder({
          output: audio => playAudio(audio, decoder),
          error: () => { if (decoder === audioDecoder) closeAudioDecoder(); },
        });
        try {
          decoder.configure({ codec: 'mp4a.40.2', sampleRate: frame.sampleRate, numberOfChannels: frame.channels, description: adtsAudioSpecificConfig(frame) });
        } catch (error) {
          continue;
        }
        audioDecoder = decoder; audioConfig = key;
      }
      // A decoder that falls behind drops sound rather than delaying it.
      if (audioDecoder.decodeQueueSize > 8) continue;
      try {
        audioDecoder.decode(new EncodedAudioChunk({ type: 'key', timestamp: audioTimestamp, data: frame.payload }));
      } catch (error) {
        closeAudioDecoder();
        continue;
      }
      audioTimestamp += Math.round(AAC_FRAME_SAMPLES * 1e6 / frame.sampleRate);
    }
  }

  function playAudio(audio, decoder) {
    try {
      const context = decoder === audioDecoder && soundOn() ? ensureAudioContext() : null;
      if (!context) return;
      if (context.state !== 'running') {
        if (!soundHintShown) { soundHintShown = true; notice('Click the screen to hear the Work PC.', 'info'); }
        return;
      }
      const frames = audio.numberOfFrames, channels = audio.numberOfChannels;
      if (!frames || !channels) return;
      const buffer = context.createBuffer(channels, frames, audio.sampleRate);
      for (let channel = 0; channel < channels; channel++) {
        const samples = new Float32Array(frames);
        audio.copyTo(samples, { planeIndex: channel, format: 'f32-planar' });
        buffer.copyToChannel(samples, channel);
      }
      const plan = scheduleAudio(context.currentTime, playhead, buffer.duration);
      playhead = plan.playhead;
      if (plan.drop) return;
      const source = context.createBufferSource();
      source.buffer = buffer;
      source.connect(context.destination);
      source.start(plan.start);
    } catch (error) {
      // An unplayable chunk is skipped.
    } finally {
      audio.close();
    }
  }

  function setSound(on) {
    if (on && !soundSupported) { notice('This browser cannot play the Work PC’s sound.', 'warning'); return; }
    try { localStorage.setItem(SOUND_SETTING, on ? '1' : '0'); } catch (error) { /* storage is unavailable */ }
    saveToggle('sound', on);
    applySound(on);
  }

  // applySound turns the sound on or off without remembering the choice.
  function applySound(on) {
    soundWant = on;
    if (on) { soundHintShown = false; const context = ensureAudioContext(); if (context && context.state === 'suspended') context.resume().catch(() => {}); }
    else closeAudioDecoder();
    send({ type: 'sound', enable: on });
    render();
  }

  // Microphone: captured while you control the Work PC, downsampled to
  // 16 kHz mono 16-bit PCM and sent in 20 ms messages.
  const mic = { want: false, confirmed: false, stream: null, source: null, node: null, sink: null, encoder: null };
  let micWorkletContext = null;

  function micBlockReason() {
    if (!(typeof navigator !== 'undefined' && navigator.mediaDevices && navigator.mediaDevices.getUserMedia) || typeof AudioContextClass !== 'function') {
      return 'This browser cannot send your microphone.';
    }
    if (!isControlling() || !state || state.control_active !== true) return 'Take control to send your microphone.';
    if (state.mic !== true) return 'This Work PC has no remote microphone.';
    return '';
  }

  function teardownMic() {
    const { stream, source, node, sink } = mic;
    mic.stream = mic.source = mic.node = mic.sink = mic.encoder = null;
    if (node) {
      if (node.port) node.port.onmessage = null;
      node.onaudioprocess = null;
      try { node.disconnect(); } catch (error) { /* not connected */ }
    }
    for (const item of [source, sink]) { if (item) { try { item.disconnect(); } catch (error) { /* not connected */ } } }
    if (stream) for (const track of stream.getTracks()) track.stop();
  }

  // stopMic stops sending the microphone; tell says to let the agent know.
  function stopMic(tell, message) {
    if (!mic.want && !mic.stream) return;
    if (tell && mic.want) send({ type: 'mic', enable: false });
    mic.want = false; mic.confirmed = false;
    teardownMic();
    if (message) notice(message, 'warning');
    render();
  }

  async function startMic() {
    const reason = micBlockReason();
    if (reason) { notice(reason, 'warning'); return; }
    mic.want = true; mic.confirmed = false;
    render();
    let stream;
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true } });
    } catch (error) {
      if (mic.want) { mic.want = false; notice('This page could not use the microphone. Allow microphone access and try again.', 'danger'); render(); }
      return;
    }
    if (!mic.want) { for (const track of stream.getTracks()) track.stop(); return; }
    mic.stream = stream;
    try {
      const context = ensureAudioContext();
      if (context.state === 'suspended') await context.resume();
      const onSamples = samples => {
        if (!mic.want || !mic.confirmed || !mic.encoder || !ws || ws.readyState !== 1) return;
        // Behind a slow socket, the microphone is dropped rather than delayed.
        if (ws.bufferedAmount > 32768) return;
        for (const message of mic.encoder.push(samples)) ws.send(message);
      };
      let node = null;
      if (context.audioWorklet && typeof AudioWorkletNode === 'function') {
        try {
          if (micWorkletContext !== context) {
            const url = URL.createObjectURL(new Blob([MIC_WORKLET], { type: 'text/javascript' }));
            try { await context.audioWorklet.addModule(url); } finally { URL.revokeObjectURL(url); }
            micWorkletContext = context;
          }
          node = new AudioWorkletNode(context, 'deskferry-mic', { numberOfInputs: 1, numberOfOutputs: 1, outputChannelCount: [1] });
          node.port.onmessage = event => onSamples(event.data);
        } catch (error) {
          node = null;
        }
      }
      if (!node) {
        node = context.createScriptProcessor(2048, 1, 1);
        node.onaudioprocess = event => onSamples(event.inputBuffer.getChannelData(0));
      }
      if (!mic.want || mic.stream !== stream) { try { node.disconnect(); } catch (error) { /* not connected */ } return; }
      mic.encoder = createMicEncoder(context.sampleRate);
      mic.source = context.createMediaStreamSource(stream);
      mic.node = node;
      // A silent sink keeps the capture node running without playing it back.
      mic.sink = context.createGain();
      mic.sink.gain.value = 0;
      mic.source.connect(node);
      node.connect(mic.sink);
      mic.sink.connect(context.destination);
    } catch (error) {
      stopMic(false, 'The microphone could not be started.');
      return;
    }
    if (!send({ type: 'mic', enable: true })) stopMic(false, 'Not connected to DeskFerry Home.');
  }

  function toggleMic() {
    if (mic.want) stopMic(true, '');
    else startMic();
    saveToggle('microphone', mic.want);
  }

  // chooseControl is your own Take control or Release control; it is
  // remembered for this destination.
  function chooseControl(on) {
    setControl(on);
    saveToggle('control', control.want);
  }

  // -------------------------------------------------------------- cursor

  function onCursor(message) {
    const id = message.shape_id;
    if (typeof message.shape === 'string' && message.shape.startsWith(SHAPE_PREFIX)) {
      cursor.shapes.delete(id);
      cursor.shapes.set(id, message.shape);
      if (cursorImg.dataset.shape === String(id)) delete cursorImg.dataset.shape;
      if (cursor.shapes.size > 64) cursor.shapes.delete(cursor.shapes.keys().next().value);
    }
    cursor.shapeId = id;
    cursor.visible = message.visible === true || message.visible === 1;
    cursor.hotX = Number(message.hot_x) || 0;
    cursor.hotY = Number(message.hot_y) || 0;
    // While you are moving the pointer yourself, the overlay follows your
    // hand; the Work PC's (slightly older) positions would make it jitter.
    if (!(isControlling() && performance.now() - lastLocalMove < 300)) {
      cursor.x = Number(message.x) || 0;
      cursor.y = Number(message.y) || 0;
    }
    renderCursor();
  }

  function renderCursor() {
    const shape = cursor.shapes.get(cursor.shapeId);
    const show = hasFrame && liveNow() && cursor.visible && !!shape;
    if (show) {
      const key = String(cursor.shapeId);
      if (cursorImg.dataset.shape !== key) { cursorImg.dataset.shape = key; cursorImg.src = shape; }
      cursorImg.style.transform = 'translate(' + (cursor.x - cursor.hotX) * shownScale + 'px,' + (cursor.y - cursor.hotY) * shownScale + 'px) scale(' + shownScale + ')';
    }
    cursorImg.hidden = !show;
    // With the Work PC's cursor drawn under the pointer, hide the Mac's.
    screenBox.classList.toggle('hide-pointer', show && isControlling());
  }
  cursorImg.addEventListener('error', () => {
    cursor.shapes.delete(cursor.shapeId);
    delete cursorImg.dataset.shape;
    renderCursor();
  });

  // ---------------------------------------------------------------- zoom

  function currentScale() { return zoom || fitScale(view.clientWidth, view.clientHeight, canvas.width, canvas.height); }

  function applyZoom() {
    if (!hasFrame) return;
    view.classList.toggle('fit', zoom === 0);
    const scale = currentScale();
    const width = Math.max(1, Math.floor(canvas.width * scale)), height = Math.max(1, Math.floor(canvas.height * scale));
    screenBox.style.width = width + 'px';
    screenBox.style.height = height + 'px';
    screenBox.classList.toggle('pixelated', scale >= 2);
    shownScale = width / canvas.width;
    if (document.activeElement !== zoomInput) zoomInput.value = formatZoom(zoom);
    updatePannable();
    renderCursor();
  }

  function canPan() { return view.scrollWidth > view.clientWidth || view.scrollHeight > view.clientHeight; }
  function updatePannable() { view.classList.toggle('pannable', !isControlling() && canPan()); }

  // setZoom changes the zoom and keeps the anchored point (the pointer, or
  // the middle of the view) over the same pixel of the Work screen.
  function setZoom(value, anchor) {
    if (!hasFrame) { zoom = value === 0 ? 0 : clampZoom(value); zoomInput.value = formatZoom(zoom); return; }
    const box = view.getBoundingClientRect(), before = screenBox.getBoundingClientRect();
    const ax = anchor ? anchor.x : box.left + view.clientWidth / 2, ay = anchor ? anchor.y : box.top + view.clientHeight / 2;
    const rx = before.width ? (ax - before.left) / before.width : .5, ry = before.height ? (ay - before.top) / before.height : .5;
    zoom = value === 0 ? 0 : clampZoom(value);
    applyZoom();
    if (zoom !== 0) {
      const after = screenBox.getBoundingClientRect();
      view.scrollLeft += after.left + rx * after.width - ax;
      view.scrollTop += after.top + ry * after.height - ay;
    }
  }

  function stepZoom(direction) { setZoom(nextZoomStep(currentScale(), direction)); }

  function commitZoomInput() {
    const value = parseZoomText(zoomInput.value);
    if (value === null) { zoomInput.value = formatZoom(zoom); notice('Zoom must be Auto Fit or 10% through 1600%.', 'warning'); return; }
    setZoom(value);
    zoomInput.value = formatZoom(zoom);
  }

  zoomInput.addEventListener('change', commitZoomInput);
  zoomInput.addEventListener('focus', () => zoomInput.select());
  zoomInput.addEventListener('keydown', event => { if (event.key === 'Enter') { commitZoomInput(); zoomInput.blur(); } });
  if (typeof ResizeObserver === 'function') new ResizeObserver(applyZoom).observe(viewport);
  else window.addEventListener('resize', applyZoom);

  function fullscreenElement() { return document.fullscreenElement || document.webkitFullscreenElement || null; }
  async function enterFullscreen() {
    try { const root = document.documentElement; await (root.requestFullscreen || root.webkitRequestFullscreen).call(root); }
    catch (error) { notice('Full screen is not available in this window.', 'warning'); }
  }
  async function exitFullscreen() {
    try { if (fullscreenElement()) await (document.exitFullscreen || document.webkitExitFullscreen).call(document); } catch (error) { /* already left */ }
  }
  // Full screen goes through monitors.js: across this Mac's screens when it
  // can, else this page with a floating bar.
  async function toggleFullscreen() {
    if (monitors) { await monitors.toggleFullscreen(); return; }
    if (fullscreenElement()) await exitFullscreen(); else await enterFullscreen();
  }
  function onFullscreenChange() {
    $('fullBtn').setAttribute('aria-pressed', fullscreenElement() ? 'true' : 'false');
    if (monitors) monitors.setPlainFullscreen(!!fullscreenElement());
    updateKeyboardLock();
  }
  document.addEventListener('fullscreenchange', onFullscreenChange);
  document.addEventListener('webkitfullscreenchange', onFullscreenChange);

  // In full screen, browsers that support the Keyboard Lock API also hand
  // over Escape and other reserved keys while you control the Work PC.
  function updateKeyboardLock() {
    const keyboard = navigator.keyboard;
    if (!keyboard || typeof keyboard.lock !== 'function') return;
    const wanted = !!fullscreenElement() && isControlling();
    if (wanted === keyboardLocked) return;
    keyboardLocked = wanted;
    if (wanted) keyboard.lock().catch(() => { keyboardLocked = false; }); else keyboard.unlock();
  }

  // ------------------------------------------------------------- control

  function isControlling() {
    return control.want && socketUp && !!state && state.phase === 'live' && state.control_allowed === true;
  }

  function controlBlockReason() {
    if (!socketUp) return 'Not connected to DeskFerry Home.';
    const phase = phaseNow();
    if (phase === 'legacy') return 'Read-only: the Work PC runs an older DeskFerry.';
    if (phase !== 'live') return 'Control is available while the live view is running.';
    if (state.control_allowed !== true) return 'Control is turned off on the Work PC.';
    return '';
  }

  function setControl(on) {
    if (on === control.want) return;
    if (on) {
      const reason = controlBlockReason();
      if (reason) { notice(reason, 'warning'); return; }
    } else {
      stopMic(true, '');
      if (isControlling()) releaseAll();
    }
    control.want = on; control.confirmed = false;
    clearInput();
    send({ type: 'control', enable: on });
    render();
    if (on) view.focus({ preventScroll: true });
  }

  // dropControl ends control locally after the Work side refused or ended it.
  function dropControl(message) {
    control.want = false; control.confirmed = false;
    stopMic(true, '');
    clearInput();
    notice(message, 'warning');
  }

  function sendInput(events) { return send({ type: 'input', events }); }

  // pushInput sends an event at once, after any pointer move that is still
  // waiting for the next animation frame, so events keep their order.
  function pushInput(event) {
    if (!isControlling()) return;
    if (pendingMove) {
      const move = pendingMove; pendingMove = null;
      sendInput([{ t: 'move', x: move.x, y: move.y }, event]);
    } else {
      sendInput([event]);
    }
  }

  function clearInput() {
    held.clear(); buttonsDown.clear();
    pendingMove = null; wheelPoint = null; wheelAcc.dx = 0; wheelAcc.dy = 0;
  }

  // releaseAll tells the Work PC to release every key and button we hold.
  function releaseAll() {
    clearInput();
    sendInput([{ t: 'release_all' }]);
  }

  // Pointer moves and wheel deltas are coalesced to one message per frame.
  function queueFlush() {
    if (flushQueued) return;
    flushQueued = true;
    requestAnimationFrame(() => {
      flushQueued = false;
      if (!isControlling()) { pendingMove = null; wheelAcc.dx = 0; wheelAcc.dy = 0; return; }
      const events = [];
      if (pendingMove) { events.push({ t: 'move', x: pendingMove.x, y: pendingMove.y }); pendingMove = null; }
      const wheel = drainWheel(wheelAcc);
      if (wheel.dx || wheel.dy) {
        const event = { t: 'wheel', dx: wheel.dx, dy: wheel.dy };
        if (wheelPoint) { event.x = wheelPoint.x; event.y = wheelPoint.y; }
        events.push(event);
      }
      if (events.length) sendInput(events);
    });
  }

  function pointOf(event) { return mapPoint(event.clientX, event.clientY, canvas.getBoundingClientRect(), canvas.width, canvas.height); }

  function trackLocalPointer(point) {
    lastLocalMove = performance.now();
    cursor.x = point.x; cursor.y = point.y;
    renderCursor();
  }

  function sendButton(name, down, point) {
    if (!name || down === buttonsDown.has(name)) return;
    if (down) buttonsDown.add(name); else buttonsDown.delete(name);
    pushInput({ t: 'button', b: name, down, x: point.x, y: point.y });
  }

  screenBox.addEventListener('pointerdown', event => {
    if (!isControlling()) return;
    event.preventDefault();
    view.focus({ preventScroll: true });
    const point = pointOf(event);
    if (!point) return;
    try { screenBox.setPointerCapture(event.pointerId); } catch (error) { /* the pointer is already gone */ }
    trackLocalPointer(point);
    sendButton(buttonName(event.button), true, point);
  });
  screenBox.addEventListener('pointermove', event => {
    if (!isControlling()) return;
    const point = pointOf(event);
    if (!point) return;
    trackLocalPointer(point);
    if (event.button >= 0) {
      // A second button changed while another is held (a chord).
      sendButton(buttonName(event.button), (event.buttons & BUTTON_BITS[event.button]) !== 0, point);
    } else {
      pendingMove = point;
      queueFlush();
    }
  });
  screenBox.addEventListener('pointerup', event => {
    if (!isControlling()) return;
    event.preventDefault();
    const point = pointOf(event);
    if (point) sendButton(buttonName(event.button), false, point);
    try { screenBox.releasePointerCapture(event.pointerId); } catch (error) { /* not captured */ }
  });
  function releaseButtons(event) {
    if (!buttonsDown.size || !isControlling()) { buttonsDown.clear(); return; }
    const point = pointOf(event) || { x: cursor.x, y: cursor.y };
    for (const name of [...buttonsDown]) sendButton(name, false, point);
  }
  screenBox.addEventListener('pointercancel', releaseButtons);
  screenBox.addEventListener('lostpointercapture', releaseButtons);
  // The canvas never shows the browser's context menu, and while you are
  // controlling, clicks must not trigger browser actions (back, autoscroll).
  screenBox.addEventListener('contextmenu', event => event.preventDefault());
  for (const type of ['mousedown', 'mouseup', 'click', 'auxclick', 'dblclick']) {
    screenBox.addEventListener(type, event => { if (isControlling()) event.preventDefault(); });
  }

  // Wheel: zooms the view, or scrolls the Work PC while you control it. A
  // trackpad pinch arrives as a wheel event with ctrlKey set although no
  // Control key is down; that still zooms the view.
  function controlKeyHeld() { for (const entry of held.values()) if (CONTROL_VKS.has(entry.vk)) return true; return false; }
  view.addEventListener('wheel', event => {
    event.preventDefault();
    const pinch = event.ctrlKey && !controlKeyHeld();
    if (isControlling() && !pinch) {
      if (!screenBox.contains(event.target)) return;
      const delta = wheelDelta(event);
      wheelAcc.dx += delta.dx; wheelAcc.dy += delta.dy;
      wheelPoint = pointOf(event);
      queueFlush();
      return;
    }
    if (!hasFrame) return;
    const notches = wheelToNotchUnits(event.deltaY, event.deltaMode) / WHEEL_UNITS_PER_NOTCH;
    setZoom(currentScale() * Math.exp(-notches * (event.ctrlKey ? 1 : .0953)), { x: event.clientX, y: event.clientY });
  }, { passive: false });
  view.addEventListener('gesturestart', event => { event.preventDefault(); gestureBase = currentScale(); }, { passive: false });
  view.addEventListener('gesturechange', event => { event.preventDefault(); if (hasFrame) setZoom(gestureBase * event.scale, { x: event.clientX, y: event.clientY }); }, { passive: false });

  // Drag to pan when the screen is larger than the view and you are not
  // controlling (while controlling, drags belong to the Work PC).
  view.addEventListener('pointerdown', event => {
    if (isControlling() || event.button !== 0 || !canPan()) return;
    drag = { x: event.clientX, y: event.clientY, left: view.scrollLeft, top: view.scrollTop };
    try { view.setPointerCapture(event.pointerId); } catch (error) { /* the pointer is already gone */ }
    view.classList.add('dragging');
  });
  view.addEventListener('pointermove', event => {
    if (!drag) return;
    view.scrollLeft = drag.left - (event.clientX - drag.x);
    view.scrollTop = drag.top - (event.clientY - drag.y);
  });
  function endDrag() { drag = null; view.classList.remove('dragging'); }
  view.addEventListener('pointerup', endDrag);
  view.addEventListener('pointercancel', endDrag);

  // ------------------------------------------------------------ keyboard

  // Keys go to the Work PC while the viewer (or nothing) has focus; a
  // focused toolbar button or field keeps its own keys.
  function keysTargetViewer() {
    const active = document.activeElement;
    return !active || active === document.body || active === document.documentElement || active === view || view.contains(active);
  }

  function tapKey(entry) {
    if (!isControlling()) return;
    sendInput([keyEvent(entry, true), keyEvent(entry, false)]);
  }

  function forwardKeyDown(event) {
    const entry = codeToKey(event.code, metaAsCtrl);
    if (!entry) {
      // No physical key code (some virtual keyboards): let the Work PC
      // resolve the character for its own layout.
      if (!event.code && event.key && [...event.key].length === 1) tapKey({ c: event.key });
      return;
    }
    // macOS reports Caps Lock as a key-down when it turns on and a key-up
    // when it turns off; either one is a full press for the Work PC.
    if (event.code === 'CapsLock' && isMac) { tapKey(entry); return; }
    held.set(event.code, entry);
    pushInput(keyEvent(entry, true));
  }

  function forwardKeyUp(event) {
    if (event.code === 'CapsLock' && isMac) {
      if (isControlling() && keysTargetViewer()) tapKey(KEY_TABLE.CapsLock);
      return;
    }
    const entry = held.get(event.code);
    if (!entry) return;
    held.delete(event.code);
    pushInput(keyEvent(entry, false));
    // macOS delivers no key-up for keys released while Command is down, so
    // release every non-modifier key together with Command.
    if (isMetaCode(event.code)) {
      for (const [code, other] of [...held]) {
        if (MODIFIER_VKS.has(other.vk)) continue;
        held.delete(code);
        pushInput(keyEvent(other, false));
      }
    }
  }

  document.addEventListener('keydown', event => {
    if (isControlToggle(event)) {
      event.preventDefault(); event.stopPropagation();
      if (!event.repeat) chooseControl(!control.want);
      return;
    }
    if (isControlling()) {
      if (keysTargetViewer()) { event.preventDefault(); forwardKeyDown(event); }
      return;
    }
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    if (event.target instanceof Element && event.target.closest('input, select, textarea, summary, [contenteditable]')) return;
    if (event.key === '+' || event.key === '=') stepZoom(1);
    else if (event.key === '-') stepZoom(-1);
    else if (event.key === '0') setZoom(0);
    else if (event.key.toLowerCase() === 'f') toggleFullscreen();
  }, true);
  document.addEventListener('keyup', event => {
    if (!isControlling()) return;
    if (held.has(event.code) || event.code === 'CapsLock') { event.preventDefault(); forwardKeyUp(event); }
  }, true);

  // Nothing may stay pressed on the Work PC once this window stops
  // receiving the matching key-up or button-up events.
  window.addEventListener('blur', () => { if (isControlling()) releaseAll(); });
  window.addEventListener('pagehide', () => { if (isControlling()) releaseAll(); });
  document.addEventListener('visibilitychange', () => { if (document.hidden && isControlling()) releaseAll(); });
  view.addEventListener('blur', () => { if (isControlling() && (held.size || buttonsDown.size)) releaseAll(); });
  document.addEventListener('focusin', renderFocus);
  document.addEventListener('focusout', () => setTimeout(renderFocus, 0));
  // Closing the window by accident (Command+W meant for the Work PC) asks first.
  window.addEventListener('beforeunload', event => { if (isControlling()) { event.preventDefault(); event.returnValue = ''; } });

  // ----------------------------------------------------------- clipboard

  // Sync clipboard: while you control the Work PC, DeskFerry Home copies both
  // ways on a channel of its own — what you copy on this Mac goes to the Work
  // PC, and what is copied there is put on this Mac's clipboard, without this
  // page needing focus. Remembered in this browser for later sessions.
  const CLIP_SYNC_SETTING = 'deskferry.screen.clipboardSync';
  const CLIP_SYNC_HELP = 'Copies both ways while you control the Work PC: what you copy here goes to the Work PC, and what is copied there comes here. Text, images, files and Excel cells.';
  let clipSync = true, clipUnavailable = '', clipStatusTimer = 0;
  try { clipSync = localStorage.getItem(CLIP_SYNC_SETTING) !== '0'; } catch (error) { /* storage is unavailable */ }

  function clipSyncBlockReason() {
    const phase = phaseNow();
    if (!socketUp) return 'Not connected to DeskFerry Home.';
    if (phase === 'legacy' || (phase === 'live' && state.clipboard_sync !== true)) return 'This Work PC cannot sync its clipboard. Update DeskFerry on the Work PC.';
    if (!isControlling()) return 'Take control to sync the clipboard. ' + CLIP_SYNC_HELP;
    return '';
  }

  function setClipSync(on) {
    clipSync = on;
    try { localStorage.setItem(CLIP_SYNC_SETTING, on ? '1' : '0'); } catch (error) { /* storage is unavailable */ }
    saveToggle('clipboard_sync', on);
    send({ type: 'clipboard_sync', enable: on });
    if (!on) showClipStatus('', '');
    notice(on ? 'Clipboard sync is on: copies go both ways while you control the Work PC.' : 'Clipboard sync is off.', 'info');
    render();
  }

  // showClipStatus shows clipboard progress or a result in the status bar; a
  // result clears itself after a few seconds, progress stays until replaced.
  function showClipStatus(text, kind) {
    const node = $('clipStatus');
    clearTimeout(clipStatusTimer);
    node.hidden = !text;
    node.textContent = text;
    node.title = text;
    node.className = 'clip-status' + (kind ? ' ' + kind : '');
    if (text && kind) clipStatusTimer = setTimeout(() => showClipStatus('', ''), 6000);
  }

  // onClipboardCopied reports a copy that reached the other PC's clipboard:
  // "in" was copied on the Work PC and is now on this Mac, "out" the reverse.
  function onClipboardCopied(message) {
    const summary = String(message.summary || 'the clipboard');
    const omitted = Array.isArray(message.omitted) ? message.omitted.map(String).filter(Boolean) : [];
    showClipStatus(message.direction === 'out' ? 'Copied ' + summary + ' to the Work PC.' : 'Copied ' + summary + ' from the Work PC.', 'success');
    if (omitted.length) notice('Not copied: ' + omitted.join(', ') + '.', 'warning');
  }

  function onClipboardError(message) {
    const text = friendlyError(String(message.error || ''));
    if (message.for === 'clipboard_unavailable') {
      clipUnavailable = text;
      showClipStatus('', '');
      notice(text, 'warning');
      return;
    }
    showClipStatus('', '');
    if (message.for === 'clipboard_sync') { notice(text, 'danger'); return; }
    const what = message.summary ? String(message.summary) : 'the clipboard';
    notice((message.direction === 'out' ? 'Could not copy ' + what + ' to the Work PC: ' : 'Could not copy ' + what + ' from the Work PC: ') + text, 'danger');
  }

  // -------------------------------------------------------------- render

  const CHIPS = {
    offline: ['warning', 'Reconnecting'], idle: ['', 'Ready'], connecting: ['warning', 'Connecting'],
    live: ['success live', 'Live'], legacy: ['info', 'Read-only'], error: ['danger', 'Error'], stopped: ['', 'Stopped']
  };
  const DEFAULT_STATUS = {
    idle: 'Ready', connecting: 'Connecting to the Work screen…', live: 'Live', legacy: 'Read-only view',
    error: 'The live view failed.', stopped: 'Live view stopped'
  };

  function renderFocus() { document.body.classList.toggle('keys-captured', keysTargetViewer()); renderHint(); }

  function renderHint() {
    const hint = $('hint'), phase = phaseNow();
    let text = '', muted = false;
    if (isControlling()) {
      text = keysTargetViewer() ? 'You are controlling the Work PC · ' + TOGGLE_KEYS + ' to release' : 'Controlling · click the screen to send keys';
    } else if (phase === 'live' && state.control_allowed !== true) {
      text = 'View only: control is turned off on the Work PC'; muted = true;
    }
    hint.hidden = !text;
    hint.textContent = text;
    hint.className = 'hint' + (muted ? ' muted' : '');
  }

  function renderStats() {
    const live = liveNow();
    const stats = (state && state.stats) || {};
    // The agent's figures are used while they are fresh; otherwise the
    // page's own count of frames shown and bytes received stands in.
    const fresh = performance.now() - stateAt < 2500;
    const pick = (value, local) => (fresh && Number.isFinite(value) ? value : local);
    const quality = Number(stats.quality);
    $('statSize').textContent = hasFrame ? canvas.width + ' × ' + canvas.height : '—';
    $('statFps').textContent = live ? Math.round(pick(Number(stats.fps), localFps)) + ' fps' : '— fps';
    $('statRate').textContent = live ? formatRate(pick(Number(stats.kbps), localKbps)) : '— kbps';
    $('statQuality').textContent = !live ? '—' : lastLossless ? 'Lossless' : quality > 0 ? 'Quality ' + Math.round(quality) : '—';
    const tier = live && soundOn() && state && state.audio_tier ? String(state.audio_tier) : '';
    $('statAudio').hidden = !tier;
    $('statAudio').textContent = tier ? 'Sound ' + tier : '';
    $('statAudio').title = !tier ? '' : state.audio_quality && state.audio_quality !== 'adaptive' ? 'Sound quality, kept at ' + tier
      : 'Sound quality, adapting to the connection';
  }

  function render() {
    const info = state || {}, phase = phaseNow(), controlling = isControlling();
    const liveOn = phase === 'connecting' || phase === 'live' || phase === 'legacy';
    document.body.classList.toggle('controlling', controlling);

    const chip = controlling ? ['info live', 'Controlling']
      : phase === 'offline' && !everConnected ? CHIPS.connecting : CHIPS[phase] || CHIPS.idle;
    $('statusChip').className = 'chip ' + chip[0];
    $('statusWord').textContent = chip[1];

    let status;
    if (!socketUp) {
      status = attempt > 4 ? 'DeskFerry Home is not responding. Reopen the screen viewer from the control panel if this continues.'
        : !everConnected ? 'Connecting to DeskFerry Home…'
          : 'Lost the connection to DeskFerry Home. Reconnecting…';
    } else {
      status = (phase === (info.phase || 'idle') && info.status) || DEFAULT_STATUS[phase] || 'Ready';
    }
    $('status').textContent = status;
    $('status').title = status;
    const title = (phase === 'live' || phase === 'legacy') && info.foreground_title ? String(info.foreground_title) : '';
    $('foreground').hidden = !title;
    $('foreground').textContent = title;
    $('foreground').title = title ? 'Active window on the Work PC: ' + title : '';
    $('statusChip').title = status;

    const liveBtn = $('liveBtn');
    liveBtn.setAttribute('aria-pressed', liveOn ? 'true' : 'false');
    liveBtn.title = liveOn ? 'Stop live viewing' : 'Start live viewing';
    $('liveIcon').setAttribute('href', liveOn ? '#i-stop' : '#i-play');

    const controlBtn = $('controlBtn'), reason = control.want ? '' : controlBlockReason();
    controlBtn.setAttribute('aria-pressed', control.want ? 'true' : 'false');
    controlBtn.setAttribute('aria-disabled', reason ? 'true' : 'false');
    controlBtn.title = reason || (control.want ? 'Release control of the Work PC (' + TOGGLE_KEYS + ')' : 'Control the Work PC mouse and keyboard (' + TOGGLE_KEYS + ')');
    $('controlTools').hidden = !controlling;

    // Clipboard sync: a preference that works while you control a Work PC
    // that offers it.
    const clipBtn = $('clipSyncBtn'), clipReason = clipSyncBlockReason();
    if (state && state.clipboard_channel === true) clipUnavailable = '';
    clipBtn.setAttribute('aria-pressed', clipSync ? 'true' : 'false');
    clipBtn.setAttribute('aria-disabled', clipReason ? 'true' : 'false');
    clipBtn.title = clipReason || (clipSync && clipUnavailable ? clipUnavailable
      : (clipSync ? 'Clipboard sync is on. Select to turn it off. ' : 'Clipboard sync is off. Select to turn it on. ') + CLIP_SYNC_HELP);
    $('save').setAttribute('aria-disabled', hasFrame ? 'false' : 'true');

    // Audio: Sound is a preference that also applies to later sessions; the
    // microphone is available only while you control the Work PC.
    const soundBtn = $('soundBtn'), sounding = soundOn();
    const soundReason = !soundSupported ? 'This browser cannot play the Work PC\'s sound.'
      : phase === 'legacy' || (phase === 'live' && info.audio !== true) ? 'This Work PC does not stream its sound.' : '';
    soundBtn.setAttribute('aria-pressed', sounding ? 'true' : 'false');
    soundBtn.setAttribute('aria-disabled', soundReason ? 'true' : 'false');
    soundBtn.title = soundReason || (sounding ? 'Mute the Work PC\'s sound' : 'Play the Work PC\'s sound on this Mac');
    $('soundIcon').setAttribute('href', sounding && !soundReason ? '#i-sound' : '#i-sound-off');
    const micBtn = $('micBtn'), micReason = mic.want ? '' : micBlockReason();
    micBtn.setAttribute('aria-pressed', mic.want ? 'true' : 'false');
    micBtn.setAttribute('aria-disabled', micReason ? 'true' : 'false');
    micBtn.classList.toggle('mic-live', mic.want && mic.confirmed);
    micBtn.title = micReason || (mic.want && mic.confirmed ? 'The Work PC is hearing your microphone. Select to stop.'
      : mic.want ? 'Starting your microphone…' : 'Send your microphone to the Work PC');

    // Privacy screen: the Work PC's monitors look black and its speakers are
    // muted for people near it, while this viewer still sees and hears all.
    const gatherReason = gatherBlockReason();
    $('gatherBtn').setAttribute('aria-disabled', gatherReason ? 'true' : 'false');
    $('gatherBtn').title = gatherReason || 'Move the windows on the Work PC\'s other monitors to the one you are viewing, shrinking those that do not fit';
    const privacyBtn = $('privacyBtn'), privacyOn = phase === 'live' && info.privacy === true;
    const privacyReason = phase !== 'live' ? 'Start the live view to use the privacy screen.'
      : info.privacy_available !== true ? 'This Work PC has no privacy screen: it needs a current DeskFerry with remote control allowed, on Windows 10 2004 or later.' : '';
    privacyBtn.setAttribute('aria-pressed', privacyOn ? 'true' : 'false');
    privacyBtn.setAttribute('aria-disabled', privacyReason ? 'true' : 'false');
    privacyBtn.title = privacyReason || (privacyOn ? 'Privacy screen is on: the Work PC\'s monitors look black and its speakers are muted. Select to turn it off.'
      : 'Make the Work PC\'s monitors look black and mute its speakers for people near it; you still see and hear everything. Its sharing banner stays visible.');
    $('privacyIcon').setAttribute('href', privacyOn ? '#i-privacy' : '#i-privacy-off');

    // Work desktop state.
    const desktop = String(info.desktop || ''), secure = desktop !== '' && desktop.toLowerCase() !== 'default';
    const showLock = (phase === 'live' || phase === 'legacy') && (info.locked === true || secure);
    $('lockStrip').hidden = !showLock;
    if (showLock) {
      $('lockTitle').textContent = info.locked === true ? 'Work PC is locked' : 'Work PC is showing a secure desktop';
      const where = secure ? 'Secure desktop (' + desktop + ').' : 'Secure desktop.';
      $('lockDetail').textContent = info.locked === true
        ? where + (controlling ? ' Use Ctrl+Alt+Del in the toolbar to sign in.' : '')
        : where + ' Input may be limited until it closes.';
    }
    $('legacyStrip').hidden = phase !== 'legacy';

    // Overlay over the viewport while there is nothing live to show.
    const empty = $('empty'), covered = !hasFrame || !(phase === 'live' || phase === 'legacy');
    empty.hidden = !covered;
    if (covered) {
      const waiting = phase === 'offline' || phase === 'connecting' || phase === 'live' || phase === 'legacy';
      empty.className = 'empty' + (hasFrame ? ' scrim' : '') + (waiting ? '' : ' quiet') + (phase === 'error' ? ' error' : '');
      $('emptyText').textContent =
        phase === 'offline' ? status
          : phase === 'error' ? status.replace(/[.\s]+$/, '') + '. Select Live to try again.'
            : phase === 'stopped' || phase === 'idle' ? 'Live view is stopped. Select Live to start it.'
              : phase === 'connecting' ? 'Connecting to the Work computer screen…'
                : 'Waiting for the first frame…';
    }

    renderFocus();
    renderStats();
    renderCursor();
    updatePannable();
    updateKeyboardLock();
    if (monitors) monitors.stateChanged(look());
  }

  // ------------------------------------------------------------- toolbar

  $('controlKbd').textContent = TOGGLE_KEYS;
  $('menuKbd').textContent = TOGGLE_KEYS;
  $('metaAsCtrl').checked = metaAsCtrl;
  $('metaAsCtrl').addEventListener('change', event => {
    metaAsCtrl = event.target.checked;
    try { localStorage.setItem(META_SETTING, metaAsCtrl ? '1' : '0'); } catch (error) { /* storage is unavailable */ }
  });

  $('liveBtn').addEventListener('click', () => {
    const phase = phaseNow();
    if (phase === 'offline') { notice('Not connected to DeskFerry Home.', 'warning'); return; }
    if (phase === 'connecting' || phase === 'live' || phase === 'legacy') stopLive();
    else { startLive(); render(); }
  });
  $('controlBtn').addEventListener('click', () => chooseControl(!control.want));
  $('sasBtn').addEventListener('click', () => { if (send({ type: 'sas' })) notice('Ctrl+Alt+Del sent to the Work PC.', 'success'); });
  $('clipSyncBtn').addEventListener('click', () => {
    const reason = clipSyncBlockReason();
    if (reason) { notice(reason, 'warning'); return; }
    setClipSync(!clipSync);
  });
  $('soundBtn').addEventListener('click', () => {
    if (!soundSupported) { notice('This browser cannot play the Work PC\'s sound.', 'warning'); return; }
    setSound(!soundWant);
  });
  $('micBtn').addEventListener('click', toggleMic);
  $('privacyBtn').addEventListener('click', () => {
    if ($('privacyBtn').getAttribute('aria-disabled') === 'true') { notice($('privacyBtn').title, 'warning'); return; }
    const enable = !(state && state.privacy === true);
    if (!send({ type: 'privacy', enable })) notice('Not connected to DeskFerry Home.', 'warning');
    else saveToggle('privacy', enable);
  });
  $('zoomIn').addEventListener('click', () => stepZoom(1));
  $('zoomOut').addEventListener('click', () => stepZoom(-1));
  $('fitBtn').addEventListener('click', () => setZoom(0));
  $('refreshBtn').addEventListener('click', () => { if (!liveNow()) notice('Start the live view to refresh the screen.', 'warning'); else requestRefresh(); });
  $('fullBtn').addEventListener('click', toggleFullscreen);
  $('save').addEventListener('click', event => {
    if (screenshotToClipboard()) { event.preventDefault(); copyScreenshot(); return; }
    if (!hasFrame) { event.preventDefault(); notice('There is no screen image to save yet.', 'warning'); }
  });
  // Choosing where screenshots go remembers it and takes one there at once.
  function chooseScreenshotTarget(toClipboard) {
    saveToggle('screenshot_to_clipboard', toClipboard);
    $('shotMenu').open = false;
    showScreenshotChoice();
    $('save').click();
  }
  $('shotToClip').addEventListener('click', () => chooseScreenshotTarget(true));
  $('shotToPng').addEventListener('click', () => chooseScreenshotTarget(false));
  document.addEventListener('click', event => { if ($('shotMenu').open && !$('shotMenu').contains(event.target)) $('shotMenu').open = false; });

  // After a mouse click on a toolbar button, keys go back to the Work PC.
  $('toolbar').addEventListener('click', event => {
    if (event.detail > 0 && isControlling() && event.target.closest('button, a') && !event.target.closest('details')) view.focus({ preventScroll: true });
  });

  // The keyboard popover closes on Escape or a click elsewhere.
  document.addEventListener('pointerdown', event => { if (kbdMenu.open && !kbdMenu.contains(event.target)) kbdMenu.open = false; });
  kbdMenu.addEventListener('keydown', event => {
    if (event.key === 'Escape' && kbdMenu.open) { kbdMenu.open = false; kbdMenu.querySelector('summary').focus(); event.stopPropagation(); }
  });

  // A purely local clock for the page's own fallback statistics.
  setInterval(() => {
    localFps = framesShown; framesShown = 0;
    localKbps = bytesIn * 8 / 1000; bytesIn = 0;
    renderStats();
  }, 1000);

  // The viewer page's interface for monitor windows (monitors.js).
  function displaysWithGeometry() {
    return state && Array.isArray(state.displays) ? state.displays.filter(d => d && Number(d.width) > 0 && Number(d.height) > 0) : [];
  }
  function buttonLook(id) {
    const button = $(id);
    return button ? { pressed: button.getAttribute('aria-pressed') === 'true', enabled: !button.disabled && button.getAttribute('aria-disabled') !== 'true', title: button.title } : { pressed: false, enabled: false };
  }
  function look() {
    return { control: buttonLook('controlBtn'), sas: buttonLook('sasBtn'), clip: buttonLook('clipSyncBtn'), sound: buttonLook('soundBtn'), mic: buttonLook('micBtn'), privacy: buttonLook('privacyBtn'), gather: buttonLook('gatherBtn'), monitors: { enabled: true }, exit: { enabled: true } };
  }
  const viewerApi = {
    canvas: () => canvas,
    displays: displaysWithGeometry,
    shared: () => (state && state.display) || 'all',
    destination: () => String((state && state.destination) || ''),
    setDisplay: id => sendDisplay(id),
    monitorRect: id => Monitors.monitorFrameRect(displaysWithGeometry(), (state && state.display) || 'all', id, canvas.width, canvas.height),
    isControlling,
    sendInput: events => { if (isControlling()) sendInput(events); },
    keyDown: event => forwardKeyDown(event),
    keyUp: event => forwardKeyUp(event),
    releaseAll: () => { if (isControlling()) releaseAll(); },
    toggleControl: () => chooseControl(!control.want),
    sendSAS: () => $('sasBtn').click(),
    toggleClipboardSync: () => $('clipSyncBtn').click(),
    toggleSound: () => $('soundBtn').click(),
    toggleMic: () => $('micBtn').click(),
    togglePrivacy: () => $('privacyBtn').click(),
    gatherWindows,
    matchResolution: () => loadToggles().match_resolution === true,
    setMatchResolution: on => saveToggle('match_resolution', on === true),
    setMatch,
    showMonitors: () => { window.focus(); monitors.showDialog(); },
    exitMonitors: () => monitors.exitMapped(),
    viewClosed: id => monitors.viewClosed(id),
    look,
    notice,
    render,
    fullscreenElement,
    enterFullscreen,
    exitFullscreen,
  };
  const Monitors = window.DeskFerryMonitors;
  monitors = Monitors ? Monitors.createMonitorManager(viewerApi, document, window) : null;
  window.DeskFerryViewer = viewerApi;
  $('splitBtn').addEventListener('click', () => { if (monitors) monitors.toggleSplit(); });
  $('gatherBtn').addEventListener('click', () => gatherWindows(''));
  $('monitorsBtn').addEventListener('click', () => { if (monitors) monitors.showDialog(); });

  render();
  connect();
}

if (typeof document !== 'undefined' && typeof window !== 'undefined') {
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', initViewer); else initViewer();
}

if (typeof module !== 'undefined' && module.exports) {
  module.exports = {
    parseBinaryMessage, solidColor, rectMimeType, backoffDelay, errorCode, friendlyError,
    KEY_TABLE, codeToKey, keyEvent, isControlToggle, isMetaCode,
    buttonName, mapPoint, wheelToNotchUnits, wheelDelta, drainWheel,
    clampZoom, formatZoom, parseZoomText, fitScale, nextZoomStep, formatRate,
    splitAdts, adtsAudioSpecificConfig, scheduleAudio, floatToInt16, micMessage, createMicEncoder
  };
}
