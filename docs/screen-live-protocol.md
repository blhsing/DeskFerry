# DeskFerry live screen protocol (screen protocol 2)

This document specifies the live screen session that runs inside the relay's
`screen` service. The relays only pair and pipe the bytes; everything below is
end-to-end between a Home client (viewer or agent) and the Work agent's screen
helper. The Go implementation is `internal/screenview` (`live_*.go`). A
program on the Work PC itself can run the same session over a local pipe
instead of a relay; see *Local transport*.

The session's byte stream is carried like RDP's: Home clients ask the relay
for a resumable session with heartbeats (`X-DeskFerry-Resumable`,
`X-DeskFerry-Heartbeat`), so when a proxy or relay drops the WebSocket both
sides resume the same session over a new one and replay what the other side
has not acknowledged. Everything below sees one unbroken stream. Home apps
give a screen session 30 seconds to resume (RDP gets five minutes), since a
new session only costs a full redraw; the Work agent uses the same window, so
its sharing banner does not outlast a viewer that is gone. Stopping or closing
a viewer ends the session explicitly (a normal close marked `session closed`),
so the Work PC ends it at once instead of waiting to resume. Only when resuming fails (for example
after the Work PC's DeskFerry restarted) does the session end;
the Windows, macOS and Android viewers then open a new session, waiting 2, 4,
8, 16 and then 30 seconds between attempts until the user stops the view.

## Compatibility and negotiation

1. The Home client sends one JSON line (UTF-8, terminated by `\n`), the
   *request*. A live request keeps the legacy fields so an older Work agent
   still answers with the legacy tile-delta stream:

   ```json
   {"mode":"stream","interval_ms":250,"tile_size":64,
    "protocol":2,"client":"viewer","name":"HOME-PC",
    "client_hello":"<base64url, no padding>"}
   ```

   `client` is `viewer` or `agent`. `name` is shown on the Work PC's sharing
   banner. An optional `features` array lists extra rect encodings the client
   draws; `"scaled-jpeg"` allows encoding `3` and `"h264"` allows encoding `4`;
   `"audio"` says the client plays audio records (see Audio); `"clipboard_sync"`
   says it can open the clipboard channel (see Clipboard sync). An optional
   `user` is the viewing person's name as their OS registers it, shown on the
   banner instead of "A person". An optional `min_fps` (0 to
   120, default 30) sets the frame rate compression aims for; `0` asks for
   lossless rects only.

2. The Work side answers with a *legacy-framed* message: a 4-byte big-endian
   length, then that many bytes of JSON metadata (the same framing as legacy
   `full`/`delta` frames, with no payload rectangles).
   - An older Work agent answers `{"type":"full",...}` followed by legacy
     deltas. The client then shows the legacy stream read-only.
   - A protocol 2 Work agent answers:

     ```json
     {"type":"hello","live":{"server_hello":"<base64url>","version":"0.15.0",
      "width":1920,"height":1080,"control_allowed":true,
      "capabilities":["control","clipboard","ui","sas","settle","cursor"]}}
     ```

   - On failure it answers `{"type":"error","error":"<code>: <message>"}`.

3. After `hello`, both directions carry only *secure records* (below). The
   client's first record must be `finish`. The Work side sends nothing else
   until it has verified `finish`.

## Keys and handshake

The pre-shared key is derived from the room proof, the credential every Home
app already saves for a room (the Work agent computes the same proof from its
stored room password), so viewers and agents never ask for anything extra:

```
proof = base64url(SHA-256("DeskFerry room credential v1\x00" + lower(trim(room)) + "\x00" + password))
PSK   = HKDF-SHA256(secret = UTF-8 proof,
                    salt   = "DeskFerry screen key v2\x00",
                    info   = "DeskFerry live screen PSK", length 32)
```

The relays see the proof when they pair a room, so they could derive the PSK
too. The encryption therefore keeps the screen and input private from anyone
who cannot authenticate to the room, such as other relay users and anyone
reading traffic to the HTTPS relay, but not from a relay operator or from
someone who can read the plain-HTTP traffic to the OCI relay.

ECDH uses P-256 with uncompressed points (65 bytes, `0x04 || X || Y`).

```
client_hello = C_pub(65) || C_nonce(32)                         97 bytes
server_hello = S_pub(65) || S_nonce(32) || S_mac(32)           129 bytes
TH     = SHA-256("DeskFerry live v2\x00" || client_hello || S_pub || S_nonce)
S_mac  = HMAC-SHA256(PSK, "server finished\x00" || TH)
C_mac  = HMAC-SHA256(PSK, "client finished\x00" || TH)
Z      = ECDH(C_priv, S_pub) = ECDH(S_priv, C_pub)              32 bytes
PRK    = HKDF-Extract(SHA-256, salt = TH, ikm = Z || PSK)
K_c2s  = HKDF-Expand(PRK, "DeskFerry c2s", 32)
K_s2c  = HKDF-Expand(PRK, "DeskFerry s2c", 32)
```

The client must verify `S_mac` before using the keys; a mismatch means the
room password differs, or one side runs DeskFerry 0.15.0 or 0.15.1, which
derived the key from the password itself (report `room password mismatch`).

## Secure records

```
record = length(4, big-endian) || AES-256-GCM(key, nonce, plaintext, aad = empty)
nonce  = 0x00000000 || sequence(8, big-endian)
```

Each direction has its own key and its own sequence, starting at 0 and
increasing by one per record. `length` counts the ciphertext including the
16-byte tag and must not exceed 2 MiB. Plaintext is `type(1) || payload` and
never exceeds 1 MiB. Any authentication failure ends the session.

All integers are big-endian and unsigned unless marked signed.

### Client to Work

| Type | Name | Payload |
|---|---|---|
| `0x01` | finish | `C_mac(32)` |
| `0x02` | ack | `seq(8)` of a completed frame |
| `0x15` | mic | 16-bit little-endian mono PCM at 16000 Hz, at most 32000 bytes; accepted only while control is active and the microphone is on (see `mic`), otherwise dropped |
| `0x20` | command | UTF-8 JSON command (below) |
| `0x7E` | ping | any bytes (echoed in pong) |
| `0x7F` | pong | echo of a ping payload |

### Work to client

| Type | Name | Payload |
|---|---|---|
| `0x10` | frame start | `seq(8) width(4) height(4) flags(1)`; flag `1` = keyframe (client resets its framebuffer to black at this size) |
| `0x11` | rects | `count(2)` then per rect `x(2) y(2) w(2) h(2) enc(1) len(4) data(len)` |
| `0x12` | frame end | `seq(8) flags(1)`; flag `1` = lossless (no lossy pixels remain), `2` = settled (no change pending) |
| `0x14` | audio | one or more ADTS AAC-LC frames of the Work PC's sound, 48000 Hz stereo, 128 kbit/s; sent to clients that listed `"audio"` in `features` but no `audio_codecs`, until they turn it off |
| `0x17` | tagged audio | adaptive audio for clients that listed `audio_codecs`: `tag(1) stream(2) stamp(8) data` (see Adaptive audio) |
| `0x13` | cursor | `x(4, signed) y(4, signed) visible(1) shape_id(4) hot_x(2) hot_y(2) png_len(4) png` ; `png_len` is 0 when the shape is unchanged |
| `0x20` | message | UTF-8 JSON message (below) |
| `0x7E` | ping | any bytes |
| `0x7F` | pong | echo |

Rect encodings: `0` solid (`data` = R,G,B,A), `1` PNG, `2` JPEG, `3` JPEG at
reduced resolution (only when the client listed `"scaled-jpeg"`): the image is
smaller than the rect and the client stretches it to the rect. `4` is one
access unit of an H.264 stream (only when the client listed `"h264"` and the
Work side offers `h264` in its hello capabilities): `data` is one flags byte
(`1` = a new stream starts with this unit, so the client opens a new decoder)
followed by Annex B NAL units (start codes, SPS/PPS before each IDR,
Constrained Baseline profile, no B-frames). The coded picture is the rect
rounded up to multiples of 16 pixels; the client draws its top-left `w x h`
at the rect. A stream covers one rect until a unit with the start flag
begins the next stream. A client that cannot decode a unit (or missed the
stream start) skips the stream's units; the area is refined losslessly once
it stops changing, and the client may also send `refresh` with `keyframe`. Rects of one
frame are drawn in order; a client may draw them as they arrive but should
present the frame at `frame end`. The client acks each frame after it has drawn
it; the Work side uses acks for flow control, so a client that never acks
stops receiving frames. Coordinates are framebuffer pixels of the shared
area: every monitor of the Work PC by default (their bounding box in the
Windows virtual screen, arranged as in its display settings, with any gap
black), or the one monitor chosen with `display`; the area's top-left corner
is (0,0). Input, the cursor, UI node rectangles and the caret all use this
space, so a click at (x,y) lands where (x,y) is drawn. When the area changes
(another monitor chosen, or monitors added, removed or rearranged), the next
frame is a keyframe of the new size. Before 0.20.0 the area was the primary
monitor only.

### Monitors

The hello of a Work PC with the `displays` capability lists its monitors and
the shared one:
`"displays":[{"id":"\\\\.\\DISPLAY1","name":"Display 1","x":0,"y":0,"width":1920,"height":1080,"primary":true},...],"display":"all"`.
Positions and sizes are physical pixels of the Windows virtual screen; the
main monitor comes first, then left to right. Status messages carry the same
two fields and change when monitors are added, removed or chosen. Every
session starts with `"all"`; viewers send `display` for a remembered choice.

### Privacy screen

A Work PC whose hello lists `privacy` can hide itself from people near it while
a session works on it. With `privacy` on, the capture helper covers every
monitor with a black, click-through window that Windows leaves out of screen
capture (`SetWindowDisplayAffinity` with `WDA_EXCLUDEFROMCAPTURE`, Windows 10
version 2004 or later; older Windows answer `unsupported`), so the session's
frames still show the desktop underneath, and it mutes the default output,
which leaves loopback capture, and so the session's sound, untouched; a new
default output is muted too. The sharing banner stays above the black windows
and adds "Privacy screen" to its text. The privacy screen ends with its
session. Speaker muting is shared by every session through
`%ProgramData%\DeskFerry\privacy-audio.json` under the named mutex
`Global\DeskFerryPrivacyAudio`: the last session to let go unmutes the outputs
DeskFerry muted, and the Work service (when a helper exits) and each new
helper unmute what a crashed helper left muted. The lock, sign-in and UAC
screens run on their own desktop and are not covered.

### Gathering windows and matching resolutions

A Work PC that allows remote control lists `gather_windows` and
`match_displays`.

`gather_windows` moves every window Alt+Tab would show from the other monitors
to `display`, back to front so they keep their order. A window that fits keeps
its size and its relative place in the work area; a larger one shrinks when it
can be resized, else its top-left corner stays visible. Maximized windows are
maximized there, minimized ones stay minimized and open there, and borderless
full-screen windows fill the monitor. Programs rescale themselves for a monitor
with another scaling, so a window that no longer fits is fitted once more.
`failed` counts windows that stayed, such as ones not responding.

`match_displays` gives each monitor in `targets` the resolution asked for
(`match` is `exact`), else the largest it offers of the same shape, within one
percent, that fits in it and is at least 800x600 (`same_shape`), else leaves it
as it is (`none`); `failed` carries Windows' reason in `error`. Only modes the
monitor and its graphics driver offer are used, at the monitor's own refresh
rate where possible. Every request replaces the one before: monitors it no
longer names get their own resolution back, and one without `targets` restores
all. The change is made with `CDS_FULLSCREEN`, so it is never saved as the Work
PC's setting and Windows takes it back even when the capture helper is killed.
It also ends with control and with the session, so a viewer asks again after
taking control. One session at a time can match (`in_use` otherwise).

### Viewing loops

The hello also carries the Work PC's computer name, `"host":"M50-BEN_HSING"`
(older Work PCs leave it out). The Windows Screen Viewer tags each of its
picture windows with that name: the window property `DeskFerryViewerOf` holds
a global atom with the lower-case name, and `DeskFerryViewerCanvas` the handle
of the window the picture is drawn in. When a PC views a Work PC that is
viewing it back, the Work PC's capture helper finds its own viewer windows
tagged with the name of the viewing PC (the `name` in the client's request)
and sends a copy of each frame with the visible part of their pictures
blacked out and a note in the middle, so the two pictures do not nest
without end. Windows covering such a viewer stay visible; other sessions are
unaffected. Loops through three or more PCs are not detected.

## JSON commands (client to Work)

Every command has `cmd` and an optional numeric `id`. A command with an `id`
gets exactly one `reply` message.

| `cmd` | Fields | Result |
|---|---|---|
| `control` | `enable` (bool), `yield_to_human` (bool) | `{"control_active":bool}` |
| `input` | `events` (array, below) | `{"human_active":bool}` |
| `refresh` | `keyframe` (bool) | sends lossless refinement now, or a full keyframe |
| `settle` | `quiet_ms` (default 400), `timeout_ms` (default 5000) | `{"seq":n,"settled":bool,"changed":[[x,y,w,h],...]}` — replied after the frame `seq` that contains every change so far |
| `status` | | status object (below) |
| `clipboard_get` | | `{"text":"..."}`; needs control (`control_not_enabled` otherwise) |
| `clipboard_set` | `text` | `{}`; needs control |
| `ui_tree` | `depth` (default 6), `max_nodes` (default 400), `scope` (`foreground`/`focused`/`desktop`), `window` (optional, as below) | `{"nodes":[...]}` |
| `ui_find` | `text`, `max` (default 20), `window` (optional) | `{"nodes":[...]}` |
| `list_windows` | | `{"windows":[{"id":"0x1A2B","title","app":"claude.exe","pid","rect":[x,y,w,h],"minimized","foreground"},...]}`, front first, as Alt+Tab lists them. Needs `ui_actions` |
| `activate_window` | `window`: an `id`, an app name (with or without `.exe`), or text in a title | `{"window":{...}}` once it is in front; needs control and `ui_actions` |
| `close_window` | `window` | `{"window":{...}}`; asks it to close, as its close button does; needs control and `ui_actions` |
| `gather_windows` | `display` (a monitor `id`) | `{"display","moved","failed"}`: moves the windows on the other monitors to it (below). Needs control and `gather_windows` |
| `match_displays` | `targets` `[{"display","width","height"},...]`, none to restore | `{"displays":[{"display","width","height","match","error"},...]}`: monitors' resolutions while control lasts (below). Needs control and `match_displays` |
| `ui_invoke`, `ui_set_value`, `ui_toggle`, `ui_select`, `ui_expand`, `ui_focus` | `element` `{"ref"\|"automation_id","name","role","window"}`; `value` for `ui_set_value`; `state` (`on`/`off`, or `collapse`) | `{"element":{node}}` after the action; needs control and `ui_actions`. Errors: `not_found`, `unsupported` (the element lacks the pattern) |
| `ui_text` | `element`, `max_nodes` (characters, default and at most 200000) | `{"element":{node},"text":"...","truncated":bool}`: a document's whole text (TextPattern), else its value or name. Needs `ui_actions` |
| `app_automation` | `script` (Windows PowerShell 5.1), `timeout_ms` (default 60000, at most 600000) | `{"output","errors","exit_code","duration_ms","timed_out","truncated"}`; output and errors are capped at 1 MB each. Needs control and `app_automation` |
| `privacy` | `enable` (bool) | `{"privacy":bool}`: the privacy screen (below) on or off; status `privacy` follows it. Needs the `privacy` capability, which a Work PC lists only when it allows remote control |
| `sas` | | sends Ctrl+Alt+Del (secure attention sequence) |
| `display` | `display` (a monitor `id`, or `all`) | `{"display":"..."}`, the area now shared; an unknown id shares every monitor. Needs the `displays` capability |
| `caret` | | `{"rect":[x,y,w,h],"source":"win32"\|"uia"\|"focus"}` or `{"rect":null}`: the text cursor in framebuffer pixels, from the foreground program's caret, else UI Automation, else the focused control. Needs the `caret` capability |
| `audio` | `enable` (bool) | `{"audio":bool}`; turns the Work PC's sound on or off for this session (it starts on when the client listed `"audio"`) |
| `mic` | `enable` (bool) | `{"mic":bool}`; while control is active, opens the Work PC's virtual microphone for `mic` records. Ending control ends it. Errors: `control_not_enabled`, `unsupported` (no virtual microphone) |
| `quality` | `max_fps` (1-120), `min_fps` (0-120; 0 = lossless only), `jpeg_quality` (0 = adaptive, else 20-95) | `{}` |

UI nodes: `{"name","role","value","automation_id","class","enabled","focused",
"rect":[x,y,w,h],"depth","ref"}` with `rect` in framebuffer pixels. `ref` is
the element's UI Automation runtime id, which names it for element actions
while it exists.

### Windows, element actions and app automation

A Work PC whose hello lists `ui_actions` answers the window commands and the
element actions; one listing `app_automation` runs scripts. The capture helper
answers UI Automation requests through one PowerShell process kept open for
the session (requests are JSON data, never script text), with the client-side
providers registered so classic Win32 controls show their real roles and
patterns; an edit box without a value pattern takes `ui_set_value` through
`WM_SETTEXT`. `activate_window` taps Alt and briefly shares the foreground
window's input state, as Windows requires before a background program may
bring a window to the front.

`app_automation` runs its script in a new Windows PowerShell process in a
single-threaded apartment, as the session's signed-in user with that user's
own (not elevated) token even when the helper runs as LocalSystem, so it can
drive running applications through their COM object models
(`[Runtime.InteropServices.Marshal]::GetActiveObject('Excel.Application')`)
and no more. While a script runs the sharing banner adds "Running app
automation"; every script, its result and its run time are written to the
Work PC's helper log. A script past its time limit is stopped.

### Input events

Input is accepted only while control is enabled for this session and allowed
by the Work PC's settings.

| `t` | Fields |
|---|---|
| `move` | `x`, `y` |
| `button` | `b` (`left`/`right`/`middle`/`x1`/`x2`), `down` (bool), optional `x`, `y` |
| `wheel` | `dx`, `dy` (in 1/120 notches; positive `dy` scrolls up), optional `x`, `y` |
| `key` | `vk` (Windows virtual-key code), optional `scan`, `ext` (bool), `down` (bool) |
| `char_key` | `c` (one character), `down` (bool): the Work side resolves the key and Shift state for its keyboard layout |
| `text` | `s` (string): typed as Unicode characters regardless of layout |
| `release_all` | releases every key and button this session holds |

Web and Android clients map their key codes to Windows virtual-key codes.

## JSON messages (Work to client)

- `{"type":"reply","id":n,"ok":true,"result":{...}}` or
  `{"type":"reply","id":n,"ok":false,"error":"<code>: <message>"}`. Codes:
  `control_not_allowed`, `control_not_enabled`, `human_active`,
  `screen_locked`, `timeout`, `unsupported`, `failed`, `bad_request`.
- `{"type":"status", ...}` is pushed when it changes and returned by `status`:
  `width`, `height`, `control_allowed`, `control_active`, `yield_to_human`,
  `human_input_ms_ago` (-1 if none seen), `desktop` (input desktop name, for
  example `Default` or `Winlogon`), `locked` (bool), `foreground_title`,
  `cursor` (`[x,y]`), `capture` (`dxgi`/`gdi`), `viewers` (sessions sharing the
  screen).
- `{"type":"ended","reason":"stopped_at_work_pc"}` is sent just before the Work
  PC ends the session on purpose: the person at the Work PC selected Stop
  sharing on the banner. The Work PC waits up to 2 seconds for it to be written,
  then closes. A viewer that receives `ended` must not reconnect on its own; it
  shows the reason and waits for its user to start again. Viewers keep
  reconnecting after any other close, which they treat as a dropped connection.
  Viewers older than 0.17.0 ignore the message and reconnect.

## Audio

The Work PC captures the sound its default output plays (WASAPI loopback) and
encodes it as AAC-LC at 128 kbit/s; when nothing plays, nothing is sent. Its
hello lists the capability `audio` when it can, and `mic` when it has a
virtual microphone: VB-CABLE, which DeskFerry Work Services can install
("Remote microphone"). Mic records are played into VB-CABLE's `CABLE Input`,
so apps on the Work PC hear the viewer from the `CABLE Output` microphone,
and the sharing banner says the microphone comes from the viewer. Viewers
keep a jitter buffer of about 60 ms and drop audio rather than let latency
grow past about 250 ms.

### Adaptive audio

A client that lists the audio formats it decodes in the request's
`audio_codecs` (`"flac"`, `"aac"`) gets adaptive audio: like the screen, the
sound picks its quality from the connection. The ladder, best first:

| Tier | Format | Bitrate |
|---|---|---|
| lossless | FLAC, 48 kHz stereo, 960-sample (20 ms) frames | about 0.3–1.1 Mbit/s, near 0 in silence |
| AAC 256k | AAC-LC, 48 kHz stereo | 256 kbit/s |
| AAC 192k / 160k / 128k / 96k | AAC-LC, 48 kHz stereo | as named |
| AAC 64k | AAC-LC, 32 kHz stereo | 64 kbit/s |
| AAC 32k mono | AAC-LC, 24 kHz mono | 32 kbit/s |

The Work PC starts at AAC 128k (or the nearest tier the client decodes). Every
second it compares the tier with a quarter of the screen's measured delivery
rate: it steps down at once when the tier exceeds that share or audio records
were dropped, and steps up one tier after 10 seconds without trouble when the
next tier needs no more than two thirds of the share. `status` reports the
tier as `audio_tier`.

Tagged audio records (`0x17`) replace `0x14` for such clients:
`tag(1) stream(2) stamp(8) data`, big-endian.

- `stream` numbers the encoder that made the record; it changes with the tier.
- `stamp` is the moment of the Work PC's sound, in 48 kHz frames since audio
  started, of the first sample the record's data decodes to (since 0.19.0;
  before, the start of the PCM that produced it). A stream's first decoded
  sample is its first input frame minus its encoder's delay (none for FLAC
  and Windows' AAC encoder; the 1024-sample priming frame for DeskFerry's AAC
  encoder, 1024, 1536 or 2048 frames at 48 kHz for 48, 32 and 24 kHz), and
  each record advances by the samples it decodes to (960 per FLAC frame, 1024
  at the stream's rate per ADTS frame). Every stream shares this clock, and
  `TestTierStampsMatchTheSound` checks it against Windows' decoders.
- Tags: `1` ADTS AAC-LC frames (rate and channels in each header); `3` a FLAC
  stream's config, `fLaC` plus a STREAMINFO block with the last-metadata flag,
  sent first on each FLAC stream; `4` one FLAC frame.

Switching cannot be heard: when the tier changes, the Work PC starts the new
stream with the last 100 ms of sound (so its codec has warmed up by the
switch point) and keeps the old stream going for 500 ms beside it. Streams
reach the client up to about 80 ms apart (a codec's own delay plus the frames
encoders and decoders wait for), so the client always holds back 90 ms of
decoded sound. It knows the stamp of every decoded sample: from the record's
stamp, counting samples, where the decoder outputs every sample (Windows'
Media Foundation, DeskFerry's FLAC decoder), or from the decoder's output
timestamps, where it may drop a stream's priming (WebCodecs on macOS,
MediaCodec on Android; the record's stamp goes in as the timestamp). As soon
as the new stream has decoded the moment of the first held-back sample (at
least 2048 frames past its first stamp, its codec's priming) and the 20 ms
after it, the client crossfades from the held old sound into the new stream
at exactly that moment (raised cosine) and drops the old stream, in silence
and in steady tones alike. If the old stream stops before that (200 ms of the
new stream arrive without it), the client continues the new stream from its
first ready moment. A record stamped more than 4096 frames past where its
stream's sound ends means records were lost; the client fills the gap with
silence so the stream stays at its stamps. Records of an older stream
arriving after the switch are ignored.
`internal/screenview/live_audio_tiers.go` (`AudioReceiver`) is the reference
implementation; viewers convert every tier to 48 kHz stereo before mixing,
so the output device never changes.

## Clipboard sync

Clipboard sync runs on a **channel of its own** beside the live screen
session — a second relay connection for the `clipboard` service — so a large
copy never holds up the screen. While the viewer is in control and sync is on,
each copy made on either PC goes to the other: text, HTML, RTF, images,
Windows app formats (such as Excel cells) and files, with no size limit.
Everything is copied, passwords included; the markers password managers set
(`ExcludeClipboardContentFromMonitorProcessing`, `CanIncludeInClipboardHistory`)
travel with the copy as ordinary formats, so the other PC keeps it out of its
clipboard history too.

### Opening the channel

1. The client lists `"clipboard_sync"` in the screen request's `features`. A
   Work PC that can sync (with remote control allowed) answers with the
   capability `clipboard_sync` and a `clipboard_token` (32 hex digits) in its
   hello.
2. The client opens a relay connection for the service `clipboard` exactly as
   for `screen` (same room proof; Home clients must require the relay to echo
   `clipboard`, so an older relay cannot map it to RDP). A relay without the
   service fails it; the viewer then says clipboard sync needs a newer relay
   and the screen session is unaffected.
3. On that connection the client sends one line:
   `{"protocol":"deskferry-clipboard/1","token":"<clipboard_token>","client_hello":"<base64url>"}`.
   The Work agent reads the token and connects the channel to that screen
   session's capture helper (on Windows through two local one-way pipes only
   LocalSystem and the helper's account can open); an unknown token closes
   the connection.
4. The helper answers one line, `{"server_hello":"<base64url>"}` or
   `{"error":"<code>: <message>"}`, using the same key exchange as the screen
   session (keys from the room password, a fresh ephemeral key pair). The
   client's first secure record is `finish`, as on the screen channel.
5. Both directions then carry secure records: `0x20` JSON messages, `0x16`
   clipboard data, and `0x7E`/`0x7F` ping/pong. When the channel drops, the
   client opens a new one (2 s, doubling to 30 s) while the screen session
   lasts; a new channel for the session replaces the old one.

### Messages and data

- `{"type":"sync","enable":bool}` (client to Work): turns sync on or off for
  the session, both ways; it starts on. The client sends it again on each new
  channel when sync is off.
- `{"type":"clipboard","clipboard":{"id":7,"items":[...],"files":[...],"omitted":[...]}}`
  (either direction) announces a copy:

  ```json
  {"type":"clipboard","clipboard":{"id":7,
   "items":[{"format":"text/plain","size":12},{"format":"text/html","size":980},
            {"format":"image/png","size":5120},{"format":"windows:Biff12","size":20480}],
   "files":[{"path":"Reports","dir":true,"size":0},{"path":"Reports/q1.xlsx","size":8800}],
   "omitted":["attachments copied from a program such as Outlook (save them as files first)"]}}
  ```

  The data of each item, then of each file that is not a folder, follows in
  that order, concatenated and split across `0x16` records (256 KiB each at
  most) whose first four bytes are the copy's `id` (big-endian). Sizes are
  64-bit; a part may be empty.
- Item formats: `text/plain` (UTF-8), `text/html` (UTF-8, a whole HTML
  document; on Windows the document inside the `HTML Format` clipboard
  format), `text/rtf`, `image/png`, and `windows:<name>` for any other Windows
  clipboard format by name (for example `windows:Biff12`,
  `windows:XML Spreadsheet`, `windows:Csv` from Excel, or
  `windows:CF_ENHMETAFILE`) with its raw bytes. Formats Windows rebuilds from
  others, OLE embedding formats and drag-and-drop helpers are not sent.
- File paths are relative, use `/`, and never contain `..`, `\`, a drive or a
  leading `/`, nor characters or trailing dots and spaces Windows forbids;
  receivers reject others. A folder is listed before what it contains.
- Files stream from disk on the sending side and are written to disk as their
  bytes arrive, into a new folder per copy; items are kept in memory. A
  receiver refuses a copy whose files do not fit on its disk (keeping 64 MiB
  free) with a `failed` message.
- A newer copy replaces an older one still in flight: the sender stops
  sending the older one, and the receiver drops its partial data and folder
  and ignores its remaining records.
- `{"type":"applied","id":7,"summary":"formatted text and 2 files"}` and
  `{"type":"failed","id":7,"error":"<code>: <message>"}` (Work to client)
  report on a copy the client sent. Copies the client receives are not
  acknowledged.
- The Work PC sends copies and accepts them only while the viewer is in
  control with sync on (`failed` with `control_not_enabled` otherwise). Each
  side skips a copy it just received (the clipboard change it caused itself)
  and a copy identical to the last one sent, so a viewer on the same PC does
  not loop.
- Receivers put on their clipboard what their platform supports and ignore the
  rest: the Windows viewer restores every format, including `windows:` ones,
  and files as a file copy; other viewers use the portable formats and files.
- Progress: a transfer that runs longer than one second shows its progress on
  the sending or receiving viewer (for example "Copying 2 files from the Work
  PC: 340 MB of 1.2 GB (28%)") and on the Work PC's sharing banner.

The screen channel keeps `clipboard_get` and `clipboard_set` (text only, for
AI agents and manual use); both need control.

## Flow control and quality

The Work side keeps capturing the latest screen and merges changes while it
waits, so a slow link lowers the frame rate instead of building a queue. It
keeps the unacknowledged bytes within a window derived from the measured
delivery rate and round-trip time.

Compression follows the delivered frame rate, measured against the viewer's
`min_fps` (30 unless the viewer sets it). With `min_fps` 0 every rect is
lossless (solid, PNG) at full resolution and nothing below applies. At full quality, text-like tiles
are lossless and photographic tiles are JPEG at quality 80. A tile is *in
motion* once it has kept changing, with no pause over 300 ms, for 300 ms. Every
second the Work side counts acknowledged frames; while changes have been
waiting for most of that second and fewer than `min_fps` frames arrived, it tries one
step more compression: lower JPEG quality, then tiles in motion as JPEG even
when text-like, then the region in motion as H.264 video (when both sides
support it), then tiles in motion at 1/2, 1/3 and 1/4 resolution. It keeps
a step only if the next second delivers clearly more frames (at least 15% and
one frame more), and otherwise reverts and waits before trying that step again
(10 s, doubling up to 2 minutes). With at least 10% more than `min_fps` frames a
second it tries one step less compression and keeps it if the rate stays at
`min_fps` or more. After 5
calm seconds it returns to full quality. Once the screen is still, it re-sends
every lossy region losslessly at full resolution and marks the frame
`lossless`. `status.compression` names the current level, and `status.perf` summarizes recent frame timings on the Work side.

## Local transport (this PC's own screen)

A program on the Work PC itself, such as `DeskFerry.exe -agent-mcp -local`,
can open a live session without a relay through the Work service's named pipe
`\\.\pipe\DeskFerry-screen` (`internal/localscreen`). The session is the same
end-to-end protocol as above; only the byte stream differs:

1. The client opens the pipe with identification-level impersonation and
   refuses it unless it is served from Windows session 0, where services run,
   so a program in a user's session cannot pose as the Work service.
2. The Work service identifies the client (process, Windows session, user,
   and whether its token is an elevated administrator). It writes one JSON
   line before any live protocol bytes:
   `{"deskferry_local_screen":1,"ok":true}`, or a refusal such as
   `{"deskferry_local_screen":1,"ok":false,"code":"access_denied","error":"..."}`
   followed by closing the pipe. Codes: `screen_view_off` (screen viewing is
   off in Work Services), `access_denied`, `busy` (more than four local
   sessions) and `unavailable` (the capture helper did not start).
3. After `ok`, the client sends the screen request and the session runs
   exactly as over a relay. The Work service launches the capture helper with
   the same preamble as for a relay session (screen key from the room password,
   `control_allowed` from **Allow remote control**), so the handshake below,
   the secure-desktop handling and the sharing banner, which names AI agents,
   behave the same.

Access rules: the pipe's DACL denies network logons and lets only LocalSystem,
Administrators and interactively signed-in users (console or Remote Desktop)
open it, and the pipe rejects remote clients. The Work service then accepts a
client only when it runs in the Windows session whose screen would be shared
(the active console session, else the first other active session), or when it
runs with an elevated administrator token. The client must still know the
room-password-derived screen key: without it the handshake fails, as it does
over a relay. The pipe works offline. If it cannot be created, the Work
service logs that and the relay services are unaffected.

## macOS Home viewer socket

The macOS Home agent runs the live client itself and serves the viewer page.
The page talks to it over one local WebSocket, `api/screen/ws` (relative to
the page, under the control panel's token path). No HTTP polling is used.

Agent to page:

- Text JSON `{"type":"state", ...}` whenever the session changes, with
  `status` (human-readable line), `phase` (`idle`, `connecting`, `live`,
  `legacy`, `error`, `stopped`), `control_allowed`, `control_active`,
  `width`, `height`, `desktop`, `locked`, `foreground_title`, `stats`
  (`fps`, `kbps`, `quality` as numbers), `audio` and `mic` (the Work PC's
  capabilities), `sound` (the page's sound setting), `mic_active`,
  `clipboard_sync` (the Work PC syncs its clipboard), `clipboard_channel`
  (the clipboard connection is open), `clipboard_sync_on` (the page's
  Sync clipboard setting), `audio_tier` (the sound quality playing),
  `audio_qualities` (`"adaptive"` and the tiers the page decodes; empty
  without adaptive audio), `audio_quality` (the page's choice) and
  `destination` (the selected destination's name).
- Text JSON `{"type":"cursor","x","y","visible","hot_x","hot_y","shape_id",
  "shape"}`; `shape` is a `data:image/png;base64,...` URL sent only the first
  time a `shape_id` appears.
- Text JSON `{"type":"error","error"}` for a failed page command; a failed
  `sound`, `mic` or `clipboard_sync` command adds `"for":"sound"`,
  `"for":"mic"` or `"for":"clipboard_sync"`. Clipboard sync reports
  `{"type":"error","for":"clipboard","direction":"in"|"out","summary","error"}`
  for a copy that failed, and `{"type":"error","for":"clipboard_unavailable","error"}`
  once when the clipboard connection cannot be opened.
- Text JSON `{"type":"clipboard_progress","direction":"in"|"out","text"}` while
  a copy that has run for more than a second is in flight, and
  `{"type":"clipboard_copied","direction":"in"|"out","summary","omitted":[...]}`
  when a copy from the Work PC is on the Mac's pasteboard (`in`) or the Work PC
  applied the Mac's copy (`out`). The agent reads and writes the pasteboard
  itself (with `osascript` and AppKit), so this works without the page having
  focus; received files are kept under `~/Library/Caches/DeskFerry/clipboard/`
  until the next copy.
- Binary frame messages, big-endian:
  - `0x01` frame start: `seq(4) width(4) height(4) keyframe(1)`; on a
    keyframe or size change the page resets its canvas to that size.
  - `0x02` rect: `x(2) y(2) w(2) h(2) enc(1) data`; `enc` 0 = solid
    (`data` is R,G,B,A), 1 = PNG, 2 = JPEG.
  - `0x03` frame end: `seq(4) flags(1)` (1 = lossless).
  - `0x04` audio: the Work PC's sound as ADTS AAC frames; dropped rather than
    queued when the page is behind or has sound off.
  - `0x06` tagged audio: one `0x17` record as received
    (`tag stream position data`, see Adaptive audio), dropped like `0x04`.

The page must draw rects in arrival order (decode asynchronously but apply in
sequence) and reply `{"type":"ack","seq":n}` after drawing a frame. The agent
stops forwarding while more than three frames are unacknowledged and then
sends a fresh keyframe once the page catches up.

Page to agent (text JSON): `{"type":"start"}`, `{"type":"stop"}`,
`{"type":"ack","seq"}`, `{"type":"control","enable":bool}`,
`{"type":"input","events":[...]}` (events as in *Input events*),
`{"type":"sas"}`, `{"type":"refresh"}`, `{"type":"sound","enable":bool}`,
`{"type":"mic","enable":bool}`, `{"type":"clipboard_sync","enable":bool}`,
`{"type":"audio_codecs","codecs":[...]}` (sent on every socket open before
`start`: the formats the browser's WebCodecs decodes, from `"flac"` and
`"aac"`; empty keeps the fixed `0x04` stream),
`{"type":"audio_quality","tier":"adaptive"|"<tier name>"}`
(sent on every socket open and when the toggle changes; the agent applies it to
each session); and binary `0x05` followed by microphone PCM
(16-bit little-endian mono, 16000 Hz), forwarded only while the Work PC has
accepted the microphone.

`api/screen/frame.png` still returns the current framebuffer as a PNG for
saving.
