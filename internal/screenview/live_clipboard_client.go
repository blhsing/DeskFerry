package screenview

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"deskferry/internal/clipdata"
)

// clipboardClient is the viewer's end of a session's clipboard channel.
type clipboardClient struct {
	mu     sync.Mutex
	peer   *clipboardPeer
	syncOn bool
	queue  chan *clipdata.Data
	// outgoing names copies in flight, for their applied/failed reports.
	outgoing map[uint32]string
}

// defaultClipboardFilesDir makes a folder for a received copy's files under
// the temporary folder.
func defaultClipboardFilesDir() (string, error) {
	dir := filepath.Join(os.TempDir(), "DeskFerry", "clipboard", strconv.FormatInt(time.Now().UnixNano(), 36))
	return dir, os.MkdirAll(dir, 0o755)
}

func (c *LiveClient) clipboardEvent(event ClipboardEvent) {
	if c.opts.OnClipboardEvent != nil {
		c.opts.OnClipboardEvent(event)
	}
}

// runClipboardChannel keeps the session's clipboard channel open until the
// session ends, reconnecting with a growing delay when it drops.
func (c *LiveClient) runClipboardChannel(token string) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-c.done
		cancel()
	}()
	delay := 2 * time.Second
	reported := false
	for ctx.Err() == nil {
		started := time.Now()
		err := c.openClipboardChannel(ctx, token)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !reported {
			c.clipboardEvent(ClipboardEvent{Kind: ClipboardUnavailable, Err: err})
			reported = true
		}
		if time.Since(started) > time.Minute {
			delay, reported = 2*time.Second, false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func (c *LiveClient) openClipboardChannel(ctx context.Context, token string) error {
	rw, err := c.opts.DialClipboard(ctx)
	if err != nil {
		return err
	}
	defer rw.Close()
	go func() {
		<-ctx.Done()
		_ = rw.Close()
	}()
	handshake, err := newClientHandshake(c.opts.ScreenKey)
	if err != nil {
		return err
	}
	hello, _ := json.Marshal(clipboardHello{Protocol: ClipboardProtocol, Token: token, ClientHello: base64.RawURLEncoding.EncodeToString(handshake.hello)})
	if _, err := rw.Write(append(hello, '\n')); err != nil {
		return err
	}
	reader := bufio.NewReaderSize(rw, 64<<10)
	line, err := readLine(reader, 8<<10)
	if err != nil {
		return fmt.Errorf("the Work PC did not open the clipboard channel: %w", err)
	}
	var reply clipboardHelloReply
	if err := json.Unmarshal(line, &reply); err != nil {
		return errors.New("the Work PC sent an invalid clipboard channel reply")
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	serverHello, err := base64.RawURLEncoding.DecodeString(reply.ServerHello)
	if err != nil {
		return err
	}
	keys, finish, err := handshake.finish(serverHello)
	if err != nil {
		return err
	}
	conn, err := newRecordConn(reader, rw, keys.c2s, keys.s2c)
	if err != nil {
		return err
	}
	if err := conn.WriteRecord(recFinish, finish); err != nil {
		return err
	}
	peer := &clipboardPeer{conn: conn, out: newRecordQueue(conn)}
	defer peer.out.stop()
	defer peer.in.reset()
	c.clip.mu.Lock()
	c.clip.peer = peer
	syncOn := c.clip.syncOn
	c.clip.mu.Unlock()
	defer func() {
		c.clip.mu.Lock()
		if c.clip.peer == peer {
			c.clip.peer = nil
		}
		c.clip.mu.Unlock()
	}()
	if !syncOn {
		peer.message(clipboardMessage{Type: "sync", Enable: &syncOn})
	}
	newDir := c.opts.ClipboardFilesDir
	if newDir == nil {
		newDir = defaultClipboardFilesDir
	}
	for {
		recordType, payload, err := conn.ReadRecord()
		if err != nil {
			if errors.Is(err, io.EOF) {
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
			case "clipboard":
				if message.Clipboard == nil {
					continue
				}
				summary := headerData(message.Clipboard).Summary()
				err := peer.in.start(message.Clipboard, newDir, func(done, total int64) {
					c.clipboardEvent(ClipboardEvent{Kind: ClipboardProgress, Summary: summary, Done: done, Total: total})
				})
				if err != nil {
					c.clipboardEvent(ClipboardEvent{Kind: ClipboardFailed, Summary: summary, Err: err})
					continue
				}
				if data, _ := peer.in.completeEmpty(); data != nil {
					c.deliverClipboard(data)
				}
			case "applied", "failed":
				c.clip.mu.Lock()
				summary := c.clip.outgoing[message.ID]
				delete(c.clip.outgoing, message.ID)
				c.clip.mu.Unlock()
				if message.Summary != "" {
					summary = message.Summary
				}
				event := ClipboardEvent{Kind: ClipboardApplied, Outgoing: true, Summary: summary}
				if message.Type == "failed" {
					event.Kind, event.Err = ClipboardFailed, errors.New(message.Error)
				}
				c.clipboardEvent(event)
			}
		case recClipboard:
			data, err := peer.in.add(payload)
			if err != nil {
				peer.in.reset()
				c.clipboardEvent(ClipboardEvent{Kind: ClipboardFailed, Err: err})
				continue
			}
			if data != nil {
				c.deliverClipboard(data)
			}
		}
	}
}

// deliverClipboard hands finished copies to OnClipboard in order, keeping
// only the newest one waiting.
func (c *LiveClient) deliverClipboard(data *clipdata.Data) {
	for {
		select {
		case c.clip.queue <- data:
			return
		default:
		}
		select {
		case old := <-c.clip.queue:
			if old.FilesDir != "" {
				_ = os.RemoveAll(old.FilesDir)
			}
		default:
		}
	}
}

func (c *LiveClient) clipboardDeliveryLoop() {
	for {
		select {
		case <-c.done:
			return
		case data := <-c.clip.queue:
			c.opts.OnClipboard(data)
		}
	}
}

// ClipboardAvailable reports whether the clipboard channel is open.
func (c *LiveClient) ClipboardAvailable() bool {
	c.clip.mu.Lock()
	defer c.clip.mu.Unlock()
	return c.clip.peer != nil
}

// SetClipboardSync turns clipboard sync on or off for this session, both
// ways; it is on by default.
func (c *LiveClient) SetClipboardSync(ctx context.Context, enable bool) error {
	c.clip.mu.Lock()
	c.clip.syncOn = enable
	peer := c.clip.peer
	c.clip.mu.Unlock()
	if peer != nil {
		peer.message(clipboardMessage{Type: "sync", Enable: &enable})
	}
	return nil
}

// SendClipboard sends a copy made on this PC to the Work PC, which puts it
// on its clipboard while this viewer is in control with sync on. It returns
// when the copy has been sent, or a newer copy replaced it; whether the Work
// PC applied it arrives as a ClipboardApplied or ClipboardFailed event, and a
// transfer that runs for a second or more reports ClipboardProgress events.
func (c *LiveClient) SendClipboard(ctx context.Context, data *clipdata.Data) error {
	c.clip.mu.Lock()
	peer := c.clip.peer
	c.clip.mu.Unlock()
	if peer == nil {
		return errors.New("the clipboard channel is not open")
	}
	summary := data.Summary()
	c.clip.mu.Lock()
	if c.clip.outgoing == nil {
		c.clip.outgoing = map[uint32]string{}
	}
	c.clip.outgoing[peer.nextID.Load()+1] = summary
	c.clip.mu.Unlock()
	err := peer.send(data, func(done, total int64) {
		c.clipboardEvent(ClipboardEvent{Kind: ClipboardProgress, Outgoing: true, Summary: summary, Done: done, Total: total})
	})
	if errors.Is(err, errReplaced) {
		return nil
	}
	return err
}
