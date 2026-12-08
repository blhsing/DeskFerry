//go:build darwin

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deskferry/internal/clipdata"
	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
)

// Clipboard sync on the viewer socket runs both ways while this Mac is in
// control (see "Clipboard sync" in docs/screen-live-protocol.md):
//
//   - Copies made on the Work PC arrive on the session's clipboard channel,
//     their files already written to a per-copy folder under
//     ~/Library/Caches/DeskFerry/clipboard/, and are put on the Mac's general
//     pasteboard through osascript and AppKit, so the page needs no focus.
//   - macOS has no pasteboard change notification, so one long-lived
//     osascript process watches NSPasteboard.changeCount and prints a line
//     when it changes; each change is read and sent to the Work PC.
//
// "windows:" formats have no Mac meaning and are ignored. Clipboard data
// never goes into script source: payloads travel through files whose paths
// are script arguments, and no shell is involved.

// pasteboardWriteScript puts a copy on the general pasteboard and prints the
// pasteboard's change count afterwards. Its arguments are "data <UTI> <path>"
// triples, whose file contents become that type on the first pasteboard
// item, and "file <path>" pairs, each a file URL on its own pasteboard item
// (the first one shares the item that carries the data types).
const pasteboardWriteScript = `ObjC.import('AppKit');
function run(argv) {
  var pb = $.NSPasteboard.generalPasteboard;
  var first = $.NSPasteboardItem.alloc.init;
  var items = [first];
  var files = 0;
  var i = 0;
  while (i < argv.length) {
    var kind = argv[i];
    if (kind === 'data' && i + 2 < argv.length) {
      var type = argv[i + 1], path = argv[i + 2];
      i += 3;
      var data = $.NSData.dataWithContentsOfFile(path);
      if (data.isNil()) throw new Error('cannot read ' + path);
      first.setDataForType(data, type);
      if (type === 'public.png') {
        var image = $.NSImage.alloc.initWithData(data);
        if (!image.isNil()) {
          var tiff = image.TIFFRepresentation;
          if (!tiff.isNil()) first.setDataForType(tiff, 'public.tiff');
        }
      }
    } else if (kind === 'file' && i + 1 < argv.length) {
      var url = $.NSURL.fileURLWithPath(argv[i + 1]);
      i += 2;
      var item = first;
      if (files > 0) {
        item = $.NSPasteboardItem.alloc.init;
        items.push(item);
      }
      item.setStringForType(url.absoluteString, 'public.file-url');
      files++;
    } else {
      throw new Error('bad argument ' + kind);
    }
  }
  pb.clearContents;
  if (!pb.writeObjects($(items))) throw new Error('the pasteboard refused the copy');
  return String(pb.changeCount);
}`

// pasteboardWatchScript prints the pasteboard's change count once at start
// and then whenever it changes, checking every 300 ms. It also prints "."
// every 30 s so that it ends (on a broken pipe) soon after the agent does.
const pasteboardWatchScript = `ObjC.import('AppKit');
function run(argv) {
  var pb = $.NSPasteboard.generalPasteboard;
  var out = $.NSFileHandle.fileHandleWithStandardOutput;
  var say = function (text) { out.writeData($(text + '\n').dataUsingEncoding($.NSUTF8StringEncoding)); };
  var last = -1, idle = 0;
  for (;;) {
    var count = pb.changeCount;
    if (count !== last) { last = count; idle = 0; say(String(count)); }
    else if (++idle >= 100) { idle = 0; say('.'); }
    delay(0.3);
  }
}`

// pasteboardReadScript saves the pasteboard's portable types as files in the
// folder given as its argument and prints JSON: the change count, the saved
// items and the paths of copied files.
const pasteboardReadScript = `ObjC.import('AppKit');
function run(argv) {
  var dir = argv[0];
  var pb = $.NSPasteboard.generalPasteboard;
  var result = { change: pb.changeCount, items: [], files: [] };
  var write = function (data, type, name) {
    var path = dir + '/' + name;
    if (!data.writeToFileAtomically(path, true)) throw new Error('cannot write ' + path);
    result.items.push({ type: type, path: path });
  };
  var save = function (type, name) {
    var data = pb.dataForType(type);
    if (data.isNil()) return false;
    write(data, type, name);
    return true;
  };
  save('public.utf8-plain-text', 'text.txt');
  save('public.html', 'text.html');
  save('public.rtf', 'text.rtf');
  if (!save('public.png', 'image.png')) {
    var tiff = pb.dataForType('public.tiff');
    if (!tiff.isNil()) {
      var rep = $.NSBitmapImageRep.imageRepWithData(tiff);
      if (!rep.isNil()) {
        var png = rep.representationUsingTypeProperties(4, $({}));
        if (!png.isNil()) write(png, 'public.png', 'image.png');
      }
    }
  }
  var items = pb.pasteboardItems;
  if (!items.isNil()) {
    for (var i = 0; i < items.count; i++) {
      var text = items.objectAtIndex(i).stringForType('public.file-url');
      if (text.isNil()) continue;
      var url = $.NSURL.URLWithString(text);
      if (!url.isNil() && url.isFileURL) result.files.push(ObjC.unwrap(url.path));
    }
  }
  return JSON.stringify(result);
}`

// pasteboardTypes maps portable clipboard formats to pasteboard types and
// the file names their payloads are written to.
var pasteboardTypes = []struct{ format, uti, name string }{
	{clipdata.Text, "public.utf8-plain-text", "text.txt"},
	{clipdata.HTML, "public.html", "text.html"},
	{clipdata.RTF, "public.rtf", "text.rtf"},
	{clipdata.PNG, "public.png", "image.png"},
}

func pasteboardType(format string) (uti, name string, ok bool) {
	for _, entry := range pasteboardTypes {
		if entry.format == format {
			return entry.uti, entry.name, true
		}
	}
	return "", "", false
}

func clipboardFormat(uti string) (string, bool) {
	for _, entry := range pasteboardTypes {
		if entry.uti == uti {
			return entry.format, true
		}
	}
	return "", false
}

// clipboardCacheRoot is the folder holding the per-copy folders.
func clipboardCacheRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "Caches", "DeskFerry", "clipboard"), nil
}

var clipboardDirSeq atomic.Uint64

// newClipboardDir makes a new empty folder under the cache root.
func newClipboardDir(prefix string) (string, error) {
	root, err := clipboardCacheRoot()
	if err != nil {
		return "", err
	}
	name := prefix + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.FormatUint(clipboardDirSeq.Add(1), 10)
	dir := filepath.Join(root, name)
	return dir, os.MkdirAll(dir, 0o700)
}

// newReceivedCopyDir is LiveClientOptions.ClipboardFilesDir.
func newReceivedCopyDir() (string, error) { return newClipboardDir("") }

// cleanClipboardCache removes every folder under root (it is missing when
// nothing was ever copied).
func cleanClipboardCache(root string) error {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failed error
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

// cleanClipboardCacheAtStartup removes copies left by an earlier run.
func cleanClipboardCacheAtStartup() {
	root, err := clipboardCacheRoot()
	if err == nil {
		err = cleanClipboardCache(root)
	}
	if err != nil {
		log.Printf("clipboard cache cleanup failed: %v", err)
	}
}

// pasteboardDataArgs writes a copy's portable items into dir and returns
// the write script's "data" arguments.
func pasteboardDataArgs(d *clipdata.Data, dir string) ([]string, error) {
	var args []string
	seen := map[string]bool{}
	for _, item := range d.Items {
		uti, name, ok := pasteboardType(item.Format)
		if !ok || seen[item.Format] {
			continue // windows: formats and anything unknown
		}
		seen[item.Format] = true
		payload := item.Data
		if item.Format == clipdata.HTML {
			payload = htmlWithCharset(payload)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, payload, 0o600); err != nil {
			return nil, err
		}
		args = append(args, "data", uti, path)
	}
	return args, nil
}

// pasteboardFileArgs returns the write script's "file" arguments: the
// top-level entries of a received copy's files, which are already in
// d.FilesDir.
func pasteboardFileArgs(d *clipdata.Data) ([]string, error) {
	if len(d.Files) == 0 {
		return nil, nil
	}
	if d.FilesDir == "" {
		return nil, errors.New("the copy's files were not received")
	}
	top, err := clipdata.WriteFiles(d, d.FilesDir) // leaves received files in place
	if err != nil {
		return nil, err
	}
	var args []string
	for _, path := range top {
		args = append(args, "file", path)
	}
	return args, nil
}

// htmlWithCharset makes sure Mac apps read the UTF-8 HTML as UTF-8: without
// a charset near the start, AppKit's HTML import may assume Latin-1.
func htmlWithCharset(html []byte) []byte {
	head := html[:min(len(html), 1024)]
	if bytes.Contains(bytes.ToLower(head), []byte("charset")) {
		return html
	}
	return append([]byte(`<meta charset="utf-8">`), html...)
}

// osascriptArgs is the osascript command line for a script and its
// arguments.
func osascriptArgs(script string, args ...string) []string {
	return append([]string{"-l", "JavaScript", "-e", script}, args...)
}

func runOsascript(ctx context.Context, script string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", osascriptArgs(script, args...)...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return nil, errors.New(detail)
		}
		return nil, err
	}
	return bytes.TrimSpace(stdout.Bytes()), nil
}

// pasteboardRead is what the read script found on the pasteboard.
type pasteboardRead struct {
	Change int64 `json:"change"`
	Items  []struct {
		Type string `json:"type"`
		Path string `json:"path"`
	} `json:"items"`
	Files []string `json:"files"`
}

func parsePasteboardRead(output []byte) (pasteboardRead, error) {
	var read pasteboardRead
	if err := json.Unmarshal(output, &read); err != nil {
		return read, fmt.Errorf("could not read the Mac clipboard: %w", err)
	}
	return read, nil
}

// outgoingData turns a pasteboard reading into a copy for the Work PC.
// Copied files go as files only: the names and icon Finder adds as text and
// image would only get in the way on the Work PC.
func outgoingData(read pasteboardRead) (*clipdata.Data, error) {
	d := &clipdata.Data{}
	if len(read.Files) > 0 {
		d.Files, d.Omitted = clipboardFiles(read.Files)
		if len(d.Files) > 0 || len(d.Omitted) > 0 {
			return d, nil
		}
	}
	for _, item := range read.Items {
		format, ok := clipboardFormat(item.Type)
		if !ok {
			continue
		}
		data, err := os.ReadFile(item.Path)
		if err != nil {
			return nil, err
		}
		d.Items = append(d.Items, clipdata.Item{Format: format, Data: data})
	}
	return d, nil
}

// clipboardFiles lists copied files and folders (folders walked, a folder
// before its contents) with relative "/" paths, streaming each file from
// where it is. Entries whose names Windows does not allow, links and
// special files are left out; the first two are named in omitted.
func clipboardFiles(paths []string) (files []clipdata.File, omitted []string) {
	seen := map[string]bool{}
	for _, top := range paths {
		top = filepath.Clean(top)
		base := filepath.Base(top)
		_ = filepath.WalkDir(top, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				omitted = append(omitted, filepath.Base(path)+" (could not be read)")
				if entry != nil && entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			rel, relErr := filepath.Rel(top, path)
			if relErr != nil {
				return nil
			}
			name := base
			if rel != "." {
				name = base + "/" + filepath.ToSlash(rel)
			}
			if entry.Name() == ".DS_Store" {
				return nil
			}
			clean, cleanErr := clipdata.CleanPath(name)
			if cleanErr != nil || clean != name || seen[name] {
				reason := " (name not allowed on Windows)"
				if seen[name] {
					reason = " (same name as another copied item)"
				}
				omitted = append(omitted, name+reason)
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			switch {
			case entry.IsDir():
				seen[name] = true
				files = append(files, clipdata.File{Path: name, Dir: true})
			case entry.Type().IsRegular():
				info, infoErr := entry.Info()
				if infoErr != nil {
					omitted = append(omitted, name+" (could not be read)")
					return nil
				}
				seen[name] = true
				files = append(files, clipdata.File{Path: name, Source: path, Size: info.Size()})
			}
			return nil
		})
	}
	return files, omitted
}

// macPasteboard tracks this agent's use of the general pasteboard.
type macPasteboard struct {
	mu sync.Mutex
	// current is the folder of the received copy now on the pasteboard.
	current string
	// ownChange is the change count of the agent's last write.
	ownChange int64
	// lastDigest is the last copy sent or received, so it is not sent back.
	lastDigest [32]byte
	hasDigest  bool
}

var pasteboard macPasteboard

// errNothingToPaste says a copy holds only formats a Mac cannot use.
var errNothingToPaste = errors.New("the copy holds only Windows app data that has no Mac equivalent")

// put places a received copy on the pasteboard and then deletes the
// previous copy's folder.
func (p *macPasteboard) put(ctx context.Context, d *clipdata.Data) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	keep := d.FilesDir
	if len(d.Files) == 0 {
		keep = ""
	}
	itemsDir, err := newClipboardDir("items-")
	if err != nil {
		return err
	}
	// The pasteboard holds the item bytes once the script returns.
	defer os.RemoveAll(itemsDir)
	args, err := pasteboardDataArgs(d, itemsDir)
	if err == nil {
		var fileArgs []string
		fileArgs, err = pasteboardFileArgs(d)
		args = append(args, fileArgs...)
	}
	if err == nil && len(args) == 0 {
		err = errNothingToPaste
	}
	var output []byte
	if err == nil {
		output, err = runOsascript(ctx, pasteboardWriteScript, args...)
	}
	if err != nil {
		if d.FilesDir != "" {
			_ = os.RemoveAll(d.FilesDir)
		}
		return err
	}
	if change, parseErr := strconv.ParseInt(string(output), 10, 64); parseErr == nil {
		p.ownChange = change
	}
	p.lastDigest, p.hasDigest = d.Digest(), true
	if p.current != "" && p.current != keep {
		_ = os.RemoveAll(p.current)
	}
	if keep == "" && d.FilesDir != "" {
		_ = os.RemoveAll(d.FilesDir)
	}
	p.current = keep
	return nil
}

// read reads the pasteboard after change count change, or returns nil when
// the change is the agent's own write, nothing portable is on it, or it is
// the copy last sent or received.
func (p *macPasteboard) read(ctx context.Context, change int64) (*clipdata.Data, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if change == p.ownChange {
		return nil, nil
	}
	dir, err := newClipboardDir("out-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	output, err := runOsascript(ctx, pasteboardReadScript, dir)
	if err != nil {
		return nil, fmt.Errorf("could not read the Mac clipboard: %w", err)
	}
	read, err := parsePasteboardRead(output)
	if err != nil {
		return nil, err
	}
	if read.Change == p.ownChange {
		return nil, nil
	}
	d, err := outgoingData(read)
	if err != nil || d.Empty() {
		return nil, err
	}
	digest := d.Digest()
	if p.hasDigest && digest == p.lastDigest {
		return nil, nil
	}
	p.lastDigest, p.hasDigest = digest, true
	return d, nil
}

// dialClipboard opens the clipboard channel's relay connection, giving up
// on connecting after 30 seconds; the connection itself lives until closed.
func dialClipboard(ctx context.Context, cfg config) (io.ReadWriteCloser, error) {
	dialCtx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(30*time.Second, cancel)
	conn, _, err := dialRelayService(dialCtx, cfg, tunnel.ServiceClipboard)
	if !timer.Stop() && err == nil {
		_ = conn.Close()
		err = errors.New("timed out connecting to the clipboard service")
	}
	if err != nil {
		cancel()
		return nil, err
	}
	return &cancelOnClose{Conn: conn, cancel: cancel}, nil
}

type cancelOnClose struct {
	net.Conn
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.Conn.Close()
	c.cancel()
	return err
}

// clipboardUnavailableText explains a clipboard channel that cannot open.
func clipboardUnavailableText(err error) string {
	if err != nil && strings.Contains(err.Error(), "does not confirm support for service") {
		return "Clipboard sync needs a newer relay. The screen still works."
	}
	if err == nil {
		return "Clipboard sync is not available."
	}
	return "Clipboard sync is not available: " + err.Error()
}

func clipboardDirection(outgoing bool) string {
	if outgoing {
		return "out"
	}
	return "in"
}

// onClipboardEvent forwards clipboard progress and results to the page.
func (s *macScreenSocket) onClipboardEvent(event screenview.ClipboardEvent) {
	direction := clipboardDirection(event.Outgoing)
	switch event.Kind {
	case screenview.ClipboardProgress:
		s.queueJSON(map[string]any{"type": "clipboard_progress", "direction": direction, "text": event.ProgressText()})
	case screenview.ClipboardApplied:
		s.queueJSON(map[string]any{"type": "clipboard_copied", "direction": direction, "summary": event.Summary, "omitted": []string{}})
	case screenview.ClipboardFailed:
		message := "the copy failed"
		if event.Err != nil {
			message = event.Err.Error()
		}
		log.Printf("clipboard copy failed direction=%s summary=%q: %s", direction, event.Summary, message)
		s.queueJSON(map[string]any{"type": "error", "for": "clipboard", "direction": direction, "summary": event.Summary, "error": message})
	case screenview.ClipboardUnavailable:
		log.Printf("clipboard channel unavailable: %v", event.Err)
		s.queueJSON(map[string]any{"type": "error", "for": "clipboard_unavailable", "error": clipboardUnavailableText(event.Err)})
	}
}

// onClipboard puts a copy made on the Work PC on the Mac's pasteboard and
// tells the page what was copied.
func (s *macScreenSocket) onClipboard(d *clipdata.Data) {
	s.mu.Lock()
	off := s.clipSyncOff
	s.mu.Unlock()
	if off || d.Empty() {
		if d != nil && d.FilesDir != "" {
			_ = os.RemoveAll(d.FilesDir)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := pasteboard.put(ctx, d); err != nil {
		log.Printf("clipboard copy from the Work PC failed: %v", err)
		s.queueJSON(map[string]any{"type": "error", "for": "clipboard", "direction": "in", "summary": d.Summary(), "error": err.Error()})
		return
	}
	omitted := d.Omitted
	if omitted == nil {
		omitted = []string{}
	}
	log.Printf("clipboard copied from the Work PC: %s (%d bytes)", d.Summary(), d.Size())
	s.queueJSON(map[string]any{"type": "clipboard_copied", "direction": "in", "summary": d.Summary(), "omitted": omitted})
}

// setClipboardSync turns clipboard sync on or off. The choice is remembered
// for later sessions, which start with sync on.
func (s *macScreenSocket) setClipboardSync(ctx context.Context, client *screenview.LiveClient, enable bool) {
	s.mu.Lock()
	s.clipSyncOff = !enable
	s.mu.Unlock()
	if client != nil && !client.Legacy() && client.HasCapability(screenview.CapabilityClipboardSync) {
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := client.SetClipboardSync(callCtx, enable); err != nil && s.currentClient() == client {
			s.failFor("clipboard_sync", err)
		}
		cancel()
	}
	s.pushState()
}

// updateClipboardWatch runs the pasteboard watcher exactly while this page
// controls a Work PC that syncs its clipboard and sync is on.
func (s *macScreenSocket) updateClipboardWatch(client *screenview.LiveClient, controlActive bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wanted := client != nil && s.client == client && controlActive && !s.clipSyncOff &&
		!client.Legacy() && client.HasCapability(screenview.CapabilityClipboardSync)
	if wanted && s.watchClient == client {
		return
	}
	if s.watchCancel != nil {
		s.watchCancel()
		s.watchCancel, s.watchClient = nil, nil
	}
	if !wanted {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.watchCancel, s.watchClient = cancel, client
	go func() {
		select {
		case <-client.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	go s.watchPasteboard(ctx, client)
}

// watchPasteboard sends each new Mac copy to the Work PC until ctx ends.
// The copy already on the pasteboard when it starts is not sent.
func (s *macScreenSocket) watchPasteboard(ctx context.Context, client *screenview.LiveClient) {
	for ctx.Err() == nil {
		err := s.runPasteboardWatcher(ctx, client)
		if ctx.Err() != nil {
			return
		}
		log.Printf("pasteboard watcher ended: %v; restarting in 5 s", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *macScreenSocket) runPasteboardWatcher(ctx context.Context, client *screenview.LiveClient) error {
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", osascriptArgs(pasteboardWatchScript)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	changes := make(chan int64, 1)
	go func() {
		defer close(changes)
		scanner := bufio.NewScanner(stdout)
		first := true
		for scanner.Scan() {
			change, err := strconv.ParseInt(strings.TrimSpace(scanner.Text()), 10, 64)
			if err != nil {
				continue // the "." keepalive
			}
			if first {
				first = false // what was on the pasteboard before
				continue
			}
			// Keep only the newest change while a copy is being read.
			select {
			case <-changes:
			default:
			}
			changes <- change
		}
	}()
	for change := range changes {
		s.sendPasteboard(ctx, client, change)
	}
	err = cmd.Wait()
	if detail := strings.TrimSpace(stderr.String()); detail != "" {
		err = fmt.Errorf("%v: %s", err, detail)
	}
	return err
}

// sendPasteboard reads the pasteboard after a change and sends it. Sending
// runs in the background: a newer copy replaces one still in flight.
func (s *macScreenSocket) sendPasteboard(ctx context.Context, client *screenview.LiveClient, change int64) {
	d, err := pasteboard.read(ctx, change)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("clipboard read failed: %v", err)
			s.queueJSON(map[string]any{"type": "error", "for": "clipboard", "direction": "out", "error": err.Error()})
		}
		return
	}
	if d == nil {
		return
	}
	log.Printf("clipboard copy to the Work PC: %s (%d bytes)", d.Summary(), d.Size())
	go func() {
		if err := client.SendClipboard(ctx, d); err != nil && ctx.Err() == nil {
			s.queueJSON(map[string]any{"type": "error", "for": "clipboard", "direction": "out", "summary": d.Summary(), "error": err.Error()})
		}
	}()
}
