package screenview

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"deskferry/internal/clipdata"
)

// Clipboard sync runs on a channel of its own beside a live screen session —
// a second relay connection for the "clipboard" service — so a large copy
// never holds up the screen. While the viewer is in control, each copy made
// on either PC goes to the other: text, HTML, RTF, images, Windows app
// formats and files, with no size limit (files stream from disk to disk).
// See docs/screen-live-protocol.md, "Clipboard sync".

// FeatureClipboardSync in a request says the client can open the clipboard
// channel; the hello then carries the channel's token.
const FeatureClipboardSync = "clipboard_sync"

// CapabilityClipboardSync in the hello says the Work PC syncs its clipboard.
const CapabilityClipboardSync = "clipboard_sync"

// ClipboardProtocol names the clipboard channel's protocol.
const ClipboardProtocol = "deskferry-clipboard/1"

// recClipboard carries a copy's bytes: copy id (4 bytes), then data.
const recClipboard byte = 0x16

const (
	clipboardChunk = 256 << 10
	// clipboardQueueLimit bounds the memory a copy being sent may hold.
	clipboardQueueLimit    = 16
	clipboardDebounce      = 150 * time.Millisecond
	clipboardProgressEvery = 500 * time.Millisecond
	// clipboardFreeMargin is kept free on the receiving disk.
	clipboardFreeMargin = 64 << 20
)

// ClipboardProgressDelay is how long a transfer runs before its progress is
// shown.
var ClipboardProgressDelay = time.Second

// ClipboardSource is a PC's clipboard.
type ClipboardSource interface {
	// Watch reports clipboard changes until ctx ends.
	Watch(ctx context.Context) (<-chan struct{}, error)
	// Read copies the clipboard; nil means it is empty.
	Read() (*clipdata.Data, error)
	// Sequence is the clipboard's change counter.
	Sequence() uint32
	// FilesDir returns a new empty folder for a received copy's files.
	FilesDir() (string, error)
	// Write puts a received copy on the clipboard.
	Write(data *clipdata.Data) error
}

// ClipboardPart describes one item or file of a copy.
type ClipboardPart struct {
	Format string `json:"format,omitempty"`
	Path   string `json:"path,omitempty"`
	Dir    bool   `json:"dir,omitempty"`
	Size   int64  `json:"size"`
}

// ClipboardHeader announces a copy; its parts' bytes follow in order.
type ClipboardHeader struct {
	ID      uint32          `json:"id"`
	Items   []ClipboardPart `json:"items,omitempty"`
	Files   []ClipboardPart `json:"files,omitempty"`
	Omitted []string        `json:"omitted,omitempty"`
}

// clipboardMessage is a JSON record on the clipboard channel.
type clipboardMessage struct {
	Type      string           `json:"type"`
	Clipboard *ClipboardHeader `json:"clipboard,omitempty"`
	ID        uint32           `json:"id,omitempty"`
	Summary   string           `json:"summary,omitempty"`
	Error     string           `json:"error,omitempty"`
	Enable    *bool            `json:"enable,omitempty"`
}

// ClipboardEventKind says what happened to a copy.
type ClipboardEventKind int

const (
	// ClipboardProgress reports a transfer that has run for a second or more.
	ClipboardProgress ClipboardEventKind = iota
	// ClipboardApplied: the other PC put our copy on its clipboard.
	ClipboardApplied
	// ClipboardFailed: a copy could not be sent, received or applied.
	ClipboardFailed
	// ClipboardUnavailable: the clipboard channel could not be opened.
	ClipboardUnavailable
)

// ClipboardEvent reports on clipboard sync to the viewer.
type ClipboardEvent struct {
	Kind ClipboardEventKind
	// Outgoing is true for a copy this PC sends.
	Outgoing    bool
	Summary     string
	Done, Total int64
	Err         error
}

// ProgressText describes a transfer in progress for a status line.
func (e ClipboardEvent) ProgressText() string {
	percent := int64(100)
	if e.Total > 0 {
		percent = e.Done * 100 / e.Total
	}
	if e.Outgoing {
		return fmt.Sprintf("Sending %s to the Work PC: %s of %s (%d%%)", e.Summary, clipdata.SizeText(e.Done), clipdata.SizeText(e.Total), percent)
	}
	return fmt.Sprintf("Copying %s from the Work PC: %s of %s (%d%%)", e.Summary, clipdata.SizeText(e.Done), clipdata.SizeText(e.Total), percent)
}

// headerFor describes data as copy id.
func headerFor(id uint32, data *clipdata.Data) ClipboardHeader {
	header := ClipboardHeader{ID: id, Omitted: data.Omitted}
	for _, item := range data.Items {
		header.Items = append(header.Items, ClipboardPart{Format: item.Format, Size: int64(len(item.Data))})
	}
	for _, file := range data.Files {
		header.Files = append(header.Files, ClipboardPart{Path: file.Path, Dir: file.Dir, Size: file.Length()})
	}
	return header
}

// progressMeter reports a transfer's progress once it has run for
// ClipboardProgressDelay, then every clipboardProgressEvery.
type progressMeter struct {
	started time.Time
	last    time.Time
	report  func(done, total int64)
	total   int64
}

func (m *progressMeter) update(done int64) {
	now := time.Now()
	if m.report == nil || now.Sub(m.started) < ClipboardProgressDelay || now.Sub(m.last) < clipboardProgressEvery {
		return
	}
	m.last = now
	m.report(done, m.total)
}

// streamCopy writes a copy's bytes as clipboard records: items, then files
// read from disk while they are sent. A file that changed size meanwhile is
// cut or padded to its announced size, so the stream stays in step.
func streamCopy(id uint32, data *clipdata.Data, out *recordQueue, current func() bool, meter *progressMeter) error {
	prefix := make([]byte, 4)
	binary.BigEndian.PutUint32(prefix, id)
	var done int64
	send := func(chunk []byte) error {
		for out.pending() >= clipboardQueueLimit {
			if !current() {
				return errReplaced
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !current() {
			return errReplaced
		}
		record := make([]byte, 0, 4+len(chunk))
		record = append(append(record, prefix...), chunk...)
		if !out.send(recClipboard, record) {
			return errors.New("the clipboard channel closed")
		}
		done += int64(len(chunk))
		meter.update(done)
		return nil
	}
	for _, item := range data.Items {
		for offset := 0; offset < len(item.Data); offset += clipboardChunk {
			if err := send(item.Data[offset:min(len(item.Data), offset+clipboardChunk)]); err != nil {
				return err
			}
		}
	}
	buf := make([]byte, clipboardChunk)
	for _, file := range data.Files {
		if file.Dir || file.Length() == 0 {
			continue
		}
		reader, err := file.Open()
		if err != nil {
			reader = io.NopCloser(eofReader{})
		}
		remaining := file.Length()
		for remaining > 0 {
			n, readErr := io.ReadFull(reader, buf[:min(int64(len(buf)), remaining)])
			if n < int(min(int64(len(buf)), remaining)) && readErr != nil {
				// The file shrank or could not be read: pad with zeros.
				clear(buf[n:min(int64(len(buf)), remaining)])
				n = int(min(int64(len(buf)), remaining))
			}
			if err := send(buf[:n]); err != nil {
				reader.Close()
				return err
			}
			remaining -= int64(n)
		}
		reader.Close()
	}
	return nil
}

type eofReader struct{}

func (eofReader) Read([]byte) (int, error) { return 0, io.EOF }

var errReplaced = errors.New("replaced by a newer copy")

// clipboardReceiver collects an incoming copy: items in memory, files
// written straight to disk as their bytes arrive.
type clipboardReceiver struct {
	mu       sync.Mutex
	header   *ClipboardHeader
	dir      string
	parts    []receivedPart
	index    int
	file     *os.File
	received int64
	total    int64
	meter    progressMeter
}

type receivedPart struct {
	size   int64
	got    int64
	item   int    // index in header.Items, or -1
	target string // file path on disk, for a file
	data   []byte
}

// start begins a copy, dropping one still arriving. newDir makes the folder
// for its files; the copy is refused when the disk lacks room for them.
func (r *clipboardReceiver) start(header *ClipboardHeader, newDir func() (string, error), report func(done, total int64)) error {
	var parts []receivedPart
	var fileBytes, total int64
	for index, item := range header.Items {
		if item.Size < 0 || item.Format == "" {
			return errors.New("invalid clipboard item")
		}
		parts = append(parts, receivedPart{size: item.Size, item: index})
		total += item.Size
	}
	var dirs []string
	for _, file := range header.Files {
		clean, err := clipdata.CleanPath(file.Path)
		if err != nil {
			return err
		}
		if file.Dir {
			dirs = append(dirs, clean)
			continue
		}
		if file.Size < 0 {
			return errors.New("invalid clipboard file")
		}
		parts = append(parts, receivedPart{size: file.Size, item: -1, target: clean})
		fileBytes += file.Size
		total += file.Size
	}
	r.reset()
	dir := ""
	if len(header.Files) > 0 {
		var err error
		if dir, err = newDir(); err != nil {
			return err
		}
		if free, err := clipdata.FreeSpace(dir); err == nil && free-clipboardFreeMargin < fileBytes {
			_ = os.RemoveAll(dir)
			return fmt.Errorf("not enough disk space for the copied files: they need %s and %s is free", clipdata.SizeText(fileBytes), clipdata.SizeText(max(0, free)))
		}
		for _, sub := range dirs {
			if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(sub)), 0o755); err != nil {
				_ = os.RemoveAll(dir)
				return err
			}
		}
		for i := range parts {
			if parts[i].item < 0 {
				parts[i].target = filepath.Join(dir, filepath.FromSlash(parts[i].target))
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.header, r.dir, r.parts, r.index, r.received, r.total = header, dir, parts, 0, 0, total
	r.meter = progressMeter{started: time.Now(), report: report, total: total}
	return nil
}

// reset drops a copy still arriving, with its files.
func (r *clipboardReceiver) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file != nil {
		r.file.Close()
		r.file = nil
	}
	if r.header != nil && r.dir != "" {
		_ = os.RemoveAll(r.dir)
	}
	r.header, r.dir, r.parts = nil, "", nil
}

// add takes a clipboard record; it returns the finished copy when complete.
func (r *clipboardReceiver) add(record []byte) (*clipdata.Data, error) {
	if len(record) < 4 {
		return nil, errors.New("short clipboard record")
	}
	id := binary.BigEndian.Uint32(record)
	data := record[4:]
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.header == nil || id != r.header.ID {
		return nil, nil // part of a copy that was replaced
	}
	for len(data) > 0 {
		r.skipCompleteLocked()
		if r.index >= len(r.parts) {
			return nil, errors.New("clipboard record past the announced size")
		}
		part := &r.parts[r.index]
		take := int(min(part.size-part.got, int64(len(data))))
		if part.item >= 0 {
			part.data = append(part.data, data[:take]...)
		} else {
			if r.file == nil {
				if err := os.MkdirAll(filepath.Dir(part.target), 0o755); err != nil {
					return nil, err
				}
				file, err := os.Create(part.target)
				if err != nil {
					return nil, err
				}
				r.file = file
			}
			if _, err := r.file.Write(data[:take]); err != nil {
				return nil, fmt.Errorf("write %s: %w", filepath.Base(part.target), err)
			}
		}
		part.got += int64(take)
		r.received += int64(take)
		data = data[take:]
		if part.got == part.size && r.file != nil {
			if err := r.file.Close(); err != nil {
				return nil, err
			}
			r.file = nil
		}
	}
	r.meter.update(r.received)
	return r.finishLocked()
}

func (r *clipboardReceiver) skipCompleteLocked() {
	for r.index < len(r.parts) && r.parts[r.index].got == r.parts[r.index].size {
		part := r.parts[r.index]
		if part.item < 0 && part.size == 0 {
			// An empty file never gets a record; create it here.
			_ = os.MkdirAll(filepath.Dir(part.target), 0o755)
			if file, err := os.Create(part.target); err == nil {
				file.Close()
			}
			r.parts[r.index].size = -1 // created; counts as complete below
			r.parts[r.index].got = -1
		}
		r.index++
	}
}

// completeEmpty finishes a copy that has no bytes to receive.
func (r *clipboardReceiver) completeEmpty() (*clipdata.Data, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.header == nil || r.total != 0 {
		return nil, nil
	}
	return r.finishLocked()
}

// finishLocked returns the copy once every part arrived.
func (r *clipboardReceiver) finishLocked() (*clipdata.Data, error) {
	r.skipCompleteLocked()
	if r.index < len(r.parts) {
		return nil, nil
	}
	out := &clipdata.Data{Omitted: r.header.Omitted, FilesDir: r.dir}
	parts := r.parts
	next := 0
	for _, item := range r.header.Items {
		data := parts[next].data
		if data == nil {
			data = []byte{}
		}
		out.Items = append(out.Items, clipdata.Item{Format: item.Format, Data: data})
		next++
	}
	for _, file := range r.header.Files {
		if file.Dir {
			out.Files = append(out.Files, clipdata.File{Path: file.Path, Dir: true})
			continue
		}
		out.Files = append(out.Files, clipdata.File{Path: file.Path, Source: parts[next].target, Size: file.Size})
		next++
	}
	r.header, r.parts = nil, nil // the files now belong to the copy
	return out, nil
}

// clipboardHello is the first line on a clipboard channel, client to Work.
type clipboardHello struct {
	Protocol    string `json:"protocol"`
	Token       string `json:"token"`
	ClientHello string `json:"client_hello"`
}

// clipboardHelloReply answers it.
type clipboardHelloReply struct {
	ServerHello string `json:"server_hello,omitempty"`
	Error       string `json:"error,omitempty"`
}

// ReadClipboardToken reads the token from a clipboard channel's first line,
// returning the line so it can be passed on unchanged; the Work agent uses it
// to find the screen session the channel belongs to.
func ReadClipboardToken(r io.Reader) (string, []byte, error) {
	line, err := readLine(r, 8<<10)
	if err != nil {
		return "", nil, err
	}
	var hello clipboardHello
	if err := json.Unmarshal(line, &hello); err != nil || hello.Protocol != ClipboardProtocol || !validClipboardToken(hello.Token) {
		return "", nil, errors.New("not a clipboard channel")
	}
	return hello.Token, line, nil
}

func newClipboardToken() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func validClipboardToken(token string) bool {
	decoded, err := hex.DecodeString(token)
	return err == nil && len(decoded) == 16
}

// clipboardPeer is one end of an open clipboard channel.
type clipboardPeer struct {
	conn   *recordConn
	out    *recordQueue
	nextID atomic.Uint32
	sendID atomic.Uint32
	in     clipboardReceiver
}

// send pushes a copy; a newer one replaces it.
func (p *clipboardPeer) send(data *clipdata.Data, report func(done, total int64)) error {
	id := p.nextID.Add(1)
	p.sendID.Store(id)
	header := headerFor(id, data)
	raw, err := json.Marshal(clipboardMessage{Type: "clipboard", Clipboard: &header})
	if err != nil {
		return err
	}
	if !p.out.send(recJSON, raw) {
		return errors.New("the clipboard channel closed")
	}
	meter := &progressMeter{started: time.Now(), report: report, total: data.Size()}
	return streamCopy(id, data, p.out, func() bool { return p.sendID.Load() == id }, meter)
}

func (p *clipboardPeer) message(message clipboardMessage) {
	if raw, err := json.Marshal(message); err == nil {
		p.out.send(recJSON, raw)
	}
}

// ClipboardChannelOptions configures the Work side of clipboard channels for
// one screen session.
type ClipboardChannelOptions struct {
	ScreenKey string
	Token     string
	Source    ClipboardSource
	// Control reports whether the viewer is in control now.
	Control func() bool
	// Activity shows a transfer on the sharing banner ("" when none).
	Activity func(text string)
	Logf     func(format string, args ...any)
}

// clipboardHub is the Work side of a screen session's clipboard sync: it
// watches the Work PC's clipboard and serves the session's clipboard channel.
type clipboardHub struct {
	opts   ClipboardChannelOptions
	mu     sync.Mutex
	peer   *clipboardPeer
	off    atomic.Bool
	setSeq atomic.Uint32
	last   [32]byte
}

func newClipboardHub(opts ClipboardChannelOptions) *clipboardHub {
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.Activity == nil {
		opts.Activity = func(string) {}
	}
	return &clipboardHub{opts: opts}
}

// noteSet remembers the clipboard this side just set, so the watcher does
// not send it back.
func (h *clipboardHub) noteSet() { h.setSeq.Store(h.opts.Source.Sequence()) }

// watch pushes each copy made on the Work PC while the viewer is in control.
func (h *clipboardHub) watch(ctx context.Context) {
	changes, err := h.opts.Source.Watch(ctx)
	if err != nil {
		h.opts.Logf("clipboard sync unavailable: %v", err)
		return
	}
	h.opts.Logf("clipboard sync: watching this PC's clipboard")
	for {
		if !debounce(ctx, changes) {
			return
		}
		h.mu.Lock()
		peer := h.peer
		h.mu.Unlock()
		seq := h.opts.Source.Sequence()
		if peer == nil || !h.opts.Control() || h.off.Load() {
			h.opts.Logf("clipboard sync: copy %d not sent (channel open %t, in control %t, sync on %t)", seq, peer != nil, h.opts.Control(), !h.off.Load())
			continue
		}
		if seq != 0 && seq == h.setSeq.Load() {
			h.opts.Logf("clipboard sync: copy %d came from the viewer", seq)
			continue // the copy the viewer just sent us
		}
		data, err := h.opts.Source.Read()
		if err != nil {
			h.opts.Logf("read the clipboard to sync: %v", err)
			continue
		}
		if data == nil {
			h.opts.Logf("clipboard sync: copy %d is empty", seq)
			continue
		}
		if digest := data.Digest(); digest == h.last {
			h.opts.Logf("clipboard sync: copy %d is the one just synced", seq)
			continue // a viewer on this same PC wrote it back
		} else {
			h.last = digest
		}
		go func() {
			h.opts.Logf("clipboard sync: sending %s (%s)", data.Summary(), clipdata.SizeText(data.Size()))
			summary := data.Summary()
			err := peer.send(data, func(done, total int64) {
				h.opts.Activity(ClipboardEvent{Outgoing: false, Summary: summary, Done: done, Total: total}.workText(true))
			})
			h.opts.Activity("")
			if err != nil && !errors.Is(err, errReplaced) {
				h.opts.Logf("clipboard sync: sending stopped: %v", err)
			}
		}()
	}
}

// workText describes a transfer for the Work PC's banner.
func (e ClipboardEvent) workText(sending bool) string {
	percent := int64(100)
	if e.Total > 0 {
		percent = e.Done * 100 / e.Total
	}
	if sending {
		return fmt.Sprintf("Copying %s to them: %d%%", e.Summary, percent)
	}
	return fmt.Sprintf("Receiving %s from them: %d%%", e.Summary, percent)
}

// debounce waits for a change and then for the clipboard to settle, since
// programs often set several formats in a row. It reports false when ctx ends.
func debounce(ctx context.Context, changes <-chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case <-changes:
	}
	timer := time.NewTimer(clipboardDebounce)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-changes:
			timer.Reset(clipboardDebounce)
		case <-timer.C:
			return true
		}
	}
}

// serve runs one clipboard channel from the viewer: the handshake, then copies
// both ways. A new channel for the session replaces an older one.
func (h *clipboardHub) serve(ctx context.Context, rw io.ReadWriteCloser) error {
	defer rw.Close()
	reader := bufio.NewReaderSize(rw, 64<<10)
	line, err := readLine(reader, 8<<10)
	if err != nil {
		return err
	}
	reply := func(r clipboardHelloReply) error {
		raw, _ := json.Marshal(r)
		_, err := rw.Write(append(raw, '\n'))
		return err
	}
	var hello clipboardHello
	if err := json.Unmarshal(line, &hello); err != nil || hello.Protocol != ClipboardProtocol {
		_ = reply(clipboardHelloReply{Error: "bad_request: not a clipboard channel"})
		return errors.New("not a clipboard channel")
	}
	if hello.Token != h.opts.Token {
		_ = reply(clipboardHelloReply{Error: "bad_request: unknown screen session"})
		return errors.New("clipboard channel for another screen session")
	}
	clientHello, err := base64.RawURLEncoding.DecodeString(hello.ClientHello)
	if err != nil {
		_ = reply(clipboardHelloReply{Error: "bad_request: invalid client hello"})
		return err
	}
	serverHello, keys, expectedFinish, err := serverHandshake(h.opts.ScreenKey, clientHello)
	if err != nil {
		_ = reply(clipboardHelloReply{Error: "failed: " + err.Error()})
		return err
	}
	if err := reply(clipboardHelloReply{ServerHello: base64.RawURLEncoding.EncodeToString(serverHello)}); err != nil {
		return err
	}
	conn, err := newRecordConn(reader, rw, keys.s2c, keys.c2s)
	if err != nil {
		return err
	}
	recordType, payload, err := conn.ReadRecord()
	if err != nil {
		return err
	}
	if recordType != recFinish || !constantEqual(payload, expectedFinish) {
		return ErrRoomPasswordMismatch
	}
	peer := &clipboardPeer{conn: conn, out: newRecordQueue(conn)}
	defer peer.out.stop()
	defer peer.in.reset()
	h.mu.Lock()
	h.peer = peer
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if h.peer == peer {
			h.peer = nil
		}
		h.mu.Unlock()
	}()
	h.opts.Logf("clipboard channel open")
	go func() {
		<-ctx.Done()
		_ = rw.Close()
	}()
	for {
		recordType, payload, err := conn.ReadRecord()
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return err
		}
		switch recordType {
		case recPing:
			peer.out.send(recPong, payload)
		case recJSON:
			var message clipboardMessage
			if json.Unmarshal(payload, &message) != nil {
				continue
			}
			switch message.Type {
			case "sync":
				if message.Enable != nil {
					h.off.Store(!*message.Enable)
				}
			case "clipboard":
				h.receiveHeader(peer, message.Clipboard)
			}
		case recClipboard:
			if !h.opts.Control() || h.off.Load() {
				continue
			}
			data, err := peer.in.add(payload)
			if err != nil {
				peer.in.reset()
				h.opts.Activity("")
				h.opts.Logf("clipboard sync: could not receive the viewer's copy: %v", err)
				peer.message(clipboardMessage{Type: "failed", ID: recordID(payload), Error: err.Error()})
				continue
			}
			if data != nil {
				h.apply(peer, recordID(payload), data)
			}
		}
	}
}

func recordID(payload []byte) uint32 {
	if len(payload) < 4 {
		return 0
	}
	return binary.BigEndian.Uint32(payload)
}

// receiveHeader starts receiving a copy from the viewer.
func (h *clipboardHub) receiveHeader(peer *clipboardPeer, header *ClipboardHeader) {
	if header == nil {
		return
	}
	if !h.opts.Control() || h.off.Load() {
		peer.message(clipboardMessage{Type: "failed", ID: header.ID, Error: "control_not_enabled: take control before syncing the clipboard"})
		return
	}
	summary := (&clipdata.Data{}).Summary()
	if partial := headerData(header); partial != nil {
		summary = partial.Summary()
	}
	err := peer.in.start(header, h.opts.Source.FilesDir, func(done, total int64) {
		h.opts.Activity(ClipboardEvent{Summary: summary, Done: done, Total: total}.workText(false))
	})
	if err != nil {
		h.opts.Logf("clipboard sync: refused the viewer's copy: %v", err)
		peer.message(clipboardMessage{Type: "failed", ID: header.ID, Error: err.Error()})
		return
	}
	if data, _ := peer.in.completeEmpty(); data != nil {
		h.apply(peer, header.ID, data)
	}
}

// apply puts the viewer's copy on the Work PC's clipboard and says how it went.
func (h *clipboardHub) apply(peer *clipboardPeer, id uint32, data *clipdata.Data) {
	h.opts.Activity("")
	if err := h.opts.Source.Write(data); err != nil {
		h.opts.Logf("clipboard sync: could not apply the viewer's copy: %v", err)
		peer.message(clipboardMessage{Type: "failed", ID: id, Error: err.Error()})
		return
	}
	h.noteSet()
	h.last = data.Digest()
	h.opts.Logf("clipboard sync: applied the viewer's copy: %s (%s)", data.Summary(), clipdata.SizeText(data.Size()))
	peer.message(clipboardMessage{Type: "applied", ID: id, Summary: data.Summary()})
}

// headerData describes a header's parts as an empty copy, for its summary.
func headerData(header *ClipboardHeader) *clipdata.Data {
	data := &clipdata.Data{}
	for _, item := range header.Items {
		data.Items = append(data.Items, clipdata.Item{Format: item.Format})
	}
	for _, file := range header.Files {
		data.Files = append(data.Files, clipdata.File{Path: file.Path, Dir: file.Dir})
	}
	return data
}

func constantEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}
