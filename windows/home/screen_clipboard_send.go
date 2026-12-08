//go:build windows

package homewindows

import (
	"context"
	"fmt"
	"io"
	"time"

	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
	"deskferry/internal/winclip"
)

// dialClipboard opens the clipboard channel's relay connection for a
// session. It gives up quickly: an older relay without the "clipboard"
// service answers with an error rather than an echo.
func (v *screenViewer) dialClipboard(ctx context.Context) (io.ReadWriteCloser, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, _, err := dialRelayService(dialCtx, v.cfg, tunnel.ServiceClipboard)
	if err != nil {
		return nil, fmt.Errorf("the relay could not open the clipboard channel (it may need updating): %w", err)
	}
	return conn, nil
}

// onClipboardEvent shows clipboard sync's progress and results.
func (v *screenViewer) onClipboardEvent(event screenview.ClipboardEvent) {
	switch event.Kind {
	case screenview.ClipboardProgress:
		v.setStatus(event.ProgressText() + "...")
	case screenview.ClipboardApplied:
		text := fmt.Sprintf("Copied %s to the Work PC.", event.Summary)
		v.owner.appendLog("%s", text)
		v.setStatus(text)
	case screenview.ClipboardFailed:
		text := "Clipboard sync failed: " + event.Err.Error()
		if event.Outgoing {
			text = "Could not copy to the Work PC: " + event.Err.Error()
		}
		v.owner.appendLog("%s.", text)
		v.setStatus(text)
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
