//go:build darwin

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"nhooyr.io/websocket"

	"deskferry/internal/clipdata"
	"deskferry/internal/osuser"
	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
)

// The macOS viewer page talks to this backend over one local WebSocket; see
// "macOS Home viewer socket" in docs/screen-live-protocol.md.

const (
	pageFrameStart  = 0x01
	pageRect        = 0x02
	pageFrameEnd    = 0x03
	maxPageUnacked  = 3
	pageSendBacklog = 4096

	// pageAudio carries ADTS AAC frames of the Work PC's sound to the page.
	pageAudio = 0x04
	// pageMic carries the page's microphone to the agent as 16-bit
	// little-endian mono PCM at screenview.MicRate.
	pageMic = 0x05
	// pageAudioBacklog leaves room in the send queue for frames: sound is
	// dropped, never queued behind a page that has fallen behind.
	pageAudioBacklog = pageSendBacklog / 2
	// pageAudioRecord carries one tagged audio record (adaptive audio) to
	// the page, as the Work PC sent it.
	pageAudioRecord = 0x06
)

type pageMessage struct {
	binary bool
	data   []byte
}

type macScreenSocket struct {
	controller *macUIController
	ws         *websocket.Conn
	send       chan pageMessage
	done       chan struct{}

	mu        sync.Mutex
	client    *screenview.LiveClient
	cancel    context.CancelFunc
	phase     string
	status    string
	unacked   int
	dropping  bool
	dropFrame bool
	needKey   bool
	sentShape map[uint32]bool
	minFPS    int
	// video says the page can decode H.264 (WebCodecs).
	video     bool
	frames    int
	lastBytes uint64
	lastStats time.Time
	stats     map[string]float64
	// soundOff says the page turned the Work PC's sound off; micOn says the
	// Work PC accepted this page's microphone for the current control.
	soundOff bool
	// audioCodecs lists the tier formats the page decodes; empty keeps the
	// fixed AAC stream.
	audioCodecs []string
	// audioQuality is the page's sound quality choice (an AudioTiers name
	// or screenview.AudioQualityAdaptive); sessionAdaptive says the current
	// session uses adaptive audio, where the choice applies.
	audioQuality    string
	sessionAdaptive bool
	// display is the page's Display choice (a monitor ID or
	// screenview.DisplayAll), applied at every session start.
	display string
	micOn   bool
	// clipSyncOff says the page turned clipboard sync off; watchCancel stops
	// the pasteboard watcher running for watchClient's session.
	clipSyncOff bool
	watchCancel context.CancelFunc
	watchClient *screenview.LiveClient
}

func (c *macUIController) serveScreenSocket(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(8 << 20)
	socket := &macScreenSocket{
		controller:   c,
		ws:           ws,
		send:         make(chan pageMessage, pageSendBacklog),
		done:         make(chan struct{}),
		phase:        "idle",
		status:       "Ready",
		sentShape:    make(map[uint32]bool),
		stats:        map[string]float64{},
		minFPS:       screenview.DefaultMinFPS,
		audioQuality: screenview.AudioQualityAdaptive,
		display:      screenview.DisplayAll,
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go socket.writeLoop(ctx)
	go socket.statsLoop(ctx)
	socket.pushState()
	for {
		kind, data, err := ws.Read(ctx)
		if err != nil {
			break
		}
		if kind == websocket.MessageBinary {
			socket.handleBinary(data)
			continue
		}
		var message struct {
			Type   string                  `json:"type"`
			Seq    uint64                  `json:"seq"`
			Enable bool                    `json:"enable"`
			Events []screenview.InputEvent `json:"events"`
			Text   string                  `json:"text"`
			MinFPS *int                    `json:"min_fps"`
			Value  *int                    `json:"value"`
			Video  bool                    `json:"video"`
			Codecs []string                `json:"codecs"`
			Tier   string                  `json:"tier"`
			// Display is a monitor ID, or "all" for "display".
			Display string `json:"display"`
			// Targets are the resolutions "match_displays" asks for.
			Targets []screenview.DisplayTarget `json:"targets"`
		}
		if json.Unmarshal(data, &message) != nil {
			continue
		}
		if message.Type == "start" {
			if message.MinFPS != nil {
				socket.setMinFPS(*message.MinFPS)
			}
			socket.mu.Lock()
			socket.video = message.Video
			socket.mu.Unlock()
		}
		if message.Type == "audio_codecs" {
			socket.setAudioCodecs(message.Codecs)
			continue
		}
		if message.Type == "audio_quality" {
			socket.setAudioQuality(ctx, socket.currentClient(), message.Tier)
			continue
		}
		if message.Type == "display" {
			socket.setDisplay(ctx, socket.currentClient(), message.Display)
			continue
		}
		if message.Type == "gather_windows" {
			go socket.gatherWindows(ctx, socket.currentClient(), message.Display)
			continue
		}
		if message.Type == "match_displays" {
			targets := message.Targets
			go socket.matchDisplays(ctx, socket.currentClient(), targets)
			continue
		}
		if message.Type == "min_fps" && message.Value != nil {
			socket.setMinFPS(*message.Value)
			if client := socket.currentClient(); client != nil && !client.Legacy() {
				go func(value int) {
					callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
					defer cancel()
					if err := client.SetMinFPS(callCtx, value); err != nil {
						socket.fail(err)
					}
				}(*message.Value)
			}
			continue
		}
		socket.handle(ctx, message.Type, message.Seq, message.Enable, message.Events, message.Text)
	}
	socket.stop("stopped", "Screen stopped")
	close(socket.done)
	_ = ws.Close(websocket.StatusNormalClosure, "")
}

func (s *macScreenSocket) setMinFPS(value int) {
	s.mu.Lock()
	s.minFPS = max(0, min(screenview.MaxMinFPS, value))
	s.mu.Unlock()
}

func (s *macScreenSocket) writeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case message := <-s.send:
			kind := websocket.MessageText
			if message.binary {
				kind = websocket.MessageBinary
			}
			writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := s.ws.Write(writeCtx, kind, message.data)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

func (s *macScreenSocket) statsLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.mu.Lock()
			client := s.client
			if client == nil {
				s.mu.Unlock()
				continue
			}
			elapsed := now.Sub(s.lastStats).Seconds()
			received := client.BytesReceived()
			if elapsed > 0 && !s.lastStats.IsZero() {
				s.stats = map[string]float64{
					"fps":  float64(s.frames) / elapsed,
					"kbps": float64(received-s.lastBytes) * 8 / 1000 / elapsed,
				}
			}
			s.frames, s.lastBytes, s.lastStats = 0, received, now
			s.mu.Unlock()
			s.pushState()
		}
	}
}

func (s *macScreenSocket) queue(message pageMessage) {
	select {
	case s.send <- message:
	default:
		// The page fell far behind; resynchronize it with a keyframe.
		s.mu.Lock()
		s.dropping = true
		s.needKey = true
		s.mu.Unlock()
	}
}

func (s *macScreenSocket) queueJSON(value any) {
	data, err := json.Marshal(value)
	if err == nil {
		s.queue(pageMessage{data: data})
	}
}

func (s *macScreenSocket) pushState() {
	destination := s.controller.destinationName()
	s.mu.Lock()
	state := map[string]any{"type": "state", "phase": s.phase, "status": s.status, "stats": s.stats, "destination": destination}
	client := s.client
	s.mu.Unlock()
	controlActive := false
	if client != nil {
		status := client.Status()
		controlActive = status.ControlActive
		state["control_allowed"] = status.ControlAllowed && !client.Legacy()
		state["control_active"] = status.ControlActive
		state["width"], state["height"] = status.Width, status.Height
		state["desktop"], state["locked"], state["foreground_title"] = status.Desktop, status.Locked, status.ForegroundTitle
		state["audio"] = !client.Legacy() && client.HasCapability(screenview.CapabilityAudio)
		state["mic"] = !client.Legacy() && client.HasCapability(screenview.CapabilityMic)
		state["privacy_available"] = !client.Legacy() && client.HasCapability(screenview.CapabilityPrivacy)
		state["privacy"] = status.Privacy
		state["gather_windows"] = !client.Legacy() && client.HasCapability(screenview.CapabilityGatherWindows)
		state["match_displays"] = !client.Legacy() && client.HasCapability(screenview.CapabilityMatchDisplays)
		state["audio_tier"] = status.AudioTier
		state["clipboard_sync"] = !client.Legacy() && client.HasCapability(screenview.CapabilityClipboardSync)
		state["clipboard_channel"] = !client.Legacy() && client.ClipboardAvailable()
		if !client.Legacy() && client.HasCapability(screenview.CapabilityDisplays) {
			displays, shared := client.Displays()
			list := make([]map[string]any, 0, len(displays))
			for _, display := range displays {
				list = append(list, map[string]any{"id": display.ID, "label": screenview.DisplayLabel(display), "name": display.Name,
					"x": display.X, "y": display.Y, "width": display.Width, "height": display.Height, "primary": display.Primary})
			}
			state["displays"], state["display"] = list, shared
		}
	}
	s.updateClipboardWatch(client, controlActive)
	s.mu.Lock()
	state["sound"] = !s.soundOff
	state["audio_qualities"] = audioQualities(s.audioCodecs)
	state["audio_quality"] = s.audioQuality
	state["clipboard_sync_on"] = !s.clipSyncOff
	state["mic_active"] = client != nil && s.client == client && s.micOn
	s.mu.Unlock()
	s.queueJSON(state)
}

func (s *macScreenSocket) setPhase(phase, status string) {
	s.mu.Lock()
	s.phase, s.status = phase, status
	s.mu.Unlock()
	s.pushState()
}

func (s *macScreenSocket) fail(err error) {
	s.queueJSON(map[string]string{"type": "error", "error": err.Error()})
}

// failFor reports a failed page command or background action and names it
// ("sound", "mic", "clipboard_sync" or "clipboard"), so the page can tell
// which control the error belongs to.
func (s *macScreenSocket) failFor(command string, err error) {
	s.queueJSON(map[string]string{"type": "error", "error": err.Error(), "for": command})
}

func (s *macScreenSocket) currentClient() *screenview.LiveClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

func (s *macScreenSocket) handle(ctx context.Context, kind string, seq uint64, enable bool, events []screenview.InputEvent, text string) {
	client := s.currentClient()
	call := func(command screenview.Command, after func(json.RawMessage)) {
		if client == nil {
			s.fail(errors.New("the screen is not connected"))
			return
		}
		go func() {
			callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			raw, err := client.Call(callCtx, command)
			if err != nil {
				s.fail(err)
				return
			}
			if after != nil {
				after(raw)
			}
		}()
	}
	switch kind {
	case "start":
		s.start(ctx)
	case "stop":
		s.stop("stopped", "Screen stopped")
	case "ack":
		s.ack()
	case "control":
		if client == nil {
			s.fail(errors.New("the screen is not connected"))
			return
		}
		go func() {
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := client.SetControl(callCtx, enable, false); err != nil {
				s.fail(err)
			}
			if !enable {
				// The Work PC ends the microphone together with control.
				s.setMicOn(client, false)
			}
			s.pushState()
		}()
	case "input":
		if client != nil && len(events) > 0 {
			if err := client.SendInput(events...); err != nil {
				s.fail(err)
			}
		}
	case "sas":
		call(screenview.Command{Cmd: "sas"}, nil)
	case "refresh":
		call(screenview.Command{Cmd: "refresh", Keyframe: true}, nil)
	case "sound":
		s.setSound(ctx, client, enable)
	case "mic":
		s.setMic(ctx, client, enable)
	case "privacy":
		if client == nil {
			s.failFor("privacy", errors.New("the screen is not connected"))
			return
		}
		go func() {
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if _, err := client.SetPrivacy(callCtx, enable); err != nil {
				s.failFor("privacy", err)
			}
			s.pushState()
		}()
	case "clipboard_sync":
		s.setClipboardSync(ctx, client, enable)
	case "copy_screenshot":
		go s.copyScreenshot(ctx, client)
	}
}

// copyScreenshot puts the Work PC's current screen on the Mac's clipboard
// as PNG. The agent writes it, so clipboard sync knows it as its own copy
// and does not send it back to the Work PC.
func (s *macScreenSocket) copyScreenshot(ctx context.Context, client *screenview.LiveClient) {
	if client == nil {
		s.failFor("copy_screenshot", errors.New("the screen is not connected"))
		return
	}
	frame, _, _ := client.Snapshot()
	if frame == nil {
		s.failFor("copy_screenshot", errors.New("there is no screen image to copy yet"))
		return
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, frame); err != nil {
		s.failFor("copy_screenshot", err)
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data := &clipdata.Data{Items: []clipdata.Item{{Format: clipdata.PNG, Data: encoded.Bytes()}}}
	if err := pasteboard.put(callCtx, data); err != nil {
		s.failFor("copy_screenshot", err)
		return
	}
	s.queueJSON(map[string]string{"type": "screenshot_copied"})
}

func (s *macScreenSocket) start(parent context.Context) {
	s.stop("connecting", "Connecting to the Work screen service")
	s.controller.mu.Lock()
	cfg := s.controller.cfg
	s.controller.mu.Unlock()
	if roomProof(cfg, cfg.primaryRelayAddress()) == "" {
		s.setPhase("error", "Save a room password for this profile before viewing its screen")
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.mu.Lock()
	s.cancel = cancel
	s.unacked, s.dropping, s.needKey = 0, false, false
	s.sentShape = make(map[uint32]bool)
	s.mu.Unlock()
	go s.run(ctx, cfg)
}

// run keeps the screen session open until it is stopped: when a session
// drops on its own and cannot resume, it reconnects with a growing delay.
// When the person at the Work PC stops sharing, it stops instead.
func (s *macScreenSocket) run(ctx context.Context, cfg config) {
	attempt := 0
	reconnecting := false
	for {
		started := time.Now()
		established, reason, endedByWork := s.runSession(ctx, cfg, reconnecting)
		if ctx.Err() != nil {
			return
		}
		if endedByWork {
			log.Printf("screen session ended: %s", reason)
			s.stop("stopped", "Stopped: "+reason+". Select Start to view it again.")
			return
		}
		if !established && !reconnecting {
			return // runSession reported why the first connection failed
		}
		if established && time.Since(started) > time.Minute {
			attempt = 0
		}
		delay := screenReconnectDelay(attempt)
		attempt++
		reconnecting = true
		log.Printf("screen session ended: %s; reconnecting in %s", reason, delay)
		s.setPhase("connecting", fmt.Sprintf("Connection lost (%s); reconnecting in %d s", reason, int(delay.Seconds())))
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// screenReconnectDelay returns the wait before reconnect attempt n: 2, 4, 8,
// 16, then 30 seconds.
func screenReconnectDelay(attempt int) time.Duration {
	if attempt >= 4 {
		return 30 * time.Second
	}
	return 2 * time.Second << attempt
}

// runSession opens one screen session and returns when it ends: whether it
// was established, why it ended, and whether the Work PC ended it on purpose.
func (s *macScreenSocket) runSession(ctx context.Context, cfg config, reconnecting bool) (bool, string, bool) {
	var conn net.Conn
	var relayAddr string
	err := tunnel.DialWithRetryAfter(ctx, func() (err error) {
		conn, relayAddr, err = dialRelayService(ctx, cfg, tunnel.ServiceScreen)
		return err
	}, func(text string, seconds int) {
		s.setPhase("connecting", fmt.Sprintf("%s; connecting in %d s", text, seconds))
	})
	if err != nil {
		if ctx.Err() == nil && !reconnecting {
			s.setPhase("error", "Screen connection failed: "+tunnel.RejectionText(err))
		}
		return false, err.Error(), false
	}
	s.setPhase("connecting", "Connected through "+relayAddr+"; waiting for the Work PC")
	hostname, _ := os.Hostname()
	s.mu.Lock()
	minFPS := s.minFPS
	video := s.video
	audioCodecs := append([]string(nil), s.audioCodecs...)
	s.unacked, s.dropping = 0, false
	s.sentShape = make(map[uint32]bool)
	s.mu.Unlock()
	client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{
		ScreenKey:        cfg.screenKey(),
		MinFPS:           &minFPS,
		PassthroughVideo: video,
		Client:           "viewer",
		Name:             hostname,
		User:             osuser.DisplayName(),
		OnEncoded:        s.forward,
		OnStatus:         s.onStatus,
		OnCursor:         s.forwardCursor,
		OnAudio:          s.forwardAudio,
		AudioCodecs:      audioCodecs,
		OnAudioRecord:    s.audioRecordHandler(audioCodecs),
		OnClipboard:      s.onClipboard,
		OnClipboardEvent: s.onClipboardEvent,
		DialClipboard: func(dialCtx context.Context) (io.ReadWriteCloser, error) {
			return dialClipboard(dialCtx, cfg)
		},
		ClipboardFilesDir: newReceivedCopyDir,
	})
	if err != nil {
		_ = conn.Close()
		if ctx.Err() == nil && !reconnecting {
			s.setPhase("error", "Screen session failed: "+err.Error())
		}
		return false, err.Error(), false
	}
	s.mu.Lock()
	if ctx.Err() != nil {
		s.mu.Unlock()
		_ = client.Close()
		return false, "stopped", false
	}
	s.client = client
	s.needKey = true
	s.micOn = false
	soundOff := s.soundOff
	s.sessionAdaptive = len(audioCodecs) > 0 && !client.Legacy()
	audioQuality := s.audioQuality
	clipSyncOff := s.clipSyncOff
	s.mu.Unlock()
	s.controller.setScreenClient(client)
	if soundOff && !client.Legacy() && client.HasCapability(screenview.CapabilityAudio) {
		// The Work PC starts its sound with every session; this page has it off.
		go func() {
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_ = client.SetAudio(callCtx, false)
		}()
	}
	if audioQuality != screenview.AudioQualityAdaptive && len(audioCodecs) > 0 && !client.Legacy() {
		// Every session starts adaptive; this page chose a fixed quality.
		go func() {
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := client.SetAudioQuality(callCtx, audioQuality); err != nil && s.currentClient() == client {
				s.failFor("audio_quality", err)
			}
		}()
	}
	s.mu.Lock()
	display := s.display
	s.mu.Unlock()
	if display != screenview.DisplayAll && !client.Legacy() && client.HasCapability(screenview.CapabilityDisplays) {
		// Every session shares all monitors; this page chose one.
		go func() {
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if _, err := client.SetDisplay(callCtx, display); err != nil && s.currentClient() == client {
				s.failFor("display", err)
			}
			s.pushState()
		}()
	}
	if clipSyncOff && !client.Legacy() && client.HasCapability(screenview.CapabilityClipboardSync) {
		// The Work PC starts clipboard sync with every session; this page has it off.
		go func() {
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_ = client.SetClipboardSync(callCtx, false)
		}()
	}
	switch {
	case client.Legacy():
		s.setPhase("legacy", "Read-only: the Work PC runs an older DeskFerry")
	case client.Hello().ControlAllowed:
		s.setPhase("live", "Live through "+relayAddr)
	default:
		s.setPhase("live", "Live, view only: remote control is turned off on the Work PC")
	}
	s.resync()
	select {
	case <-client.Done():
		reason := "the connection closed"
		err := client.Err()
		if err != nil {
			reason = err.Error()
		}
		_ = client.Close()
		// Forget the ended session so nothing is sent to it any more.
		s.mu.Lock()
		if s.client == client {
			s.client = nil
			s.micOn = false
		}
		s.mu.Unlock()
		s.controller.setScreenClient(nil)
		return true, reason, screenview.EndedByWorkPC(err)
	case <-ctx.Done():
		_ = client.Close()
		return true, "stopped", false
	}
}

func (s *macScreenSocket) stop(phase, status string) {
	s.mu.Lock()
	cancel, client := s.cancel, s.client
	s.cancel, s.client = nil, nil
	s.micOn = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if client != nil {
		_ = client.Close()
		s.controller.setScreenClient(nil)
	}
	s.setPhase(phase, status)
}

// forward relays encoded frames to the page unless it is behind.
func (s *macScreenSocket) forward(event screenview.EncodedEvent) {
	s.mu.Lock()
	if event.Kind == screenview.EncodedFrameStart {
		s.frames++
		if s.unacked >= maxPageUnacked {
			s.dropping = true
		}
		// A frame is forwarded whole or not at all.
		s.dropFrame = s.dropping
	}
	dropping := s.dropFrame
	if !dropping && event.Kind == screenview.EncodedFrameEnd {
		s.unacked++
	}
	s.mu.Unlock()
	if dropping {
		return
	}
	for _, message := range encodePageEvent(event) {
		s.queue(message)
	}
}

func encodePageEvent(event screenview.EncodedEvent) []pageMessage {
	switch event.Kind {
	case screenview.EncodedFrameStart:
		data := make([]byte, 14)
		data[0] = pageFrameStart
		binary.BigEndian.PutUint32(data[1:], uint32(event.Seq))
		binary.BigEndian.PutUint32(data[5:], uint32(event.Width))
		binary.BigEndian.PutUint32(data[9:], uint32(event.Height))
		if event.Keyframe {
			data[13] = 1
		}
		return []pageMessage{{binary: true, data: data}}
	case screenview.EncodedRects:
		messages := make([]pageMessage, 0, len(event.Rects))
		for _, rect := range event.Rects {
			data := make([]byte, 10+len(rect.Data))
			data[0] = pageRect
			binary.BigEndian.PutUint16(data[1:], uint16(rect.X))
			binary.BigEndian.PutUint16(data[3:], uint16(rect.Y))
			binary.BigEndian.PutUint16(data[5:], uint16(rect.W))
			binary.BigEndian.PutUint16(data[7:], uint16(rect.H))
			data[9] = rect.Enc
			copy(data[10:], rect.Data)
			messages = append(messages, pageMessage{binary: true, data: data})
		}
		return messages
	case screenview.EncodedFrameEnd:
		data := make([]byte, 6)
		data[0] = pageFrameEnd
		binary.BigEndian.PutUint32(data[1:], uint32(event.Seq))
		if event.Lossless {
			data[5] = 1
		}
		return []pageMessage{{binary: true, data: data}}
	}
	return nil
}

func (s *macScreenSocket) ack() {
	s.mu.Lock()
	if s.unacked > 0 {
		s.unacked--
	}
	resync := s.unacked == 0 && (s.dropping || s.needKey)
	s.mu.Unlock()
	if resync {
		s.resync()
	}
}

// resync sends the whole framebuffer as a lossless keyframe and resumes
// forwarding. Frames forwarded later apply on top of it.
func (s *macScreenSocket) resync() {
	client := s.currentClient()
	if client == nil {
		return
	}
	frame, seq, lossless := client.Snapshot()
	if frame == nil {
		return
	}
	rects, err := screenview.EncodeKeyframe(frame)
	if err != nil {
		s.fail(err)
		return
	}
	s.mu.Lock()
	s.dropping, s.needKey = false, false
	s.unacked++
	s.mu.Unlock()
	bounds := frame.Bounds()
	for _, event := range []screenview.EncodedEvent{
		{Kind: screenview.EncodedFrameStart, Seq: seq, Width: bounds.Dx(), Height: bounds.Dy(), Keyframe: true},
		{Kind: screenview.EncodedRects, Seq: seq, Rects: rects},
		{Kind: screenview.EncodedFrameEnd, Seq: seq, Lossless: lossless},
	} {
		for _, message := range encodePageEvent(event) {
			s.queue(message)
		}
	}
}

func (s *macScreenSocket) forwardCursor(cursor screenview.CursorState) {
	message := map[string]any{"type": "cursor", "x": cursor.X, "y": cursor.Y, "visible": cursor.Visible, "hot_x": cursor.HotX, "hot_y": cursor.HotY, "shape_id": cursor.ShapeID}
	s.mu.Lock()
	sendShape := cursor.Shape != nil && cursor.ShapeID != 0 && !s.sentShape[cursor.ShapeID]
	if sendShape {
		s.sentShape[cursor.ShapeID] = true
	}
	s.mu.Unlock()
	if sendShape {
		var output bytes.Buffer
		if err := png.Encode(&output, cursor.Shape); err == nil {
			message["shape"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(output.Bytes())
		}
	}
	s.queueJSON(message)
}

func (c *macUIController) setScreenClient(client *screenview.LiveClient) {
	c.mu.Lock()
	c.screenClient = client
	c.mu.Unlock()
}

func (c *macUIController) serveScreenPNG(w http.ResponseWriter) {
	c.mu.Lock()
	client := c.screenClient
	c.mu.Unlock()
	if client == nil {
		http.Error(w, "no screenshot is available", http.StatusNotFound)
		return
	}
	frame, _, _ := client.Snapshot()
	if frame == nil {
		http.Error(w, "no screenshot is available", http.StatusNotFound)
		return
	}
	var output bytes.Buffer
	if err := png.Encode(&output, frame); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=DeskFerry-%s.png", time.Now().Format("20060102-150405")))
	_, _ = w.Write(output.Bytes())
}

// gatherWindows moves the windows on the Work PC's other monitors to display
// and tells the page how it went.
func (s *macScreenSocket) gatherWindows(ctx context.Context, client *screenview.LiveClient, display string) {
	if client == nil {
		s.failFor("gather_windows", errors.New("the screen is not connected"))
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	result, err := client.GatherWindows(callCtx, display)
	if err != nil {
		s.failFor("gather_windows", err)
		return
	}
	s.queueJSON(map[string]any{"type": "windows_gathered", "display": result.Display, "moved": result.Moved, "failed": result.Failed})
}

// matchDisplays asks the Work PC for the resolutions full screen wants, or
// its own back, and tells the page what each monitor uses now. The page
// sends one request at a time, so they are answered in order.
func (s *macScreenSocket) matchDisplays(ctx context.Context, client *screenview.LiveClient, targets []screenview.DisplayTarget) {
	if client == nil {
		s.failFor("match_displays", errors.New("the screen is not connected"))
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	matches, err := client.MatchDisplays(callCtx, targets)
	if err != nil {
		s.failFor("match_displays", err)
		return
	}
	s.queueJSON(map[string]any{"type": "displays_matched", "displays": matches})
}

// setDisplay records the page's Display choice and shares it on the current
// session's Work PC.
func (s *macScreenSocket) setDisplay(ctx context.Context, client *screenview.LiveClient, id string) {
	if id == "" {
		id = screenview.DisplayAll
	}
	s.mu.Lock()
	s.display = id
	s.mu.Unlock()
	if client == nil || client.Legacy() || !client.HasCapability(screenview.CapabilityDisplays) {
		return
	}
	go func() {
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := client.SetDisplay(callCtx, id); err != nil && s.currentClient() == client {
			s.failFor("display", err)
		}
		s.pushState()
	}()
}
