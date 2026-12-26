# Release Notes

## 0.24.4 - 2026-12-26

- The screen viewers (Windows, macOS and Android) now connect by themselves after Remote Desktop closes. The Work PC leaves a session alone for a minute after Remote Desktop disconnects, so opening the viewer right away used to fail with "local service unavailable". The viewer now shows a countdown and connects when the minute is over. This needs 0.24.4 on both the Work PC and the viewer.
- When the Work PC cannot show its screen, the viewer now shows why, for example that nobody is signed in.
- The Work service no longer treats the Windows services session as a desktop it could show, which added a misleading "disconnected at an unknown time" to its log.

## 0.24.3 - 2026-12-26

- Fixed a Windows screen viewer connection failure after Remote Desktop disconnects. The Work agent mistook the console sign-in screen for a new Remote Desktop connection. It can now restore the disconnected desktop after the one-minute wait while still protecting Remote Desktop sign-ins.

## 0.24.2 - 2026-12-25

- Keep the full-screen control bar in reach when monitors change. The Windows viewer placed the picture and the bar only when full screen began, so a monitor switched off or gone to sleep later took the bar with it. Full screen now moves to a monitor that is still there, with the bar at its top centre, and returns when the first monitor does; **Match this PC's resolution** follows. The bar also comes back when dragged off the edge, and the viewer's window when its monitor is gone. The macOS viewer keeps its bar inside a window that shrinks.
- New shortcut in the Windows viewer: **Ctrl+Alt+Shift+F** starts and ends full screen, even while you are in control.

## 0.24.1 - 2026-12-24

- Fix a Work PC refusing every connection with "session offer expired" when its clock runs fast. The Work service compared the relay's deadline for each connection, eight seconds ahead, with the PC's own clock, so a clock more than eight seconds fast shut out everyone, including whoever would have set it right. It now counts the allowed time from when the request arrives. The relay still drops requests answered too late.

## 0.24.0 - 2026-12-24

- Gather windows on the monitor you are viewing. A new **Gather windows** button in the Windows, macOS and Android viewers (and the full-screen bars) moves the windows on the Work PC's other monitors to the one shown, shrinking those that do not fit; maximized and minimized windows stay so. When one picture shows every monitor, it asks which one. It needs control.
- Match the Work PC's resolution to yours in full screen. With **Match this PC's resolution** on in **Monitors** (Windows and macOS viewers, off by default, remembered per destination), each Work PC monitor shown full screen uses the resolution of the monitor showing it while you are in control. A monitor that does not offer it uses its largest resolution of the same shape, or stays as it is, and the viewer says so. The change is never saved on the Work PC and ends with full screen, control or the session, even if DeskFerry is killed.
- **Monitors** can now be opened from the full-screen bar when one Work PC monitor is shown.
- New AI-agent tools `gather_windows` and `match_resolution`. Protocol additions: capabilities and commands `gather_windows` and `match_displays`; older Work PCs show both as unavailable.

## 0.23.4 - 2026-12-21

- Fix the Android Screen Viewer's **Display** choice resetting to All monitors on the next launch. The remembered display was sent before the session was marked live, so it was silently dropped; it is now applied once the session is live (and when a later status lists the monitor). The Android viewer also remembers the zoom (preset, custom or pinch) and the keyboard toggle per destination, reopening the keyboard once control is back.
- Persist all Android settings as they are changed: destination, room, room password, relay services and their order, local RDP/SMB ports, proxy and log retention are saved when you leave the app, switch tabs or destinations, or edit the relay list, instead of only when the tunnel starts or the Screen Viewer opens. The selected tab is remembered across launches, and renaming or deleting a destination moves or forgets its Screen Viewer choices.

## 0.23.3 - 2026-12-10

- Make the Windows Screen Viewer's controls its title bar, as browsers do with their tabs. The window has no caption: drag it by any empty part of the control strip, double-click there to maximize, and use the new minimize, maximize and close buttons at the strip's right end. Resizing from every edge, snapping, the window menu and (on Windows 11) the maximize button's snap layouts keep working. This saves the height of a title bar.
- Choose where screenshots go. An arrow beside the camera button in the Windows, macOS and Android viewers chooses **Copy to clipboard** or **Save as PNG**, remembered per destination; choosing also takes a screenshot there. A copied screenshot is the viewer's own copy, so Sync clipboard does not send it back to the Work PC.
- Fix toolbar labels and the status line turning bold and cut off in the Windows viewer. The frame-rate line disposed the caption font every time it was drawn, about once a second, which deleted the font the labels and status line were using; Windows then drew them in its larger bold default font.
- Fix areas staying blurry after video. When the Work PC streams a moving area as H.264, the viewer repaints the whole streamed rectangle, but only the tiles that had changed were marked as lossy, so still parts inside it were never re-sent losslessly and stayed blurry until they changed. Every tile the stream repaints is now refined once the area is still.
- Remember only your own zoom choice: opening the viewer no longer saves Auto Fit as the destination's zoom.

## 0.23.2 - 2026-12-10

- Remember the Screen Viewer's toggles per destination. The Windows, macOS and Android viewers keep Sound, Sync clipboard, Take control, Microphone, Privacy screen and Full screen as you last set them (Windows also Split monitors and the zoom) and put them back when you next open the viewer: sound and clipboard sync at once, then control, the privacy screen and the microphone when the session is live. Only your own clicks change them; the Work PC ending control or the privacy screen leaves them as they were, and a choice the Work PC does not allow is skipped. Sync clipboard was one setting for every destination; that choice is each destination's starting value. The macOS viewer cannot put back Full screen, which browsers allow only after a click or key press.

## 0.23.1 - 2026-12-09

- Fix the screen frame rate staying low over slow connections. When acknowledgements took a while to come back, the first second after a step to stronger compression still counted frames encoded at the lighter level, so every step looked useless, was undone and was then held off for longer and longer; the picture could stay at a few frames per second. The Work PC now judges a step to stronger compression from its second second, as it already did for video, and the rate climbs as it does on a fast connection.
- Make copied images much smaller to sync. A copied picture travelled as PNG and also in every other format the program put on the clipboard; a screenshot's metafile version alone could be 30 MB, so a 1.7 MB image took 31 MB and arrived long after it was pasted. Copies of the same picture (the metafile, TIFF, and `image/png` and bitmap duplicates) are no longer sent when the copy has a PNG or bitmap; the receiving PC rebuilds the bitmap formats. Office's own drawing formats and GIFs still travel.
- Show clipboard transfers in full screen. A copy that takes more than a second now shows its progress in a note below the Windows Screen Viewer's full-screen bar, where the status line is hidden, then says when it has reached the other PC.

## 0.23.0 - 2026-12-09

- Add a privacy screen. A new **Privacy screen** toggle in the Windows Screen Viewer (toolbar and full-screen bar), the macOS viewer and the Android viewer makes the Work PC's monitors look black and mutes its speakers for people near it, while the viewer still sees the live screen, takes screenshots, controls it and hears its sound. The black windows are left out of screen capture by Windows (Windows 10 version 2004 or later), and muting the speakers leaves the captured sound untouched. The Work PC's sharing banner stays visible above the black and says the privacy screen is on; anyone there can still stop sharing. The privacy screen needs remote control to be allowed and ends with its session; speakers a crashed session left muted are unmuted by the Work service. The lock, sign-in and UAC screens are not covered. Protocol addition: capability and command `privacy`.

## 0.22.1 - 2026-12-09

- Fix installing the remote microphone. Turning on Remote microphone in Work Services ran VB-Audio's `VBCABLE_Setup_x64.exe`, which on some PCs vanished at once ("VB-CABLE setup failed: WaitForSingleObject: The handle is invalid.") and installed nothing. DeskFerry now runs the same verified installer renamed `setup.exe`, which installs silently; removing it works the same way.

## 0.22.0 - 2026-12-09

- Let AI agents work with a Work PC's apps directly instead of reading pixels. New screen tools: `list_windows`, `activate_window` and `close_window` switch to an app by name (such as `claude` or `excel`), title or window id; `ui_invoke`, `ui_set_value`, `ui_toggle`, `ui_select`, `ui_expand` and `ui_focus` press, fill, tick, pick and open controls by the ref that `ui_tree` and `ui_find` now report (or by automation id, name and role), without moving the pointer; `ui_text` reads a document's whole text; and `app_automation` runs a PowerShell script as the Work PC's signed-in user (not elevated) to drive apps through their COM object models, such as Excel, Word and Outlook. App automation needs no setting or confirmation: the Work PC's sharing banner says "Running app automation" while a script runs, and the helper log records each script and its result. Acting tools need remote control, as clicking does. These are protocol additions (capabilities `ui_actions` and `app_automation`); older Work PCs answer that they are unsupported.
- Make UI Automation fast and complete on the Work PC. It now runs in one PowerShell process kept open for the session, so `ui_tree`, `ui_find` and the text-cursor lookup answer in milliseconds instead of starting PowerShell each time (about a second), and it registers Windows' client-side providers, so classic Win32 controls (Notepad's text, status bars, title-bar buttons) show their real roles instead of bare panes.

## 0.21.6 - 2026-12-09

- Stop endless pictures when two PCs view each other. A Work PC now sends its computer name in the screen hello, the Windows Screen Viewer tags its picture windows (main, split and full-screen) with the name of the Work PC they show, and the Work PC's capture helper blacks out its own viewers of the PC that is viewing it, with a note in the middle ("Hidden: this shows …, which is viewing this PC"), instead of sending a picture inside a picture without end. Windows covering such a viewer stay visible; sessions from other PCs and AI agents are unaffected. Loops through three or more PCs still nest.
- Line up several sharing banners side by side. Banners the person at the Work PC has not moved now sit in one row centred at the top of the main screen, in the order they appeared, instead of stacking downwards; when one opens, closes, or is minimized or restored, the others move at once to keep the row centred. A row too wide for the screen continues below, and banners the person dragged stay put with the rows kept clear of them.

## 0.21.5 - 2026-12-09

- Stop the Work PC's screen helper from crashing about every hour. Since 0.20.0 it registered a new Windows callback each time it listed the monitors, and Go allows only about 2000 per process, so the helper died after roughly 67 minutes of sharing (`fatal error: too many callback functions`), ending the screen session and its clipboard channel ("Clipboard sync is unavailable: the Work PC did not open the clipboard channel"). The callback is now registered once. The Windows Screen Viewer's own monitor listing had the same flaw.
- Make a relay test wait for the relay to record a waiting agent; it failed now and then on slow build machines.

## 0.21.4 - 2026-12-09

- Keep the toolbar's labels whole after full screen. A Screen Viewer window whose normal position straddles two monitors with different scaling briefly took the other monitor's scaling when it came back from full screen, and its labels kept that monitor's larger font in boxes sized for this one ("Displa", "Min", "Soun"). The viewer now applies its own scaling again once it is back.
- Centre the picture in Auto Fit: a picture narrower or shorter than the viewer sat at its left or top edge.
- Draw the full-screen bar's grip as two columns of five dots on the buttons' centre line; the "⋮⋮" characters sat a little low.
- Show monitors as "Display 1", "Display 2" and so on, without their resolution, in the Display lists of the Windows, macOS and Android viewers, to save room. The Monitors dialog still shows this PC's monitors with their size.

## 0.21.3 - 2026-12-08

- Centre the full-screen bar's grip dots. They were drawn in a box measured in 1/96 inch, so on high-DPI screens they sat in the grip's top-left part.
- Line up the toolbar's lists with its buttons. walk centred each list on a guessed height, but Windows keeps a list as tall as its font, so the Zoom, Display, Min fps and Sound lists sat a few pixels high (about 3 at 200% scaling). Lists are now centred on their real height, in every DeskFerry window.
- Stop the Screen Viewer from laying its whole window out again every second. The frame-rate figures at the bottom changed width with each update, which repositioned every toolbar control and redrew the toolbar about nine times a second; they are now drawn in place. This is the likely cause of the picture flashing in a window that is not maximized.

## 0.21.2 - 2026-12-08

- Fix full screen and the Monitors choices in the Windows Screen Viewer. The Monitors dialog read its choices after closing, when its lists were already gone, so every OK saved "Nothing" for every monitor; full screen with All monitors then had nowhere to show the Work PC and did nothing. The dialog now saves what you choose, and a saved map that shows nothing on any monitor (as 0.21.0 and 0.21.1 saved) counts as not set, so full screen goes back to the default: the Work PC's main monitor on this PC's main monitor, then in order.
- Keep the Display list open in the Windows Screen Viewer. The viewer refreshed the frame-rate figures and the Display list every second, which closed any open list in the toolbar; both now wait while a list is open.

## 0.21.1 - 2026-12-08

- Paste images from the Android keyboard onto the Work PC. While you are in control, the screen viewer's typing field now accepts images from keyboards (Gboard's clipboard, for example: PNG, JPEG, GIF and WebP) instead of the keyboard saying "DeskFerry Home does not support image pasting here": the image goes to the Work PC's clipboard as a picture over the clipboard channel, and once it is there the viewer presses Ctrl+V, so it lands where you are typing. Without control or a clipboard channel, the viewer says why. Images copied in other Android apps were already synced; only the Android app changes.
- Show one chosen monitor full screen where the viewer is. When **Display** shows one Work PC monitor, **Full screen** in the Windows Screen Viewer and the macOS viewer now fills the local monitor the viewer window is on with that monitor, instead of following the **Monitors** choices, which now apply when Display shows all monitors (the floating bar's Monitors button is greyed out meanwhile).
- Leave H.264 video once the frame rate has room to spare. The Work PC switched back from H.264 to sharper JPEG only when the moving part of the screen shrank or the screen went still, so a session with lasting motion stayed on video even with the frame rate well above the viewer's minimum. It now also tries the next lighter level after five seconds at least 10% above the minimum; if that level cannot keep up, video comes back at once and the next try waits longer (10 seconds, doubling up to 2 minutes). Only the Work PC changes.
- Make the full-screen floating bar draggable. In the Windows Screen Viewer, dragging the bar's grip did nothing and the pointer kept its arrow; the bar now follows the pointer while you hold the grip, the grip shows the move pointer, and it is drawn in the bar's dark colour instead of a light square. The macOS viewer's grip shows the same move pointer.

## 0.21.0 - 2026-12-08

- Show a multi-monitor Work PC in several windows. **Split monitors** in the Windows Screen Viewer and the macOS viewer shows each Work PC monitor in a window of its own (on Windows the main window keeps the first). All windows share one session, so there is still one stream, one sound and one clipboard.
- Show the Work PC full screen across this PC's monitors. **Full screen** now shows each Work PC monitor on the local monitor chosen for it in a new **Monitors** dialog, remembered per destination (by default the Work PC's main monitor on this PC's main monitor, then left to right; with one local monitor, what the window shows). In full screen the toolbar becomes a floating bar of controls that starts at the top centre of the first monitor and can be dragged by its grip, so it no longer takes space from the Work PC's screen; Esc leaves full screen while you are not in control. On the Mac this needs Chrome or Edge with permission to manage windows; other browsers fill the screen the viewer is on.
- Stop taking the Work PC's Windows session back from Remote Desktop. While a screen session was open, the Work service reattached a disconnected Windows session to the console so it could be viewed; but signing in over RDP disconnects the session for a moment first, so DeskFerry pulled it back and the RDP client stayed on "Please wait". The Work service now reattaches a session only after it has been disconnected for a minute and while no other session is connecting or connected over Remote Desktop; a session signed in over RDP is viewed where it is.
- Fix clipboard sync in the Windows Screen Viewer: the viewer closed its clipboard connection right after opening it, so the Work PC saw it end before it started (`clipboard channel refused ... EOF`) and copies never synced, since 0.18.0. The connection now stays open for the session.
- Keep the macOS viewer's settings across restarts: the control panel now reuses its previous local port, so the browser keeps the viewer's remembered sound quality, display, clipboard sync and monitor choices.
- Drop "(main)" from monitor names in the Display lists.

## 0.20.0 - 2026-12-08

- View every monitor of the Work PC. Sessions now share all of its monitors by default, arranged as in its Windows display settings, and a new **Display** list in the Windows Screen Viewer, the macOS Home page and the Android viewer shows all monitors or any one of them, remembered per destination. Clicks, the pointer and AI-agent coordinates follow the shown area, so the mouse reaches every monitor. The list follows monitors being added, removed or rearranged. Windows draws only the main monitor on its lock and sign-in screens, so the others show black there. AI agents get `list_displays` and `select_display`. Older viewers keep seeing the main monitor; a viewer talking to an older Work PC shows no Display list.
- Keep the text cursor in sight on Android. Turning on the keyboard now pans the view so the Work PC's text cursor sits just above it (zooming a fitted, shrunk screen to 100% first), and the view follows the cursor again after Enter, arrow keys and pauses in typing. The Work PC answers a new `caret` command from the foreground program's caret, or through UI Automation for programs that draw their own (Chrome, Edge, Office and modern Windows apps; about a second), or the focused control.

## 0.19.1 - 2026-12-08

- Keep the sharing banner minimized when the viewer switches from viewing to control. The minimized pill turns red, as the full banner does, instead of expanding to the full banner.
- Remember where the person at the Work PC dragged the sharing banner. Later sessions open it in the same place, minimized or not; a place that is no longer on any screen (a monitor was unplugged or the resolution changed) moves to the nearest screen. When several sessions are open at once, the first banner takes that place and the others line up clear of it. The place is kept in `C:\ProgramData\DeskFerry\share-banner.json` beside the minimized state. Only the Work PC changes.

## 0.19.0 - 2026-12-08

- Switch sound qualities by timestamps. Every audio record now carries the moment of the Work PC's sound it decodes to (in 48 kHz frames, after the encoder's own delay), and a new stream starts with the last 100 ms of sound so its codec has warmed up by the switch point. The Windows, macOS and Android viewers know the moment of every decoded sample (macOS and Android from their decoders' timestamps, which also covers decoders that drop a codec's start-up samples) and crossfade at exactly the moment the old stream's held-back sound starts, as soon as the new stream has decoded it. 0.18.3 lined streams up by matching their waveforms, which failed in quiet passages and could pick the wrong cycle of a steady tone, and on GitHub's Windows build its test missed several switches. Now every switch lands on the same sample in silence, in steady tones and in music, usually within about 100 ms instead of 280 ms, with almost no processing. Lost records leave silence in their place instead of shifting the sound. Work PCs and viewers must both run 0.19.0: an older viewer still switches by matching sound, and a newer viewer cannot line up an older Work PC's streams.
- Includes 0.18.3, which was tagged but not published.

## 0.18.3 - 2026-12-08

- Send files copied on the Work PC in Explorer and other programs that hand over clipboard data only when it is asked for. Windows gives such copies to LocalSystem, the account the capture helper runs as, as empty, so they never reached the viewer. While it runs as LocalSystem, the helper now reads and writes the clipboard through a small process it starts as the signed-in user in the same session (`DeskFerry.exe -clipboard-user-helper`), and opens copied files through it too, so files on the user's mapped drives can be sent. If that process cannot start, for example with nobody signed in, the helper uses the clipboard itself as before. Only the Work PC changes.
- Make switches between sound qualities truly seamless. A live test with a tone whose pitch glides between 300 and 900 Hz showed that some switches (for example from lossless to AAC 256k) replayed about 0.1 s of sound or blurred it for up to a second: the qualities reach the viewer with delays up to about 80 ms apart, and the viewer matched the newest old sound, which a slower new stream did not have yet, then cut at a guessed place. Viewers now hold back 90 ms of sound instead of 40 ms, match sound from 100 ms before the newest, wait for the new stream's codec to warm up, and keep playing the old stream while no match is found instead of guessing. The Work PC keeps the old stream for 500 ms instead of 400 ms. Every switch, including lossless to AAC 32k mono and back, now keeps the sound in place to within a fraction of a sample and changes its level by no more than between switches. The Windows, macOS and Android viewers all change; their sound is about 50 ms later than before. New tests: an offline sweep through every switch with Windows' real codecs, replayed through the macOS and Android receivers, and a live sweep check (`TestManualSoundQualitySweep`).

## 0.18.2 - 2026-12-08

- Send text and other copies made on the Work PC to the viewer. The capture helper runs as LocalSystem, and for it Windows stopped listing the clipboard's formats early and handed it nothing unless the reading thread was attached to the desktop in use. The helper now reads and writes the clipboard on a fresh thread attached to the input desktop, and asks for each known format (text, HTML, RTF, images, files, Excel formats and others) directly instead of relying on the list. 0.18.1's change, which let clipboard notices through to the helper, was not the cause; it stays as a safeguard. The helper now also logs why it skips a copy. Only the Work PC and the Windows viewer change.

## 0.18.1 - 2026-12-08

- Send copies made on the Work PC to the viewer. The Work PC's capture helper runs as LocalSystem, and Windows withheld the clipboard-change notices caused by the signed-in user's programs from it, so copies went from the viewer to the Work PC but not back. The helper now lets those notices through and also checks the clipboard's change counter twice a second as a backstop. Only the Work PC needs 0.18.1; viewers and relays are unchanged.

## 0.18.0 - 2026-12-08

- Sync the clipboard both ways while a viewer is in control. Whatever is copied on the Work PC lands on the viewer's clipboard, and whatever is copied on the viewing PC lands on the Work PC's: text, formatted text (HTML and RTF), images, files and folders, and Windows app formats such as Excel cells (`Biff12`, `XML Spreadsheet`, `Csv`) or charts, each restored under its own format on Windows. There is no size limit: files stream from disk to disk in chunks, and a copy that would not fit on the receiving disk is refused with a message. Passwords are copied too; the markers password managers set travel with the copy, so it stays out of clipboard history on the other PC as well. Sync runs on a connection of its own (a new relay service, `clipboard`, which all three relays now pair), so large copies never hold up the screen; a copy that takes more than a second shows its progress in the viewer and on the Work PC's sharing banner, and a newer copy replaces one still in flight. The Windows, macOS and Android viewers replace Send clipboard and Get clipboard with one Sync clipboard switch, on by default and remembered. Nothing is synced without control, and `clipboard_get` now needs control too. Copies a viewer sends are kept on the Work PC under `C:\ProgramData\DeskFerry\clipboard` until the next copy. Older relays cannot carry the clipboard: the viewer says so and the screen keeps working.
- Adapt the Work PC's sound to the connection, as the screen does. The sound moves along a ladder from lossless (FLAC in 20 ms frames) through AAC at 256, 192, 160, 128 and 96 kbit/s at 48 kHz stereo down to AAC at 64 kbit/s (32 kHz) and 32 kbit/s mono (24 kHz). FLAC comes from DeskFerry's own encoder, and AAC at 256 kbit/s and the two low tiers from DeskFerry's own AAC-LC encoder, since Windows' encoder offers only 96 to 192 kbit/s; it uses the AAC Huffman and band tables transcribed in arabian9ts/aac-go (Apache-2.0, see `internal/aacenc/NOTICE.md`), using a quarter of the screen's measured bandwidth: it steps down at once when that share is exceeded or sound is dropped, and up after 10 seconds without trouble. Switching cannot be heard: the Work PC sends the old and new streams side by side for 400 ms, and the viewer lines them up by their sound and crossfades over 20 ms. A new **Sound** list in the viewer chooses Adaptive (the default) or keeps one quality, remembered per destination, and the status bar shows the quality playing. Viewers that list the formats they decode get the new tagged audio records; older viewers keep the fixed AAC 128k stream.
- Send the Work PC's sound ahead of screen updates waiting to go out, so it no longer arrives late while large areas of the screen change.
- Redesign the Windows Screen Viewer's toolbar as one compact row of icon buttons with tooltips, grouped by session, control, media and view; toggles show clearly whether they are on, the Zoom and Min fps lists are just wide enough for their values, and the window title no longer shows the version.

- Let AI agents use every feature of the Windows app. `DeskFerry.exe -agent-mcp` used to serve only the selected destination's screen; it now also serves tools for destinations (`list_destinations`, `select_destination`, `add_destination`, `update_destination`, `remove_destination`), relay proxies (`get_proxy`, `set_proxy`), Windows logins (`save_windows_login`, `forget_windows_login`), relay and Work-agent status (`relay_status`), Remote Desktop (`rdp_start`, `rdp_stop`), TCP forwards (`tcp_forward_open`, `tcp_forward_close`, `local_listeners`), PowerShell on the Work PC with its exit code (`winrm_run`), Work PC files (`work_file_list`, `work_file_read`, `work_file_write`), this PC's Work services (`work_service_status`, `work_service_configure`, `work_service_control`), the SMB network component (`home_network_status`, `home_network_use_destination`, `home_network_configure`) and the RDP decoding policy (`rdp_decoding_status`, `set_rdp_decoding_mode`). Screen tools and most others take a `destination` argument, so one server drives several Work PCs. Tools never return stored passwords; tools that delete, stop, restart or uninstall something require `confirm=true` and carry MCP `destructiveHint`; changes that need administrator rights show the app's UAC prompt and wait for its result. `-agent-json` serves the same tools as JSON lines. The macOS binary keeps the screen tools only.
- Add local mode for AI agents: `DeskFerry.exe -agent-mcp -local` (or `"destination":"local"` on a screen tool) controls this PC's own screen without a relay, through a named pipe that the Work service now serves. It works offline and uses the same capture helper, secure-desktop handling and AI-agent banner as relay sessions, and honours the Work service's screen-view and remote-control settings. Only programs in the Windows session whose screen is shared, or elevated administrators, may connect, and the session still needs the room-password-derived screen key from a saved destination for this PC's room. Work services must be updated to 0.18.0 for local mode; if the pipe cannot be created, the Work service logs it and keeps serving relays.
- Add `screen_close` for agents, which ends the screen session so the Work PC's sharing banner goes away. `clipboard_get` now takes control first, as `clipboard_set` does, because the Work PC hands out its clipboard only while control is active.
- Report the cause of a failed screen connection under its own code (for example `unsupported` or `screen_view_off`) instead of always `work_offline`.
- Apply a destination's own proxy when it is chosen with `-destination` on the command line; the selected destination's proxy was used instead.

## 0.17.0 - 2026-12-08

- Keep a screen session stopped when the person at the Work PC selects Stop sharing on the banner. The Work PC used to close the session as if the connection had dropped, so the viewer reconnected two seconds later and the banner came back. The Work PC now tells the viewer that its user stopped sharing (a new `ended` message) before it closes; the Windows, macOS and Android viewers then stop, say who stopped the session, and wait for their user to select Start. An AI agent connected through `-agent-mcp` or `-agent-json` no longer reconnects either: its later actions fail with `stopped_at_work_pc` until the agent is restarted. Viewers still reconnect after a dropped connection. Both sides need 0.17.0: older viewers still reconnect.
- Name the viewing person on the Work PC's sharing banner, for example "邢本立 on blhsing-px13 can use your mouse and keyboard", instead of "A person". The Windows and macOS viewers send the full name the OS registers for the signed-in user (the account name when none is set) in a new `user` field of the screen request; the banner still says "A person" for viewers that send no name, such as Android and older versions.
- Stop logging a Stop sharing from the banner as "screen capture helper failed: context canceled"; it is a normal end.

## 0.16.0 - 2026-12-07

- Stream the Work PC's sound to the screen viewers. The Work PC captures what it plays (WASAPI loopback of the default output), encodes it as AAC-LC at 48 kHz stereo, and sends it inside the encrypted live session (record `0x14`, feature `audio`). The Windows viewer plays it on the default output and has a Sound on/off button; the macOS Home page and the Android Home app have the same control. Sound is on by default and costs about 128 kbit/s.
- Let a viewer in control speak through the Work PC's microphone. With control on, the viewer's Mic button sends its microphone (16 kHz mono PCM, record `0x15`) to the Work PC, which plays it into VB-CABLE's "CABLE Input", so apps on the Work PC hear it from the "CABLE Output" microphone. The microphone is accepted only while control is active and stops with control, including the banner's Stop control; the sharing banner says the microphone is in use.
- Add a Remote microphone option to Work Services. It downloads the official VB-CABLE driver pack from VB-Audio, checks it against a pinned SHA-256, installs it silently, and keeps the PC's default speaker and microphone; clearing the option removes a copy DeskFerry installed. VB-CABLE is donationware by VB-Audio (www.vb-cable.com); companies need a licence per PC.
- Includes the 0.15.17 fix for the Windows viewer's layout after leaving full screen.

## 0.15.17 - 2026-12-07

- Fix the Windows Screen Viewer after leaving full screen. Its content kept the full-screen size, so the bottom of the Work PC's picture (its taskbar) and the status line fell below the window, Auto Fit seemed not to fit, and a bare strip showed to the right of Save PNG. The viewer now lays itself out at the window's real size after every full-screen change.

## 0.15.16 - 2026-12-02

- Keep a maximized Screen Viewer maximized when the main DeskFerry window is minimized and restored. The viewer belonged to the main window, so Windows hid it along with DeskFerry and brought it back as a smaller window. It is now a window of its own with its own taskbar button, unaffected by minimizing, restoring or hiding DeskFerry, and open viewers close when DeskFerry exits.

## 0.15.15 - 2026-11-27

- Remember a minimized sharing banner. Once the person at the Work PC minimizes it, later sessions open as the compact pill too, until they expand it again; the choice is kept in `C:\ProgramData\DeskFerry\share-banner.json`. The banner still expands when remote control starts, without changing the remembered choice.
- Keep the main DeskFerry window usable while a Screen Viewer is open. The viewer used to disable it until the viewer closed. Each viewer now keeps the destination it was opened for, so choosing another destination in the main window no longer affects it, and opening the viewer again for a destination that already has one brings that window to the front.

## 0.15.14 - 2026-11-27

- Stack the Work PC's sharing banners instead of drawing them on top of each other. With a person and an AI agent connected at once, each session's banner used to sit at the same spot, so one hid the other; banners the user has not dragged now line up from the top of the screen in the order they appeared, and move up when one above them closes.
- Let the sharing banner be minimized to a small pill. A new minimize button on the banner shrinks it to the DeskFerry mark, a marker of who is connected (a circle for a person, a square for an AI agent), and icon buttons for Stop control, Stop sharing and Expand, each named in a tooltip; the pill keeps the banner's colours, so remote control still shows it in red. Every session starts with the full banner, and a minimized banner expands again when remote control starts.

## 0.15.13 - 2026-11-27

- Keep the live screen moving on a laptop whose lid is closed. With the display off, Windows stops delivering frames through Desktop Duplication even though the desktop keeps changing and input still works, so the viewer showed a frozen picture and clicks seemed to do nothing. When Desktop Duplication has been quiet for two seconds, the Work PC now samples the screen through GDI twice a second; if the screen changed without it, capture switches to GDI (up to 15 frames a second) until Desktop Duplication delivers again. The switch is logged and shown as the capture method in the screen status. On a 2880x1800 laptop with its lid closed, the view went from one frame in 70 seconds to about 6 frames a second, and opening the Start menu showed at once.
- Clear the Windows viewer's "lock screen or another secure desktop" message once the Work PC is back on its normal desktop; it used to stay in the status line.

## 0.15.12 - 2026-11-24

- Remove the Work PC's sharing banner as soon as the viewer stops or closes. Stopping a session dropped its connection instead of closing it, so the Work PC took it for a network loss and kept the session, its capture helper and the banner for five minutes while waiting for the viewer to come back. Resumable sessions now close with an explicit "session closed" when they are stopped, on both sides and for every service (also RDP, WinRM and SMB when the Home app quits, and Home sessions when the Work service stops).
- Give screen sessions 30 seconds to resume on the Work side too, so a viewer that crashed or lost its network no longer leaves the banner up for five minutes.

## 0.15.11 - 2026-11-24

- Reconnect the screen viewer within about half a minute when its session cannot resume, such as after the Work PC's DeskFerry restarted. Screen sessions used RDP's five-minute resume window, so the picture stayed frozen for up to five minutes before the viewer opened a new session. Home apps on Windows, macOS and Android now give a screen session 30 seconds to resume; RDP and SMB keep five minutes.

## 0.15.10 - 2026-11-24

- Keep screen sessions running through dropped connections. A proxy or relay cutting the connection used to end the session (`failed to read frame header: EOF`); screen sessions are now resumable like RDP: the Home app and the Work PC reattach the same session over a new connection and replay anything not yet delivered, and heartbeats detect a dead path. On a live session to a Work PC through the relay, a cut connection resumed in under half a second with the picture continuing. Work agents and relays already supported this; only the Home apps changed.
- Reconnect the screen viewer by itself when a session cannot resume (for example after the Work PC restarts), on Windows, macOS and Android alike: after 2, 4, 8, 16 and then every 30 seconds until you stop the view, logging why the session ended. The Android viewer used to give up after two attempts.
- Fix the Windows viewer's Start button doing nothing after a session ended on its own: the first click only stopped the ended session, and Take control and the remote-control banner stayed enabled for it.
- On Android, RDP, SMB and the screen viewer now share one resumable relay stream implementation, and the screen viewer requires the relay to confirm the screen service.

## 0.15.9 - 2026-11-24

- Fix `-update-service` failing, and restoring the old version, when the copy an earlier update left as `DeskFerry.exe.previous` is still open, for example by a desktop app or network service started from that version. The update now moves the running executable to a uniquely named copy in that case, which is deleted at the next restart, and removes such copies left by earlier updates.

## 0.15.8 - 2026-11-24

- Fix the Windows Screen Viewer's pointer turning into a black box over anything that is not black while you have control. The viewer builds a local pointer from the Work PC's pointer shape but gave it an empty mask, so whenever Windows drew it without its transparency every transparent pixel came out black. The pointer now has a real mask and stays transparent around its shape.
- Capture the Work PC's pointer by drawing it the way Windows does, over black and over white, and deriving its colors and transparency from the two, instead of interpreting the pointer's bitmaps. This handles pointers with alpha, masked color and monochrome pointers, including inverting ones such as the text cursor, the same way.

## 0.15.7 - 2026-11-23

- Reach video quickly when a busy screen is opened. Since 0.15.6 the first picture was lossless, which for a 2880x1800 screen saver is several megabytes and kept anything else from arriving for seconds; every compression step tried meanwhile measured 0 frames a second, was judged useless and put on cooldown, so video could take more than a minute to win. The first picture now sends photographic areas as JPEG and refines them losslessly right after (Min fps 0 stays lossless throughout), and a trial during which nothing arrives at either level keeps measuring instead of failing.
- Stop the regular frame-rate dips while video is running. With frame rate above Min fps, the controller used to try JPEG every half minute, judged the trial from frames that were still arriving as video, kept JPEG, and fell to a few frames a second until it returned to video. Lighter levels are now judged only after the stronger level's frames have drained, and from video they are tried only once the moving area has shrunk.

## 0.15.6 - 2026-11-23

- Keep the picture lossless while the frame rate is above Min fps. At full quality the Work PC used to send photographic-looking areas as JPEG whenever they changed, even with plenty of frame rate and bandwidth to spare; full quality is now lossless (PNG-style), and JPEG, then video, are used only when fewer frames than Min fps get through.
- Re-send lossy areas losslessly as soon as each one stops changing. Refinement used to wait until the whole screen had been still for a quarter of a second, so a ticking clock, a spinner or a screen watermark anywhere on screen could keep the rest of the picture lossy indefinitely. Refinement and new changes now take turns, and a video stream whose area has gone still ends so its area can be refined.

## 0.15.5 - 2026-11-23

- Stream large moving areas, such as video or a screen saver, as H.264 video when that keeps the frame rate up. When fewer frames than the viewer's Min fps get through and lower JPEG quality is not enough, the Work PC sends the region that keeps changing as a hardware-encoded H.264 stream (Intel Quick Sync, AMD or NVIDIA through Windows Media Foundation, or Microsoft's software encoder), at a bitrate below the throughput the viewer actually acknowledges, and keeps it only if the frame rate rises; once the area stops changing it is re-sent losslessly as before, and Min fps 0 never uses video. The Windows viewer decodes it with Windows Media Foundation, the macOS viewer with the browser's WebCodecs, and the Android viewer with MediaCodec; older viewers keep receiving tiles. On a simulated 1.5 MB/s link with a 1280x720 area in constant motion, the frame rate rose from about 25 frames a second with JPEG to about 40 with video.
- Keep compression steady while the screen keeps moving. The controller used to treat a screen as calm once compression kept up with it (nothing was waiting any more) and dropped back to full quality, then climbed through the JPEG steps again; it now judges calm from whether the screen is still changing, returns straight to the step that worked when motion resumes, goes straight to video when most of the screen moves, and tries less compression only after five seconds of spare frame rate or once the moving area has shrunk well below what the current step was kept for. A video stream now covers the whole screen when most of it moves and widens instead of restarting for small changes in the moving area. On a 2880x1800 Work PC running a screen saver through the relay, the frame rate rose from 2 or 3 frames a second to a steady 22 to 25.
- Fix video encoders that failed after a while with "media buffer has no memory" or a crash: values the Windows codec returned could be written to a stale copy of the program's stack. A failed stream is now restarted, and the session falls back to tiles only after three failures.
- `-update-service` no longer reports a failure when the update succeeded but the previous executable is still in use by the desktop app; that copy is now deleted at the next restart.
- Track screen motion from what captures actually see, so the Work PC's own pauses (such as starting a video encoder) no longer reset it.
- Speed up the Work PC's per-frame work for large screens: change detection and tile classification now use all processor cores instead of one, and a needless full-frame pass after each capture is gone. Encoding a whole 2880x1800 frame takes about 21 ms instead of about 35 ms on a 12-core PC.
- Send frames from a separate writer, so the Work PC captures and encodes the next frame while the previous one is still being sent, and always allow about three typical frames in flight.
- Stop the compression controller from stalling below the step that would help: when one step does not raise the frame rate, the next attempt tries the step after it, such as reduced resolution, instead of waiting for the failed step to cool down.
- Report the Work PC's frame timings (capture, change detection, encoding, and how often changes wait for the viewer) in the screen status, also shown by agent mode's `screen_status`, to diagnose low frame rates.

## 0.15.4 - 2026-11-23

- Add **Min fps** to the Screen Viewer on Windows, macOS and Android, and `-agent-min-fps` for agent mode: the frame rate below which the Work PC starts compressing changing areas (default 30, remembered per destination). 0 means no lossy compression at all: everything is sent losslessly at full resolution, using only PNG-style lossless compression. A change applies to the running session at once.
- Fix live screen sessions that could stop for good after about 10 seconds. When both sides sent their periodic keep-alive at the same moment, each side's reader could block writing its reply while the other side was blocked writing too, so neither read again; a slow link with full buffers made this more likely. Replies and acknowledgements now go out through a separate writer, so readers never block. 0.15.3 has this bug and is superseded by this release.

## 0.15.3 - 2026-11-23

- Keep the frame rate up when a large area of the screen changes for a long time, such as video or a screen saver. Compression now follows the frame rate that actually reaches the viewer: while changes are waiting and fewer than 30 frames a second arrive, the Work PC tries one step more compression (lower JPEG quality, then moving text areas as JPEG, then moving areas at 1/2, 1/3 or 1/4 resolution, which the viewer scales back up), and keeps the step only if the frame rate measurably rises. With frame rate to spare it steps back toward full quality, and when the screen is still it re-sends everything losslessly at full resolution as before. On a simulated 1.5 MB/s link with the whole 1280x720 screen changing, the frame rate rose from about 4 to about 39 frames a second. Ordinary desktop use, which already reaches 30 frames a second, stays at full quality.
- Show the current compression in the Windows viewer's status bar.
- Reduced-resolution tiles are offered only to viewers that announce them: the Windows, macOS and Android viewers and agent mode from this version. Older viewers keep receiving full-resolution tiles.

## 0.15.2 - 2026-11-23

- Fix the Windows Screen Viewer showing a black screen. Frames arrived, but the viewer drew them with a call the window's paint surface rejected; it now draws them through a GDI bitmap, as before 0.15.0.
- Use the saved room password for live screen sessions on every platform, with no extra prompt. The session key is now derived from the room proof each Home app already saves, so the Windows viewer no longer asks for the room password, destinations saved before 0.15.0 work as they are, and a key typed into 0.15.0's prompt can no longer be lost when settings are saved. Because the relays see the room proof, they could derive this key too; the encryption still keeps the screen private from everyone else. Home apps and Work agents on 0.15.0 or 0.15.1 cannot open live sessions with 0.15.2 until both sides are upgraded.
- Say why a view is read-only: the viewer no longer blames an older Work PC when the destination simply has no room password.

## 0.15.1 - 2026-11-23

- Fix `-agent-mcp` and `-agent-json` through the relays. The agent closed its relay connection as soon as the screen session had opened, so every screenshot and action failed with "no screen image has arrived yet". Tests had used an in-memory connection that did not show this. The viewers were not affected.

## 0.15.0 - 2026-11-23

- Turn the Screen Viewer into a live remote-desktop client. The Work PC now streams its screen continuously at the best frame rate and quality the connection allows: it sends only changed tiles, keeps text lossless, sends photographic areas as JPEG at a quality chosen from the measured bandwidth, re-sends them losslessly as soon as the screen is still, and waits for the viewer's acknowledgements so a slow link lowers the frame rate instead of building a backlog. Desktop Duplication capture is event-driven, and the remote pointer is drawn separately. The Windows, macOS and Android viewers all use it; the interval selector and one-shot capture are gone.
- Add remote control. **Take control** in the Windows viewer (or Ctrl+Alt+Shift+C), the macOS viewer's Control toggle, and the Android viewer's Control button send the mouse and keyboard to the Work PC at any time, shared with the person sitting at it, together with Ctrl+Alt+Del and clipboard exchange. The Work PC owner enables it with the new **Allow remote control** option in Work Services (`-screen-control`); it is off by default. With control on, the Work service allows services to send Ctrl+Alt+Del through the `SoftwareSASGeneration` policy when that policy is not configured.
- Show an always-on-top banner on the Work PC during every screen session, saying who is viewing, whether it is a person or an AI agent, and whether they can control the PC, with **Stop control** and **Stop sharing**. It replaces the console window the capture helper used to open.
- Run the screen helper as LocalSystem in the signed-in user's session where possible, so the lock screen, sign-in screen and UAC prompts can be viewed and controlled. It falls back to the user's identity as before.
- Encrypt live screen sessions end to end between the Home app and the Work PC with a key derived from the room password (P-256 key agreement authenticated by that key, then AES-256-GCM), so the relays cannot read the screen or inject input. Home apps save the new key with the room proof; destinations saved by an older version need the room password once more, which the Windows viewer asks for and checks against the saved proof. The protocol is documented in `docs/screen-live-protocol.md`. Work PCs running an older DeskFerry are shown read-only through the previous screenshot stream.
- Let AI agents read and control a Work PC. `DeskFerry.exe -agent-mcp -destination <name>` (and the macOS binary with the same options) runs a stdio MCP server whose tools follow the computer-use vocabulary (`screenshot`, `zoom`, `left_click`, `type`, `key`, `scroll`, `left_click_drag`, ...) in screenshot-pixel coordinates, wait for the screen to settle after each action and report what changed, and add `ui_tree` and `ui_find` for reading the Windows UI Automation tree, clipboard access and Ctrl+Alt+Del. Agent input pauses while a person uses the Work PC. `-agent-json` offers the same actions as JSON lines for scripts.
- The relays are unchanged; the version number of the Azure and Python relays moved only with the release.

## 0.14.7 - 2026-11-22

- Revert the 0.14.6 change that ended interrupted Remote Desktop sessions when a new one arrived. Closing the old connection to the Remote Desktop server just before the reconnecting client signed in raced with Windows handing the desktop to the new connection, and Windows then disconnected the reconnecting client as if another computer had taken over. The Work service again leaves the old connection open, and the reconnecting client takes over the desktop from it as before.

## 0.14.6 - 2026-11-22

- Reconnect Remote Desktop to the original desktop after an interrupted session gives up. When the Remote Desktop client abandoned an interrupted session and reconnected, the Work service still held the old session's connection to the Remote Desktop server for up to five minutes while it waited to resume. Windows could not hand the reconnecting client its original desktop and started a new logon session instead. The Work service now ends any interrupted Remote Desktop session as soon as a new one arrives, before connecting it to the server; a new connection would displace the old one anyway.

## 0.14.5 - 2026-11-21

- Stop the two sides of an interrupted session from missing each other at the relays. The side that noticed the loss first waited only 3 seconds at the session's relay before moving to the next one, but the other side may notice only when its heartbeat times out (8 seconds for Remote Desktop). The first wait at the session's relay now lasts at least the heartbeat timeout, on Windows and macOS. The Android Home app is unchanged.
- Close the local connection at once when a session cannot resume. A failed stream only half-closed the local connection, and a Remote Desktop server that had not yet received any data kept it open for hours, also holding one of the Work service's session slots.

## 0.14.4 - 2026-11-16

- Stop the optional DeskFerry virtual network adapter from becoming the preferred network interface. Windows gave it an automatic interface metric of 5, ahead of Wi-Fi or Ethernet, so broadcasts and multicast sent without a chosen interface, such as printer, casting, and other LAN discovery, left through the DeskFerry adapter and were dropped. The Home network service now sets the adapter's IPv4 and IPv6 metric to 9999; Work file access is unaffected because the work address is reachable only through the adapter.
- Stop logging an "only SOCKS CONNECT is supported" line for each UDP broadcast or multicast packet Windows sends on the adapter. These UDP flows are still refused, because the bridge carries only TCP port 445.

## 0.14.3 - 2026-11-16

- End a Remote Desktop, WinRM, or other session within seconds when the Work agent accepts it but cannot finish connecting its side to the relay. Through a slow Work-side proxy, the relay could complete the agent's connection while the agent timed out waiting for the answer; the agent then gave up silently, and the relay and Home app kept the session open for the whole five-minute resume window, so each reconnect attempt seemed to hang. The Work agent now reports `session-closed` to the relay when its side fails after accepting, so the Home app sees the failure at once and a new attempt can start.
- Close a resume connection that is still waiting when its session ends with a terminal "unknown resumable session" rejection, in the Azure, Go, and Python relays. The Go relay previously left such a connection open, so the Home app waited on it until its resume window ran out.

## 0.14.2 - 2026-11-16

- Mark a Work agent offline when its host disappears without closing the connection, for example on power loss or a network drop. The Work agent sends a heartbeat every 3 seconds, but the relays never timed out a silent control connection, and the Azure front end kept the half-open socket alive, so the dashboard kept showing the Work agent online and Home apps kept trying to connect to it. The Azure, Go, and Python relays now drop a control connection after 30 seconds without a message, once that agent has sent at least one heartbeat. Agents too old to send heartbeats are unaffected.

## 0.14.1 - 2026-11-15

- Start the Work agent from its Scheduled Task fallback. When the Work service cannot be installed as a Windows service, DeskFerry registers a logon task instead, but the task ran `DeskFerry.exe -console`, which opens the Home app, so the Work agent never started. The task now runs the new `-work-console` mode, which starts the Work agent in the foreground. The task's command line also doubled every backslash in its paths; it now quotes them the Windows way.

## 0.14.0 - 2026-11-14

- Add TCP forwards: reach a host and port on the Work network, such as a database or an SSH server, from a loopback port on the Home PC. The Work PC owner lists the targets Home apps may reach, each under a forward port number, in the new **TCP forwards** card of the Work Services window or with `-tcp-forward forwardPort=host:port` (for example `-tcp-forward 5432=db01:5432`). On the Home PC, the selected destination's new **TCP forwards** card maps a local port on `127.0.0.1` to a Work forward port (for example `15432=5432`); the listeners start with **Connect**. `DeskFerry.exe -console -tcp-forward 15432=5432` does the same for one run. Each forward travels as its own relay service, `tcp-<forward port>`, through the existing relay room, so the relays open no new ports and only the Work PC knows the target. Like WinRM and SMB, TCP forwards require a room password.
- Accept TCP forward services in the Azure, Go, and Python relays. A Home app requires the relay to confirm the requested forward service, so an older relay that would map it to Remote Desktop is skipped instead.

## 0.13.13 - 2026-11-04

- Allow the Work service to read Home settings without blocking atomic replacement, and retry brief Windows sharing locks when saving settings or Windows logins. Persistent errors still leave the previous settings intact.
- Create the DeskFerry Start menu shortcut for Work-only installations as well as Home installations.

## 0.13.12 - 2026-11-04

- Keep the Windows app responsive when Save login cannot reach the Work computer. Saving a login that needs the Work computer (qualifying a local username or changing Remote Desktop security) now checks the Work agent first and gives up within seconds when it is offline, instead of retrying the relay for 90 seconds. Saving a username saves it as entered; a security change reports that the Work computer was not changed. Stopping the tunnel, saving settings, or switching destination while such a command runs now cancels it at once, where the window used to stop responding until the command timed out.

## 0.13.11 - 2026-11-04

- Make mouse clicks work on the Windows app's filled primary buttons, such as Connect / Stop Tunnel in the Home window and the primary actions in the Setup and Work Services windows. The button took mouse capture on press, and the window framework then took it again for the same button, which the button read as a lost press, so it ignored the release. Only Space and Enter activated these buttons. A capture notice for the button itself no longer cancels the press.

## 0.13.10 - 2026-10-24

- Tell a POST/GET streaming client at once when the relay ends its transport. When one side of a session reconnected, the Azure and Go relays aborted the other side's transport to resume both together, but a streaming client only received empty responses until its own heartbeat timed out several seconds later. By then the other side had moved on to the next relay, and the two kept missing each other until the Remote Desktop client gave up. The relays now send a close record on the client's next download, so it resumes within a fraction of a second. The Python relay already did this.
- Wait longer at the room's other relays when the session's relay cannot be reached. A side that cannot reach that relay cannot return to it, so it now waits at least 8 seconds at the other relays (12 seconds per attempt on Android), giving the other side time to give up on the session's relay and follow. Resume diagnostics now name both relays when a session moves.

## 0.13.9 - 2026-10-23

- Move interrupted Android Home sessions to the room's other relays too. When the session's relay cannot be reached, the Android Home app now tries the room's relays in the configured order, as the Windows and macOS apps and the Work service do since 0.13.8. With more than one relay, each attempt allows 4 seconds plus 3 more per round (up to 15) for connecting and for the Work agent to arrive.
- Stop pairing a resume connection that a side has already abandoned. A side that gives up waiting at one relay closes that resume connection and tries the next, but the relay did not notice until it tried to pair it, which cost another full resume round. The Azure, Go, and Python relays now read waiting resume connections continuously, drop one as soon as it closes, and no longer interrupt a working session because of one.

## 0.13.8 - 2026-10-23

- Move an interrupted Remote Desktop, WinRM, or SMB session to another relay of the same room when its relay cannot be reached. A resume previously retried only the relay the session started on, so when one side's path to that relay stayed down longer than the Remote Desktop client's ~16-second reconnect window, the session was lost even though the room's other relay was reachable. The Windows Home app, the Work service, and the macOS Home agent now try the room's relays in the configured order, waiting a bounded and growing time at each for the other side, and every relay rebuilds the session from the two resume attachments. The Android Home app still resumes only through the session's original relay.

## 0.13.7 - 2026-10-19

- Reconnect Remote Desktop sessions sooner after the relay path recovers from a freeze. A resume attempt started while the path was frozen kept waiting for its full 8-second limit after the path came back, and failed attempts also doubled the delay before the next one, so a session could resume a fraction of a second after the Remote Desktop client had already given up. On Windows and macOS, Remote Desktop resume attempts now give up after 4 seconds, returning to 8 seconds after three consecutive timeouts in case a slow proxy needs longer. On every client, an attempt that timed out no longer increases the delay before the next one.

## 0.13.6 - 2026-10-14

- Show the Android Home app's Work agent as Online while it is idle. The app counted only legacy waiting Work sockets and active streams, but protocol v2 Work agents hold control connections and open data sockets on demand, so an idle Work agent always appeared Offline.
- Report a wrong room password in the Android Home app. The relay accepts the connection before checking the room password and then closes it, so the app looked connected but the Work agent appeared Offline and Remote Desktop could not connect. The app now shows "Wrong password" and asks you to re-enter the room password.

## 0.13.5 - 2026-10-12

- Notice a frozen relay path within 8 seconds instead of 15 during Remote Desktop sessions, on Windows, macOS, and Android. The OCI relay's network briefly stops passing traffic for about 11 seconds, roughly once an hour. A side with no data awaiting acknowledgement only noticed through its 15-second heartbeat timeout, after the Remote Desktop client had already reset the connection (about 16 seconds after data stopped). It now notices at 8 seconds and keeps retrying the resume, so the session reattaches as soon as the path recovers. Other services keep the 15-second timeout.

## 0.13.4 - 2026-10-11

- Resume Remote Desktop sessions within seconds after one side abandons a stalled POST/GET streaming transport. That transport is abandoned without a close message, so the relay kept treating it as alive until it expired about five minutes later, never told the other side to resume, and the Remote Desktop client gave up after about 20 seconds. The Azure, Go, and Python relays now treat a resume connection from either side as proof that its previous transport failed, and immediately coordinate both sides to resume.

## 0.13.3 - 2026-10-11

- Stop dropping Remote Desktop sessions that use the POST/GET streaming fallback through a proxy. On that path heartbeats routinely take about 4.7 seconds and data acknowledgements stall briefly for up to about 6 seconds before recovering on their own, but the 5-second Remote Desktop recovery deadline closed the transport first, and the session was often lost while it resumed. Remote Desktop over the streaming fallback now waits 8 seconds, on Windows, macOS, and Android; WebSocket transports keep the 5-second deadline.

## 0.13.2 - 2026-10-10

- Widen the POST/GET streaming fallback's pipelines from three uploads and two waiting GETs to five uploads and four waiting GETs, on Windows, macOS, and Android. Behind a buffering proxy each request holds its slot for about a round trip plus its travel time, so data waited whenever every slot was busy. Through a buffering proxy with a 100 ms round trip, a message every 30 ms now returns in one round trip (p50 102 ms, p99 about 105 ms, down from p50 about 154 ms and p99 about 200 ms), with smaller gains under heavier traffic and no regression.
- Keep enough idle connections for the wider pipelines so they are reused rather than re-authenticated with the proxy.

## 0.13.1 - 2026-10-09

- Keep the screen viewer working while a Remote Desktop window to the Work PC is minimized. The Windows Remote Desktop client stops the remote session from drawing its desktop while minimized, which made screen capture fail. DeskFerry Home on Windows now sets the current user's `RemoteDesktop_SuppressWhenMinimized` to 2 at startup and before it opens Remote Desktop; Remote Desktop windows that were already open apply it after reconnecting.
- When screen capture fails inside a Remote Desktop session, the viewer's error now starts with the likely cause and how to fix it.

## 0.13.0 - 2026-10-09

A redesign of every DeskFerry interface around one shared design system (`docs/design-system.md`): a calm neutral background, white cards, status chips that change colour with state, one primary action per area, sentence-case labels, and consistent spacing and typography.

- **Windows app:** the Home window, Work Services, Setup, and Screen Viewer share a new UI kit (`windows/uikit`). Each window has a header with the app icon and an overall status chip, status tiles, card panels, a painted primary button, and monospace diagnostics. Every window shows the app icon, and the app is now per-monitor DPI aware.
- **macOS Home agent:** the local control panel and screen viewer are now embedded asset files with a two-column layout, a relay list with drag-to-reorder, collapsible WinRM and diagnostics sections, and light and dark themes.
- **Android Home app:** a new platform-only UI kit with cards, status chips, ripple buttons, and styled fields; a status overview with a prominent Start/Stop button; tidier destination and relay cards; a quick-actions list; and a dark screen viewer. Destination deletion now asks for confirmation.
- **Relay dashboard:** the Azure, Go, and Python relays now serve one shared page and icon from `internal/relaydashboard`, replacing three drifting copies. The redesigned page has a live connection chip, status tiles, a responsive rooms table that becomes cards on phones, per-service session tags, room detail pages, and light and dark themes.
- **Release signing:** the Android APK is signed with the original DeskFerry release key again, so it upgrades installations of 0.12.12 and earlier. APKs from 0.12.13 to 0.12.18 were debug-signed and cannot upgrade in place.
- The Python relay and Azure relay report the current release version.

## 0.12.18 - 2026-10-09

- Bring the Android Home agent's POST/GET streaming fallback in line with the Go clients. Uploads are now finite batches instead of one never-ending POST, which buffering proxies such as Skyhigh held for about 1.5 seconds each. Up to three uploads and two waiting GETs overlap once the relay confirms pipelining, finished download batches are re-polled at once, records that arrive out of order are delivered in sequence, and upload connections are opened up front. Through a buffering proxy with a 100 ms round trip, Android's idle round trip dropped from about 1.6 s to 103 ms and its sustained median to about 165 ms.
- Raise the Android HTTP client's per-host request limit and idle connection pool so several fallback sockets' long-poll GETs and pipelined uploads do not queue behind each other.
- Report the Android app version as the current release.

## 0.12.17 - 2026-10-09

- Cut the Azure relay's per-request CPU cost. ASP.NET Core's per-request Information logs (four lines for every HTTP-stream GET and POST) are now filtered to warnings and errors, and the App Service file logger queues lines for one background writer instead of opening the log file on App Service's network storage for every line under a lock that request threads waited on. Locally, relay CPU per ping round trip dropped from 6.97 ms to 0.89 ms, and the round trip itself from 3.34 ms to 0.32 ms.
- Report the Azure relay's version as the current release.

## 0.12.16 - 2026-10-09

- Pipeline downloads on the POST/GET streaming fallback. Once the relay confirms support on a GET (`X-DeskFerry-Stream-Pipeline`), clients keep two GETs waiting, so records produced while one response is in transit leave on the other instead of waiting for the next poll.
- Each waiting pipelined GET carries only records no other response has carried. A relay re-sends records that stay unacknowledged for three seconds, in case their response was lost.
- Older clients and relays keep the single-GET behavior.

## 0.12.15 - 2026-10-09

- Pipeline uploads on the POST/GET streaming fallback. Once the relay confirms support (`X-DeskFerry-Stream-Pipeline`), clients keep up to three finite upload batches in flight, splitting large bursts into 256 KiB batches, so data queued during an upload no longer waits a full round trip for its response. Relays reorder overlapping uploads by sequence. Older relays keep receiving one batch at a time.
- Send upload batches with a known length instead of a streamed body, and pre-open the upload connections so the first data batches skip the proxy authentication round trip.
- Re-send upload batches the relay accepted but did not acknowledge within three seconds, such as one truncated by a proxy.

## 0.12.14 - 2026-10-08

- Cut latency on the POST/GET streaming fallback used through proxies that reject WebSocket upgrades. Clients now re-poll a finished downstream batch immediately instead of waiting out a 250 ms reconnect backoff (which Android let grow to five seconds), and no longer pay an `Expect: 100-continue` round trip on each upload.
- Report the received sequence on each downstream GET (`X-DeskFerry-Stream-Ack`). Updated Azure, OCI, and Python relays apply it, so batches no longer resend records the client already has, and clients skip ack-only POSTs that delayed real upstream data by a round trip.
- Relays answer a parked batch GET when their receive acknowledgement advances, after a 20 ms window that lets an immediate reply share the batch, so senders free their buffers promptly and graceful closes finish without waiting for a timeout.

## 0.12.12 - 2026-10-01

- Hedge direct resumable-session recovery across transports: after a two-second
  WebSocket resume probe, Windows and macOS clients now try the relay's HTTPS
  streaming transport instead of letting one half-open WebSocket handshake
  consume most of the RDP automatic-reconnect window.

## 0.12.11 - 2026-09-28

- Limit each resumable relay dial attempt to eight seconds so a half-open TCP or proxy attempt cannot consume nearly the entire Windows RDP automatic-reconnect window.
- Apply the shorter retry cadence consistently to Windows, macOS, Work, and Android agents while retaining the five-minute logical-session recovery window.

## 0.12.10 - 2026-09-20

- Add negotiated application-level heartbeats to Work-agent control channels so Azure, OCI, and Python relays can promptly replace connections that a proxy keeps open after their data path has stalled.
- Preserve compatibility with older relays by enabling control heartbeats only when the relay advertises support in its protocol-v2 greeting.

## 0.12.9 - 2026-09-19

- Keep the Android CPU awake only while an RDP or SMB bridge is active so its heartbeat and resume workers are not suspended during an ongoing remote session.
- Remove OkHttp's redundant ten-second WebSocket ping deadline on Android; DeskFerry's end-to-end heartbeat remains responsible for detecting a stalled relay path without dropping mobile links after one delayed pong.

## 0.12.8 - 2026-09-19

- Coordinate resumable relay recovery across both endpoints when either transport fails, preventing a stale-but-apparently-connected peer from receiving replay data at an incompatible offset and forcing the underlying RDP session to reconnect.
- Add relay regression coverage for one-sided transport stalls and repeated attachments while the opposite side is recovering.

## 0.12.7 - 2026-09-18

- Replace an RDP relay transport after five seconds without acknowledgement progress, while retaining the ten-second deadline for WinRM and SMB. This preserves enough of the RDP client's reconnect window when a replacement relay attachment is itself delayed.
- Apply the shorter RDP recovery deadline consistently to Windows, macOS, and Android Home agents and Work agents.

## 0.12.6 - 2026-09-17

- Coalesce overlapping Work and Home resume attachments before restarting a relay bridge, preventing replay traffic from briefly crossing mismatched transport generations and terminating the recovered RDP session with a sequence-offset error.
- Apply the overlapping-resume fix consistently to the Azure, Go/OCI, and Python relay implementations, with a regression test covering both sides replacing stalled transports in quick succession.

## 0.12.3 - 2026-09-08

- Preserve the unaffected half of a resumable relay bridge when only the Work or Home transport drops, allowing that endpoint alone to reattach without exposing a relay-generated EOF to the still-connected RDP client.
- Bring the Python relay to the same one-sided resume behavior and diagnostic attachment logging, and make the Go and Python HTTP-stream servers recover stale client sequence state after a relay restart instead of repeatedly rejecting the upload.
- Retire unresponsive protocol-v2 Work control connections after an unanswered offer in the Go and Python relays, matching the Azure relay while leaving their separate active data sessions untouched.
- Show the actual connected RDP relay prominently in Windows Home, separately from connections still establishing. Combine status from all configured relays and recognize idle protocol-v2 work controls.
- Retire an Azure work control connection after an unanswered session offer so later attempts can use a fresh control channel, without deliberately terminating separate active data sessions.
- Recover HTTP-stream clients whose sequence state outlives an Azure restart: deliver an explicit reconnect close at the client's expected sequence instead of repeatedly failing uploads with HTTP 500.
- Reset resumable-session retry backoff as soon as a restarted relay is reachable, so a provisional resume attachment that closes before its peer arrives is retried promptly instead of adding several seconds that can exceed the local RDP client's reconnect tolerance.

## 0.12.2 - 2026-09-08

- Consolidate bursts of Android connectivity callbacks before proactively replacing relay transports, preventing a mobile network handoff from repeatedly canceling new RDP resume and connection attempts. Transport failures continue to trigger immediate recovery.

## 0.12.1 - 2026-09-04

- Preserve the selected Home profile's relay URLs, room proof, SMB alias, and explicit proxy when migrating a legacy Windows network service whose stored settings differ.
- Keep Work Services optional and independent from the selected Home destination: load its own editable installed room, preserve relay bases internally without showing redundant controls, and make the uninstalled state explicit.
- Keep the Work Services window compact, use balanced outer margins, and give the remaining window height to its Activity log without an always-visible scrollbar.
- Remove the redundant Windows Components window and installation-location control; Home SMB/UNC settings remain in the main control panel while setup stays an internal elevated/CLI backend.
- Shorten the main-window button to **Work Services**, state **admin required** on the RDP decoding apply action, and correctly forward debug-build switches when assembling the self-contained Windows payload.
- Make the Work Services Activity pane show a recent tail of the Work service diagnostic log and follow live relay, RDP, WinRM, SMB, and screen-session events across log rotation.

## 0.12.0 - 2026-09-04

- Replace the separate Windows Home, Work agent, Work configurator, Home network, and setup artifacts with one self-contained multi-mode `DeskFerry.exe`.
- Reuse each named Windows connection profile's room, ordered relay bases, and proxy for Home and Work configuration, migrate an existing Work service connection as a **This PC** profile, and preserve DPAPI-protected room credentials.
- Add in-app Work Services and Windows Components controls, per-profile proxy settings, optional WinRM/SMB/screenshot switches, and service-aware actions that offer **Install** only when a service is absent.
- Register the Work and optional Home SMB services against the merged executable, embed the verified Wintun/tun2socks payload, and migrate legacy service paths and files during upgrade.
- Simplify Windows builds and releases to optimized and debug variants of the single executable.

## 0.11.4 - 2026-09-02

- Authenticate HTTPS `POST`/`GET` fallback tunnels through NTLM proxies with the current Windows identity, allowing the Azure relay to remain usable when a gateway permits CONNECT but strips WebSocket upgrades.
- Split the saved proxy capability into “prefer HTTP streams” and “CONNECT unsupported,” and migrate v0.11.3 state without incorrectly bypassing HTTPS relays.
- Classify proxy authentication failures, CONNECT rejections, and WebSocket-upgrade rejections separately in connection logs.

## 0.11.3 - 2026-09-01

- Bound proxy WebSocket/CONNECT probes so a gateway that holds a rejected upgrade cannot consume the HTTP-stream fallback's entire setup budget.
- Persist explicit proxies that have demonstrated a working plain-HTTP `POST`/`GET` fallback, letting later Home connections and process starts skip CONNECT and immediately bypass incompatible HTTPS relays.
- Align the Room password field and Password options checkbox with the other Windows Home connection rows.

## 0.11.2 - 2026-09-01

- Rework the Windows Home connection form as a DPI-safe two-column layout so labels sit beside full-width fields and destination and relay controls no longer clip at display scaling.

## 0.11.1 - 2026-09-01

- Authenticate plain-HTTP fallback requests through NTLM forward proxies with the current Windows identity, including every replacement `POST` and `GET` connection; LocalSystem services securely acquire the credential from a logged-on interactive session instead of presenting the rejected machine account.
- Request replay-safe finite HTTP batches so proxies that buffer endless uploads or downloads release control and data records promptly, while retaining persistent streams for older clients and non-buffering paths.
- Extend the opt-in external compatibility probe and verify protocol-v2 pairing and data transfer through an authenticated Skyhigh Secure Web Gateway that rejects WebSocket `CONNECT`.
- Show the effective proxy URL, selected wire protocol, and relay protocol in Windows Home activity messages without exposing proxy credentials or the unresolved `env` configuration keyword.
- Rebalance the Windows Home destination row so the profile selector stays compact and the adjacent editable destination-name field remains usable.
- Simplify the RDP graphics-decoding row to the mode selector and apply button, and report the applied Windows policy alongside the recommendation instead of in a redundant field.
- Serialize elevated SMB profile reconfiguration requests so rapid destination/save events cannot run overlapping installers and leave the optional network service removed.

## 0.11.0 - 2026-09-01

- Fall back automatically to a pair of persistent HTTP streams when a configured forward proxy rejects the WebSocket `CONNECT` path: a chunked `POST` carries upstream messages and a streaming `GET` carries downstream messages.
- Reconnect either HTTP half independently with sequence acknowledgements, bounded replay buffers, duplicate suppression, and keepalive records; automatically rotate an unacknowledged upload so managed front ends that buffer chunked requests release the batch.
- Preserve control, presence, diagnostic, RDP, WinRM, SMB, screen, and resumable-session messages across proxy timeouts.
- Add the compatible HTTP-stream endpoint to the Azure .NET, OCI Go, and Python relays, and use the fallback from the Windows Work agent plus Windows, macOS, and Android Home clients.
- Keep native WebSockets as the preferred transport and retain `-proxy direct` as the explicit bypass; HTTPS relays still require a proxy capable of `CONNECT`, so a non-CONNECT path must use a configured plain-HTTP relay such as the OCI fallback.

## 0.10.22 - 2026-08-30

- Make the Azure relay notify both endpoints with a service-restart close frame before aborting an interrupted resumable bridge, so the surviving endpoint immediately reattaches instead of remaining unaware behind IIS or an Azure frontend until RDP disconnects.

## 0.10.21 - 2026-08-30

- Add an administrator-applied Windows Home setting for Automatic, Hardware, or Software RDP graphics decoding without interrupting active sessions.
- Recommend software decoding when recent RDP socket-abort disconnects coincide with a display driver more than three years old, while leaving the final policy choice to the user.

## 0.10.20 - 2026-08-29

- Keep Windows MSTSC automatic reconnection trying for the supported maximum of 200 attempts, so a longer Home-network or DNS interruption is less likely to exhaust the generated DeskFerry RDP profile's retry window.

## 0.10.19 - 2026-08-28

- Detect silently blackholed resumable transports after a 5-second idle interval and a 15-second unanswered heartbeat instead of waiting up to roughly a minute before starting transparent reconnection.
- Use the same faster failure detection in the Android Home agent so mobile, Windows, and macOS clients recover on comparable timelines.
- Mark generated Windows loopback RDP profiles as fixed-LAN connections and disable MSTSC network and bandwidth auto-detection, preventing physical-interface changes from being applied to the local `127.0.0.1` tunnel.
- Preflight running-file locks before a Windows Home upgrade removes the optional network service, so an open Home GUI cannot leave file access stopped after a failed executable replacement.

## 0.10.18 - 2026-08-26

- Keep relay sessions resumable when one WebSocket pump fails while the canceled opposite pump concurrently observes a logical-close status, instead of prematurely completing the session and rejecting the reconnecting endpoint.
- Record both pumps' end state and close details for interrupted resumable Azure and Python relay sessions so future transport failures identify the initiating direction.

## 0.10.17 - 2026-08-22

- Reuse a bounded HTTP connection pool for Windows and macOS Home relay-status checks instead of leaving a new idle connection behind after every poll.
- Prevent overlapping Windows Home status checks and close retired pooled connections when proxy settings change or the app exits, avoiding gradual outbound-port exhaustion that can disrupt unrelated RDP traffic.

## 0.10.16 - 2026-08-21

- Acknowledge relay-initiated WebSocket closes as soon as Android receives them, allowing completed RDP sessions and rejected resumes to release their stale loopback connection immediately instead of waiting through repeated 20-second resume attempts.

## 0.10.15 - 2026-08-21

- Deliver relay-to-local Android RDP and SMB data on a dedicated ordered writer so a backgrounded or stalled local client cannot block WebSocket failure callbacks and delay transparent resumption for minutes.
- Bound Android's pending local-delivery buffer and acknowledge resumable data only after it reaches the local client, preserving replay safety without allowing unbounded memory growth.
- Retain short-lived completed-session tombstones in every relay implementation so a finished session is rejected immediately instead of being reconstructed as a phantom session that causes repeated resume timeouts and stuck manual connection attempts.

## 0.10.14 - 2026-08-20

- Explicitly enable MSTSC automatic reconnection in generated Windows Home RDP profiles so a transient tunnel or network interruption does not depend on the user's saved Remote Desktop client preference.
- Encode CLI WinRM worker output and errors as UTF-8 base64 inside its JSON protocol, preventing event logs and other Windows text containing backslashes or control characters from corrupting diagnostic command responses.

## 0.10.13 - 2026-08-19

- Reconstruct authenticated resumable relay sessions after a relay process restart so active RDP, WinRM, and SMB streams can reattach using their endpoint-owned replay buffers instead of failing with `unknown resumable session`.
- Return a retryable response when the Home-side resume reaches a restarted relay before the Work side has restored the protected room, while keeping invalid credentials terminal.
- Keep Android resume deadlines responsive when its local RDP consumer stalls by moving potentially blocking loopback writes out of the resume-state lock.

## 0.10.12 - 2026-08-18

- Add negotiated end-to-end heartbeats to resumable RDP, WinRM, and SMB streams so silently stalled relay paths are replaced automatically without closing the local TCP connection.
- Keep heartbeat framing compatible with rolling upgrades by enabling it only after both Home and Work agents confirm support through the relay.
- Add the same heartbeat and transparent-resume behavior to the Android Home agent.
- Attribute tunnel shutdowns to the first endpoint that actually ended, including orderly EOFs.

## 0.10.11 - 2026-08-13

- Fix passwordless local-account RDP authentication by resolving a bare username such as `Owner` through WinRM and saving it as the Work computer-qualified identity, such as `DESKTOP-G2EEM1V\Owner`.
- Configure the Work computer and generated RDP profile to use classic RDP security for an explicitly passwordless profile, because CredSSP/NLA rejects blank passwords even when Windows permits other blank-password network logons.
- Remove stale domain-password entries before saving loopback RDP credentials, preserve explicitly qualified domain, computer, and UPN usernames, and explain when a passwordless profile has no saved room credential.

## 0.10.10 - 2026-08-12

- Keep resumable RDP sessions alive when a proxy or hosting layer reports a transport interruption as WebSocket close code 1000 without DeskFerry's explicit `session closed` marker.
- Make the shared Work, Windows Home, and macOS Home transport automatically resume after the same normal-code interruption.
- Apply the logical-close distinction consistently to the Azure .NET, OCI Go, and Python relays, and make Azure immediately wake both endpoints by aborting obsolete transports.
- Make the Android Home agent automatically resume an active RDP or SMB stream after the same normal-code transport interruption, while reserving `session closed` for intentional local shutdown.

## 0.10.9 - 2026-08-11

- Retry transient Windows desktop-capture failures caused by RDP attach/detach, unlock, display-mode, and input-desktop transitions before the Work agent returns an error frame.
- Make the Android Screen Viewer automatically rebuild a failed paired screen session with bounded retries, reset partial frame state between attempts, and retain the final Work-side error when recovery is exhausted.

## 0.10.8 - 2026-08-10

- Raise the Work agent's default live-session concurrency limit from 4 to 32 so WinRM can open its supporting connections while RDP, SMB, and screen sessions are active.
- Retain the bounded `DESKFERRY_MAX_SESSIONS` override, which accepts values from 1 through 256.

## 0.10.7 - 2026-08-10

- Allow Windows and macOS Home agents to save and use Windows logins with intentionally blank passwords for WinRM when the Work computer permits blank-password network logons.
- Add an explicit macOS Save Windows Login action so a blank password is distinguishable from keeping an existing Keychain credential.

## 0.10.6 - 2026-08-08

- Changed Work screen sharing to capture the primary display instead of composing the complete virtual desktop, eliminating black secondary-display regions on Windows lock screens for Windows, macOS, and Android Home viewers.
- Fixed the Windows Screen Viewer layout so its toolbar remains compact, Auto Fit receives the full viewport, and large remote screens open maximized while low-resolution screens use a fitted window.
- Kept focus on the Windows Screen Viewer after it opens and after its first captured frame determines the final window size.

## 0.10.5 - 2026-08-08

- Made authenticated Work screen capture recover a logged-on but disconnected Windows session by reattaching it to the physical console, waiting for the interactive desktop, and launching the helper with a fresh user token.
- Added Windows and macOS Home CLI commands for one-shot screenshots and reconstructed screenshot streams using saved destinations, without opening either graphical control panel.
- Fixed Android RDP recovery after mobile/Wi-Fi disruption by bounding each resume handshake and waking the resume worker immediately when Android replaces an obsolete network transport.
- Added Android resume timing tests to the normal APK build and made the Android version prominently visible in the control-panel title.

## 0.10.4 - 2026-08-07

- Fixed direct Work screen capture on RDP and indirect-display desktops by probing every attached DXGI adapter/output and creating each capture device on the adapter that owns the output, including software-backed remote display adapters.
- Fixed `-update-service` precedence so a one-shot LocalSystem service can transactionally upgrade a saturated remote Work agent without being mistaken for the normal agent service.
- Verified Room b end to end through the authenticated DeskFerry `screen` protocol after deployment, with no RDP pixel transport or retained rollback binary.

## 0.10.3 - 2026-08-07

- Fixed Windows Work screen capture on RDP and display drivers that reject GDI desktop copies by binding the capture thread to the active input desktop and falling back to DirectX Desktop Duplication.
- Added automatic DirectX capture reinitialization after RDP reconnects, display-mode changes, lock/unlock transitions, and other desktop switches.
- Expanded Work-side capture errors with the attempted desktop dimensions and Windows failure details so relay-queued logs can distinguish GDI, desktop-binding, and DirectX failures.

## 0.10.2 - 2026-08-07

- Fixed Windows Work screen capture by using a top-down DIB section and retrying without `CAPTUREBLT` for RDP display drivers that reject layered-window capture.
- Kept screen relay sessions open until Home consumes the helper's final image or error frame, preventing a successful helper write from surfacing as a frame-header EOF.
- Added Auto Fit, preset and arbitrary zoom levels, and drag-to-pan to every Home screen viewer; Windows and macOS also support wheel/trackpad zoom, while Android supports native pinch-to-zoom.

## 0.10.1 - 2026-08-07

- Fixed Work screen capture when the interactive user is in an RDP or other active terminal-services session: the service now enumerates active sessions instead of assuming the physical console owns a user token.
- Added Windows and macOS Home command-line WinRM execution with saved destination selection, saved Windows credentials, self-contained temporary relay tunnels, command-file/stdin input, and configurable timeout.
- Added matching macOS Keychain-backed Windows-login fields and WinRM command controls, plus a Windows Home CLI maintenance action for resynchronizing the selected profile to the optional SMB network service.
- Updated agent WebSocket identification, startup records, control surfaces, relay dashboards, health responses, installers, and Android metadata to version 0.10.1.

## 0.10.0 - 2026-08-07

- Added an authenticated, opt-in Work screen service that captures the interactive Windows desktop without opening RDP.
- Added screenshot and periodic-stream viewers to the Windows, macOS, and Android Home agents, with popup/viewer windows, fullscreen display, and PNG saving.
- Made streaming bandwidth-efficient: the Work agent sends one initial PNG and then only changed 64-by-64 image tiles, with empty heartbeats when the screen is unchanged.
- Added a profile-oriented macOS Home control panel with the same relay-base, room, connection, status, and screen-view workflows as the Windows Home app while preserving `-ui=false` command-line operation.
- Added an Android loopback SMB forward on configurable unprivileged port `1445` by default, allowing CX File Explorer to reach Work SMB shares without rooting the phone.
- Extended the Go, Azure .NET, and Python relays with strict `screen` service routing and service confirmation, preventing older relays from silently treating screen requests as RDP.
- Bumped the Android package to version code 1000 under the stable release signing path so it upgrades 0.9.4 and newer installations in place; the SemVer code scheme (`major * 10000 + minor * 100 + patch`) reserves code 10000 for a future 1.0.0 without collision.
- Displayed version 0.10.0 in every Work/Home control surface and recorded it explicitly at each Work/Home agent startup for device and relay-side diagnostics.
- Displayed version 0.10.0 on the Go, Azure .NET, and Python relay web dashboards and exposed it through each relay health response.

## 0.9.5 - 2026-08-06

- Made Android react immediately to mobile/Wi-Fi network loss and handoff by replacing active relay transports instead of waiting for a stale WebSocket failure.
- Reduced Android WebSocket liveness detection to ten seconds and limited concurrent local RDP bridges to two, preventing reconnect probe storms from exhausting Work-agent concurrency before the real desktop reconnect arrives.
- Fixed Android 6 compatibility checks found while validating the recovery build, and made the Android project pass its full debug lint task.

## 0.9.4 - 2026-08-06

- Split Home destination and Work agent pairing settings into one room name plus an ordered list of relay service base URLs.
- Pre-filled new profiles with the Azure primary and OCI fallback relay services while migrating existing full room URLs automatically.
- Added stable repository release signing for Android APKs so future releases can upgrade in place. Because releases through 0.9.3 used unrecoverable ephemeral CI debug keys, upgrading to 0.9.4 requires one final uninstall of the old app.

## 0.9.3 - 2026-08-06

- Added authenticated, acknowledged diagnostic-log uploads from the Windows Work agent and Windows, macOS, and Android Home agents to every configured relay.
- Queued logs generated before relay connectivity in bounded process-local backlogs while preserving the existing retained on-device diagnostic files.
- Added consistent `agent_log` correlation fields across the Azure .NET, OCI Go, and Python relays, including room, component, device instance, and remote address.
- Preserved active Windows Home destination isolation by switching diagnostic upload targets when the selected destination changes.

## 0.9.2 - 2026-08-06

- Made Android close stale local RDP sessions immediately when relay resumption receives a terminal normal-close, unknown-session, or authentication rejection.
- Stopped newly accepted Android RDP sockets from retrying busy or unavailable relay rooms for five minutes, allowing Microsoft Windows App reconnect attempts to fail promptly instead of remaining on **Establishing connection**.

## 0.9.1 - 2026-08-05

- Stopped new local RDP negotiation or retry sockets from forcibly closing an established desktop session in the Windows and macOS Home agents.
- Tracked concurrent local RDP sockets independently while still closing all of them cleanly when a tunnel stops.

## 0.9.0 - 2026-08-05

- Reused one authenticated PowerShell Remoting session for WinRM commands in the Windows Home app, with five-minute idle expiration and teardown on destination, credential, tunnel, and app changes.
- Added per-command elapsed-time and session-reuse diagnostics plus an opt-in live WinRM benchmark.
- Avoided automatically replaying commands after ambiguous session failures, preventing duplicate remote side effects.
- Made the SMB alias a per-destination Home profile setting editable directly in the Home UI, and added elevated selected-profile synchronization for the restricted adapter service and managed hosts entry.
- Removed the redundant Home **Refresh** button because relay and presence status already update automatically.
- Suppressed transient console windows from background credential, WinRM, and elevated network-configuration helpers launched by the Windows Home GUI.

## 0.8.0 - 2026-08-05

- Replaced fixed work-agent data slots with one protocol-v2 control connection per relay and on-demand RDP, WinRM, and SMB session sockets.
- Added bounded pending offers, configurable live-session concurrency, and immediate typed `busy`, `no-agent`, authentication, service, version, and timeout results across the Azure .NET, OCI Go, and Python relays.
- Made Windows, macOS, Android, and the Windows Home network service log every relay attempt and select fallback relays promptly while treating authentication and configuration failures as terminal.
- Made normal completion, unknown-session rejection, and authentication rejection terminal so completed sessions no longer create resume storms or temporary slot starvation.
- Preserved the legacy slot protocol behind dual-protocol relays and the `DESKFERRY_FORCE_LEGACY=1` work-service rollback switch.
- Expanded relay status with control identities, protocol version, active and pending sessions by service, and busy/no-agent rejection counters.
- Made in-place Windows Home upgrades preserve the selected destination's saved room password proof unless a new password is explicitly supplied.

## 0.7.2 - 2026-08-05

- Made the Windows Home app register the selected destination's saved Windows login for the installed SMB alias as well as RDP and WinRM.
- Refresh the alias credential automatically at startup and when a destination is selected or connected, allowing Explorer to authenticate without contacting the work domain controller from the Home PC.
- Remove the alias credential together with the destination login when **Forget Windows Login** is used.
- Read customized SMB aliases from Home installer metadata and keep passwords exclusively in Windows Credential Manager.

## 0.7.1 - 2026-08-05

- Fixed Windows PowerShell stdin adding one or more UTF-8 byte-order marks to room passwords supplied through the command-line configurators.
- Added regression coverage for BOM-prefixed password input in both the Work Agent Configurator and Home installer.
- Prevented apparently successful protected-room setup from storing a credential that Home agents cannot authenticate with.

## 0.7.0 - 2026-08-04

- Added optional room passwords shared by RDP, WinRM, and SMB connections.
- Added WinRM command execution from the Windows Home app using the same saved Windows credentials and destination profiles as RDP.
- Added SMB/UNC access from Windows Home PCs through an optional Wintun virtual adapter. The adapter exposes only the configured synthetic work-host address on TCP port 445; it is not a general-purpose VPN.
- Added the self-contained `DeskFerryHomeSetup.exe` installer. The virtual network adapter component is optional and selected by default.
- Added work-agent configuration for the SMB target and friendly `deskferry-work` server alias, enabling paths such as `\\deskferry-work\sharename`.
- Added SMB service isolation and password enforcement to the Go, Azure .NET, and Python relay implementations.
- Refined the Windows Home interface to fit a 1366 x 768 desktop while keeping connection, WinRM, room details, and activity controls visible.
- Documented OCI deployment through the required HTTP CONNECT proxy and expanded build, installation, security, and troubleshooting guidance.

## 0.6.0 - 2026-07-28

- Added password-protected rooms and WinRM relay support.
- Added shared Windows credential storage for RDP and WinRM.
- Refined Windows Home destination profiles, relay URL management, and compact desktop layout.
