//go:build windows

package screenview

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"deskferry/internal/clipdata"
	"deskferry/internal/winclip"
)

// WindowsClipboard is a Windows PC's clipboard for clipboard sync. Files of
// received copies go in folders under Root; only the latest copy's folder is
// kept once it is on the clipboard.
type WindowsClipboard struct {
	Root string

	mu   *sync.Mutex
	last *string
	// user reads and writes through the signed-in user's clipboard process
	// when this process runs as LocalSystem (see clipboard_user_windows.go).
	user *sessionUserClipboard
}

// NewWindowsClipboard returns the clipboard with received files under root.
// Folders left from earlier runs more than a day ago are removed; newer ones
// may belong to another session's clipboard.
func NewWindowsClipboard(root string) *WindowsClipboard {
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
				_ = os.RemoveAll(filepath.Join(root, entry.Name()))
			}
		}
	}
	return &WindowsClipboard{Root: root, mu: &sync.Mutex{}, last: new(string)}
}

// NewSessionClipboard is NewWindowsClipboard for the screen helper: running
// as LocalSystem, it uses the clipboard as the session's signed-in user.
func NewSessionClipboard(root string) *WindowsClipboard {
	c := NewWindowsClipboard(root)
	if runningAsLocalSystem() {
		c.user = &sessionUserClipboard{}
	}
	return c
}

func (c *WindowsClipboard) userClient() *userClipboardClient {
	if c.user == nil {
		return nil
	}
	return c.user.get()
}

// WorkClipboardRoot holds files a viewer copied to this Work PC.
func WorkClipboardRoot() string {
	base := os.Getenv("ProgramData")
	if base == "" {
		base = `C:\ProgramData`
	}
	return filepath.Join(base, "DeskFerry", "clipboard")
}

func (c *WindowsClipboard) Watch(ctx context.Context) (<-chan struct{}, error) {
	return winclip.Watch(ctx)
}

func (c *WindowsClipboard) Read() (*clipdata.Data, error) {
	if client := c.userClient(); client != nil {
		data, err := client.read()
		if err == nil {
			return data, nil
		}
		log.Printf("clipboard sync: reading as the user failed, reading as LocalSystem: %v", err)
	}
	return winclip.Read()
}

func (c *WindowsClipboard) write(data *clipdata.Data, filesDir string) error {
	if client := c.userClient(); client != nil {
		err := client.write(data, filesDir)
		if err == nil || client.alive() {
			return err
		}
		log.Printf("clipboard sync: writing as the user failed, writing as LocalSystem: %v", err)
	}
	return winclip.Write(data, filesDir)
}

func (c *WindowsClipboard) Sequence() uint32 { return winclip.Sequence() }

func (c *WindowsClipboard) FilesDir() (string, error) {
	dir := filepath.Join(c.Root, strconv.FormatInt(time.Now().UnixNano(), 36))
	return dir, os.MkdirAll(dir, 0o755)
}

func (c *WindowsClipboard) Write(data *clipdata.Data) error {
	if err := c.write(data, data.FilesDir); err != nil {
		if data.FilesDir != "" {
			_ = os.RemoveAll(data.FilesDir)
		}
		return err
	}
	if data.FilesDir != "" {
		c.mu.Lock()
		previous := *c.last
		*c.last = data.FilesDir
		c.mu.Unlock()
		if previous != "" && previous != data.FilesDir {
			_ = os.RemoveAll(previous)
		}
	}
	return nil
}
