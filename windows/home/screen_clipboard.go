//go:build windows

package homewindows

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"deskferry/internal/clipdata"
	"deskferry/internal/screenview"
	"deskferry/internal/winclip"
)

// viewerClipboard syncs the clipboard both ways while this viewer is in
// control: copies made on the Work PC land here, and copies made here go to
// the Work PC.
type viewerClipboard struct {
	mu      sync.Mutex
	off     bool
	loaded  bool
	lastDir string
	// ownSeq and lastDigest identify the copy this viewer last put on its
	// clipboard or sent, so it is not sent (back) again.
	ownSeq     uint32
	lastDigest [32]byte
	// unavailableShown limits "clipboard sync unavailable" to once a session.
	unavailableShown bool
	// noticeShown: a transfer's progress is up below the full-screen bar.
	noticeShown bool
}

var clipboardFolderCleanup sync.Once

// clipboardFilesRoot holds files copied from Work PCs, one folder per copy.
func clipboardFilesRoot() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "DeskFerry", "clipboard")
}

func (v *screenViewer) autoCopyOn() bool {
	v.clip.mu.Lock()
	defer v.clip.mu.Unlock()
	if !v.clip.loaded {
		v.clip.off = !*loadViewerToggles(v.cfg.SelectedDestination).ClipboardSync
		v.clip.loaded = true
	}
	return !v.clip.off
}

// toggleAutoCopy turns auto-copy on or off and remembers the choice.
func (v *screenViewer) toggleAutoCopy() {
	on := !v.autoCopyOn()
	v.clip.mu.Lock()
	v.clip.off = !on
	v.clip.mu.Unlock()
	if err := saveViewerToggle(v.cfg.SelectedDestination, func(t *viewerToggles) { t.ClipboardSync = boolOf(on) }); err != nil {
		v.owner.appendLog("Could not save the auto-copy setting: %v.", err)
	}
	if client := v.liveClient(); client != nil && client.HasCapability(screenview.CapabilityClipboardSync) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = client.SetClipboardSync(ctx, on)
		}()
	}
	v.updateControlButtons()
}

// applyAutoCopySetting tells a new session auto-copy is off, if it is.
func (v *screenViewer) applyAutoCopySetting(client *screenview.LiveClient) {
	if v.autoCopyOn() || !client.HasCapability(screenview.CapabilityClipboardSync) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = client.SetClipboardSync(ctx, false)
}

// onClipboard puts a copy made on the Work PC on this PC's clipboard. Its
// files were already received into data.FilesDir.
func (v *screenViewer) onClipboard(data *clipdata.Data) {
	if !v.autoCopyOn() || !v.controlling.Load() {
		if data.FilesDir != "" {
			_ = os.RemoveAll(data.FilesDir)
		}
		return
	}
	if data.Empty() {
		if len(data.Omitted) > 0 {
			v.setStatus("Not copied from the Work PC: " + strings.Join(data.Omitted, "; ") + ".")
		}
		return
	}
	if err := winclip.Write(data, data.FilesDir); err != nil {
		v.owner.appendLog("Could not copy the Work PC's clipboard to this PC: %v.", err)
		v.setStatus("Could not copy the Work PC's clipboard to this PC: " + err.Error())
		v.endBarNotice("Could not copy the Work PC's clipboard to this PC: " + err.Error())
		if data.FilesDir != "" {
			_ = os.RemoveAll(data.FilesDir)
		}
		return
	}
	v.clip.mu.Lock()
	// The watcher must not send this copy back to the Work PC.
	v.clip.ownSeq = winclip.Sequence()
	v.clip.lastDigest = data.Digest()
	previous := v.clip.lastDir
	if data.FilesDir != "" {
		v.clip.lastDir = data.FilesDir
	}
	v.clip.mu.Unlock()
	if previous != "" && data.FilesDir != "" && previous != data.FilesDir {
		_ = os.RemoveAll(previous)
	}
	status := fmt.Sprintf("Copied %s from the Work PC.", data.Summary())
	if len(data.Omitted) > 0 {
		status += " Not copied: " + strings.Join(data.Omitted, "; ") + "."
	}
	v.owner.appendLog("%s", status)
	v.setStatus(status)
	v.endBarNotice(status)
}

// newClipboardFilesDir makes the folder for one received copy's files.
func newClipboardFilesDir() (string, error) {
	clipboardFolderCleanup.Do(func() {
		// Files from earlier runs are no longer on any clipboard.
		_ = os.RemoveAll(clipboardFilesRoot())
	})
	dir := filepath.Join(clipboardFilesRoot(), strconv.FormatInt(time.Now().UnixNano(), 36))
	return dir, os.MkdirAll(dir, 0o755)
}
