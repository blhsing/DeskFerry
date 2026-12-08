package screenview

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"deskferry/internal/clipdata"
)

type fakeClipboard struct {
	root    string
	changes chan struct{}
	seq     atomic.Uint32
	mu      sync.Mutex
	data    *clipdata.Data
	written chan *clipdata.Data
	dirs    atomic.Int32
}

func newFakeClipboard(t *testing.T) *fakeClipboard {
	return &fakeClipboard{root: t.TempDir(), changes: make(chan struct{}, 8), written: make(chan *clipdata.Data, 8)}
}

func (f *fakeClipboard) Watch(ctx context.Context) (<-chan struct{}, error) { return f.changes, nil }
func (f *fakeClipboard) Sequence() uint32                                   { return f.seq.Load() }
func (f *fakeClipboard) Read() (*clipdata.Data, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data, nil
}
func (f *fakeClipboard) FilesDir() (string, error) {
	dir := filepath.Join(f.root, strconv.Itoa(int(f.dirs.Add(1))))
	return dir, os.MkdirAll(dir, 0o755)
}
func (f *fakeClipboard) Write(data *clipdata.Data) error {
	f.mu.Lock()
	f.data = data
	f.mu.Unlock()
	f.seq.Add(1)
	f.written <- data
	return nil
}

// copy simulates a copy made on this PC.
func (f *fakeClipboard) copy(data *clipdata.Data) {
	f.mu.Lock()
	f.data = data
	f.mu.Unlock()
	f.seq.Add(1)
	f.changes <- struct{}{}
}

// clipboardSession runs a live session whose clipboard channel is served
// in memory, as the Work agent would connect a relay "clipboard" session.
type clipboardSession struct {
	client   *LiveClient
	work     *fakeClipboard
	received chan *clipdata.Data
	events   chan ClipboardEvent
}

func startClipboardSession(t *testing.T, ctx context.Context) *clipboardSession {
	t.Helper()
	work := newFakeClipboard(t)
	session := startClipboardSessionWith(t, ctx, work)
	session.work = work
	return session
}

// startClipboardSessionWith runs the session with source as the Work PC's
// clipboard.
func startClipboardSessionWith(t *testing.T, ctx context.Context, source ClipboardSource) *clipboardSession {
	t.Helper()
	serverSide, clientSide := net.Pipe()
	key := DeriveScreenKey("room", "secret")
	session := &clipboardSession{received: make(chan *clipdata.Data, 8), events: make(chan ClipboardEvent, 1024)}
	var serveMu sync.Mutex
	var serve func(io.ReadWriteCloser)
	listen := func(token string, s func(io.ReadWriteCloser)) (func(), error) {
		serveMu.Lock()
		serve = s
		serveMu.Unlock()
		return func() {}, nil
	}
	go func() {
		line, err := readLine(serverSide, 1<<20)
		if err != nil {
			return
		}
		request, err := ReadRequest(bytes.NewReader(line))
		if err != nil {
			return
		}
		_ = ServeLive(context.Background(), serverSide, request, LiveServerOptions{
			ScreenKey: key, ControlAllowed: true, Source: newFakeSource(200, 130), Host: &fakeHost{}, Logf: t.Logf,
			Clipboard: source, ClipboardListen: listen,
		})
		_ = serverSide.Close()
	}()
	viewerFiles := t.TempDir()
	var n atomic.Int32
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, Client: "viewer", Name: "test",
		DialClipboard: func(ctx context.Context) (io.ReadWriteCloser, error) {
			a, b := net.Pipe()
			serveMu.Lock()
			s := serve
			serveMu.Unlock()
			go s(a)
			return b, nil
		},
		ClipboardFilesDir: func() (string, error) {
			dir := filepath.Join(viewerFiles, strconv.Itoa(int(n.Add(1))))
			return dir, os.MkdirAll(dir, 0o755)
		},
		OnClipboard: func(data *clipdata.Data) { session.received <- data },
		OnClipboardEvent: func(event ClipboardEvent) {
			select {
			case session.events <- event:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	session.client = client
	if !client.HasCapability(CapabilityClipboardSync) || client.Hello().ClipboardToken == "" {
		t.Fatalf("capabilities %v, token %q", client.Hello().Capabilities, client.Hello().ClipboardToken)
	}
	for deadline := time.Now().Add(5 * time.Second); !client.ClipboardAvailable(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the clipboard channel did not open")
		}
	}
	return session
}

func readAll(t *testing.T, file clipdata.File) []byte {
	t.Helper()
	reader, err := file.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func waitEvent(t *testing.T, ctx context.Context, events chan ClipboardEvent, match func(ClipboardEvent) bool) ClipboardEvent {
	t.Helper()
	for {
		select {
		case event := <-events:
			if match(event) {
				return event
			}
		case <-ctx.Done():
			t.Fatal("expected clipboard event did not arrive")
			return ClipboardEvent{}
		}
	}
}

func TestClipboardChannelSyncsBothWaysInControl(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := startClipboardSession(t, ctx)
	expectNothing := func(why string) {
		t.Helper()
		select {
		case data := <-s.received:
			t.Fatalf("%s: received %s", why, data.Summary())
		case <-time.After(600 * time.Millisecond):
		}
	}
	s.work.copy(&clipdata.Data{Items: []clipdata.Item{{Format: clipdata.Text, Data: []byte("secret")}}})
	expectNothing("without control")
	if _, err := s.client.Call(ctx, Command{Cmd: "clipboard_get"}); ErrorCode(err) != "control_not_enabled" {
		t.Fatalf("clipboard_get without control: %v", err)
	}
	if err := s.client.SetControl(ctx, true, false); err != nil {
		t.Fatal(err)
	}

	// Work PC to viewer: items in memory, files streamed from disk to disk.
	source := t.TempDir()
	big := bytes.Repeat([]byte("0123456789abcdef"), 200_000) // 3.2 MB, many chunks
	if err := os.WriteFile(filepath.Join(source, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "empty.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cells := bytes.Repeat([]byte("Biff12"), 100_000)
	s.work.copy(&clipdata.Data{
		Items: []clipdata.Item{{Format: clipdata.Text, Data: []byte("報價\t100")}, {Format: clipdata.WindowsPrefix + "Biff12", Data: cells}, {Format: clipdata.HTML, Data: []byte{}}},
		Files: []clipdata.File{
			{Path: "folder", Dir: true},
			{Path: "folder/big.bin", Source: filepath.Join(source, "big.bin"), Size: int64(len(big))},
			{Path: "folder/empty.txt", Source: filepath.Join(source, "empty.txt"), Size: 0},
			{Path: "note.txt", Data: []byte("note")},
		},
	})
	select {
	case got := <-s.received:
		if text, _ := got.Item(clipdata.Text); string(text) != "報價\t100" {
			t.Fatalf("text %q", text)
		}
		if biff, _ := got.Item(clipdata.WindowsPrefix + "Biff12"); !bytes.Equal(biff, cells) {
			t.Fatalf("app format: %d bytes", len(biff))
		}
		if html, ok := got.Item(clipdata.HTML); !ok || len(html) != 0 {
			t.Fatal("empty item lost")
		}
		if got.FilesDir == "" || len(got.Files) != 4 {
			t.Fatalf("files %+v in %q", got.Files, got.FilesDir)
		}
		for _, file := range got.Files {
			if !file.Dir && !strings.HasPrefix(file.Source, got.FilesDir) {
				t.Fatalf("file %s not received into the copy's folder", file.Path)
			}
		}
		if !bytes.Equal(readAll(t, got.Files[1]), big) || len(readAll(t, got.Files[2])) != 0 || string(readAll(t, got.Files[3])) != "note" {
			t.Fatal("file contents differ")
		}
	case <-ctx.Done():
		t.Fatal("no copy arrived in control")
	}

	// Viewer to Work PC.
	if err := os.WriteFile(filepath.Join(source, "report.xlsx"), []byte("xlsx bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	mine := &clipdata.Data{
		Items: []clipdata.Item{{Format: clipdata.Text, Data: []byte("from the viewer")}},
		Files: []clipdata.File{{Path: "report.xlsx", Source: filepath.Join(source, "report.xlsx"), Size: 10}},
	}
	if err := s.client.SendClipboard(ctx, mine); err != nil {
		t.Fatal(err)
	}
	select {
	case written := <-s.work.written:
		if text, _ := written.Item(clipdata.Text); string(text) != "from the viewer" {
			t.Fatalf("Work PC got %q", text)
		}
		if len(written.Files) != 1 || string(readAll(t, written.Files[0])) != "xlsx bytes" || !strings.HasPrefix(written.Files[0].Source, written.FilesDir) {
			t.Fatalf("Work PC files %+v", written.Files)
		}
	case <-ctx.Done():
		t.Fatal("the Work PC did not apply the viewer's copy")
	}
	waitEvent(t, ctx, s.events, func(e ClipboardEvent) bool { return e.Kind == ClipboardApplied && e.Outgoing })
	// The Work PC does not send the viewer's copy back.
	s.work.changes <- struct{}{}
	expectNothing("after applying the viewer's copy")
	// The same content again is not sent twice.
	s.work.copy(&clipdata.Data{Items: mine.Items, Files: mine.Files})
	expectNothing("for the same content again")

	if err := s.client.SetClipboardSync(ctx, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	s.work.copy(&clipdata.Data{Items: []clipdata.Item{{Format: clipdata.Text, Data: []byte("off")}}})
	expectNothing("with sync off")
	_ = s.client.SetClipboardSync(ctx, true)
	time.Sleep(100 * time.Millisecond)
	if err := s.client.SetControl(ctx, false, false); err != nil {
		t.Fatal(err)
	}
	s.work.copy(&clipdata.Data{Items: []clipdata.Item{{Format: clipdata.Text, Data: []byte("after control")}}})
	expectNothing("after control ended")
	if err := s.client.SendClipboard(ctx, &clipdata.Data{Items: []clipdata.Item{{Format: clipdata.Text, Data: []byte("x")}}}); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, ctx, s.events, func(e ClipboardEvent) bool {
		return e.Kind == ClipboardFailed && e.Outgoing && strings.Contains(e.Err.Error(), "control_not_enabled")
	})
}

// TestLargeCopyShowsProgressAndKeepsTheScreenResponsive sends a large copy
// with progress shown at once, and checks the screen still answers quickly
// while it runs, since the copy has a connection of its own.
func TestLargeCopyShowsProgressAndKeepsTheScreenResponsive(t *testing.T) {
	saved := ClipboardProgressDelay
	ClipboardProgressDelay = 0
	defer func() { ClipboardProgressDelay = saved }()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s := startClipboardSession(t, ctx)
	if err := s.client.SetControl(ctx, true, false); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "large.bin")
	file, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	const size = 96 << 20 // above the old 64 MB limit
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	file.Close()
	sent := make(chan error, 1)
	go func() {
		sent <- s.client.SendClipboard(ctx, &clipdata.Data{Files: []clipdata.File{{Path: "large.bin", Source: source, Size: size}}})
	}()
	progress := waitEvent(t, ctx, s.events, func(e ClipboardEvent) bool { return e.Kind == ClipboardProgress && e.Outgoing })
	if progress.Total != size || !strings.Contains(progress.ProgressText(), "Sending 1 file to the Work PC") {
		t.Fatalf("progress %+v %q", progress, progress.ProgressText())
	}
	started := time.Now()
	if _, err := s.client.Call(ctx, Command{Cmd: "status"}); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("the screen took %s to answer during a large copy", elapsed)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	select {
	case written := <-s.work.written:
		info, err := os.Stat(written.Files[0].Source)
		if err != nil || info.Size() != size {
			t.Fatalf("received file: %v %v", info, err)
		}
	case <-ctx.Done():
		t.Fatal("the large copy was not applied")
	}
}

func TestClipboardReceiverReplacesAndRefuses(t *testing.T) {
	var r clipboardReceiver
	dir := t.TempDir()
	newDir := func() (string, error) { return os.MkdirTemp(dir, "copy") }
	record := func(id uint32, data string) []byte {
		out := make([]byte, 4)
		binary.BigEndian.PutUint32(out, id)
		return append(out, data...)
	}
	if err := r.start(&ClipboardHeader{ID: 1, Files: []ClipboardPart{{Path: "a.txt", Size: 10}}}, newDir, nil); err != nil {
		t.Fatal(err)
	}
	firstDir := r.dir
	if got, err := r.add(record(1, "01234")); got != nil || err != nil {
		t.Fatalf("partial copy finished: %v %v", got, err)
	}
	if err := r.start(&ClipboardHeader{ID: 2, Items: []ClipboardPart{{Format: clipdata.Text, Size: 3}}}, newDir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(firstDir); !os.IsNotExist(err) {
		t.Fatal("the replaced copy's files were kept")
	}
	if got, err := r.add(record(1, "56789")); got != nil || err != nil {
		t.Fatalf("old copy's record used: %v %v", got, err)
	}
	got, err := r.add(record(2, "new"))
	if err != nil || got == nil {
		t.Fatalf("new copy: %v %v", got, err)
	}
	if err := r.start(&ClipboardHeader{ID: 3, Files: []ClipboardPart{{Path: "../escape", Size: 1}}}, newDir, nil); err == nil {
		t.Fatal("escaping path accepted")
	}
	if err := r.start(&ClipboardHeader{ID: 4, Files: []ClipboardPart{{Path: "huge.bin", Size: 1 << 60}}}, newDir, nil); err == nil || !strings.Contains(err.Error(), "not enough disk space") {
		t.Fatalf("a copy larger than the disk was accepted: %v", err)
	}
	if err := r.start(&ClipboardHeader{ID: 5, Items: []ClipboardPart{{Format: clipdata.Text, Size: 2}}}, newDir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.add(record(5, "toolong")); err == nil {
		t.Fatal("data past the announced size accepted")
	}
}
