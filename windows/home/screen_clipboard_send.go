//go:build windows

package homewindows

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
	"deskferry/internal/winclip"
)

// dialClipboard opens the clipboard channel's relay connection for a
// session. It gives up quickly: an older relay without the "clipboard"
// service answers with an error rather than an echo.
//
// The 30 seconds bound only the connecting: the connection lives as long as
// the context it was opened with, so that context stays alive until the
// connection is closed (cancelling it closed the channel at once).
func (v *screenViewer) dialClipboard(ctx context.Context) (io.ReadWriteCloser, error) {
	return dialClipboardChannel(ctx, func(dialCtx context.Context) (net.Conn, error) {
		conn, _, err := dialRelayService(dialCtx, v.cfg, tunnel.ServiceClipboard)
		return conn, err
	}, 30*time.Second)
}

// dialClipboardChannel connects with dial, giving up after timeout, and ties
// the connection's context to the connection: it ends when it is closed.
func dialClipboardChannel(ctx context.Context, dial func(context.Context) (net.Conn, error), timeout time.Duration) (io.ReadWriteCloser, error) {
	dialCtx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(timeout, cancel)
	conn, err := dial(dialCtx)
	if !timer.Stop() && err == nil {
		_ = conn.Close()
		err = errors.New("timed out connecting to the clipboard service")
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("the relay could not open the clipboard channel (it may need updating): %w", err)
	}
	return &closeCancels{Conn: conn, cancel: cancel}, nil
}

// closeCancels ends a connection's context when the connection is closed.
type closeCancels struct {
	net.Conn
	cancel context.CancelFunc
}

func (c *closeCancels) Close() error {
	err := c.Conn.Close()
	c.cancel()
	return err
}

// onClipboardEvent shows clipboard sync's progress and results.
func (v *screenViewer) onClipboardEvent(event screenview.ClipboardEvent) {
	switch event.Kind {
	case screenview.ClipboardProgress:
		v.setStatus(event.ProgressText() + "...")
		v.showBarNotice(event.ProgressText()+"...", 0)
		v.clip.mu.Lock()
		v.clip.noticeShown = true
		v.clip.mu.Unlock()
	case screenview.ClipboardApplied:
		text := fmt.Sprintf("Copied %s to the Work PC.", event.Summary)
		v.owner.appendLog("%s", text)
		v.setStatus(text)
		v.endBarNotice(text)
	case screenview.ClipboardFailed:
		text := "Clipboard sync failed: " + event.Err.Error()
		if event.Outgoing {
			text = "Could not copy to the Work PC: " + event.Err.Error()
		}
		v.owner.appendLog("%s.", text)
		v.setStatus(text)
		v.endBarNotice(text)
	case screenview.ClipboardUnavailable:
		v.clip.mu.Lock()
		shown := v.clip.unavailableShown
		v.clip.unavailableShown = true
		v.clip.mu.Unlock()
		v.owner.appendLog("Clipboard sync is unavailable: %v.", event.Err)
		if !shown {
			v.setStatus("Clipboard sync is unavailable: " + event.Err.Error())
		}
	}
}

// endBarNotice replaces a transfer's progress note in full screen with how it
// ended; a copy that finished within a second shows no note at all.
func (v *screenViewer) endBarNotice(text string) {
	v.clip.mu.Lock()
	shown := v.clip.noticeShown
	v.clip.noticeShown = false
	v.clip.mu.Unlock()
	if shown {
		v.showBarNotice(text, barNoticeLinger)
	}
}

// watchLocalClipboard sends each copy made on this PC to the Work PC while
// this viewer is in control with clipboard sync on.
func (v *screenViewer) watchLocalClipboard(ctx context.Context, client *screenview.LiveClient) {
	if !client.HasCapability(screenview.CapabilityClipboardSync) {
		return
	}
	changes, err := winclip.Watch(ctx)
	if err != nil {
		v.owner.appendLog("Clipboard sync cannot watch this PC's clipboard: %v.", err)
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
		}
		// Programs often set several formats in a row; take the last.
		settle := time.NewTimer(150 * time.Millisecond)
	wait:
		for {
			select {
			case <-ctx.Done():
				settle.Stop()
				return
			case <-changes:
				settle.Reset(150 * time.Millisecond)
			case <-settle.C:
				break wait
			}
		}
		if !v.controlling.Load() || !v.autoCopyOn() || !client.ClipboardAvailable() {
			continue
		}
		v.clip.mu.Lock()
		own := v.clip.ownSeq
		v.clip.mu.Unlock()
		if winclip.Sequence() == own {
			continue // the copy that just arrived from the Work PC
		}
		data, err := winclip.Read()
		if err != nil {
			v.owner.appendLog("Could not read this PC's clipboard to sync: %v.", err)
			continue
		}
		if data == nil {
			continue
		}
		digest := data.Digest()
		v.clip.mu.Lock()
		same := digest == v.clip.lastDigest
		v.clip.lastDigest = digest
		v.clip.mu.Unlock()
		if same {
			continue
		}
		go func() {
			if err := client.SendClipboard(ctx, data); err != nil && ctx.Err() == nil {
				v.onClipboardEvent(screenview.ClipboardEvent{Kind: screenview.ClipboardFailed, Outgoing: true, Summary: data.Summary(), Err: err})
			}
		}()
	}
}
