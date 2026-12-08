//go:build windows

package screenview

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestManualWindowsClipboardWatch watches this PC's real clipboard through
// WindowsClipboard, sets it from another process (as a user's copy does) and
// checks the change is seen and read. It changes the clipboard, so it runs
// only with DESKFERRY_CLIPBOARD_TEST=1.
func TestManualWindowsClipboardWatch(t *testing.T) {
	if os.Getenv("DESKFERRY_CLIPBOARD_TEST") != "1" {
		t.Skip("set DESKFERRY_CLIPBOARD_TEST=1 to use this PC's clipboard")
	}
	clipboard := NewWindowsClipboard(t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	changes, err := clipboard.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := clipboard.Sequence()
	if out, err := exec.Command("powershell", "-NoProfile", "-Command", "Set-Clipboard -Value 'watch check'").CombinedOutput(); err != nil {
		t.Fatalf("set the clipboard: %v %s", err, out)
	}
	select {
	case <-changes:
		t.Logf("change seen; sequence %d -> %d", before, clipboard.Sequence())
	case <-time.After(5 * time.Second):
		t.Fatalf("no change seen; sequence %d -> %d", before, clipboard.Sequence())
	}
	data, err := clipboard.Read()
	if err != nil || data == nil {
		t.Fatalf("read: %v %v", data, err)
	}
	t.Logf("read %s: %v", data.Summary(), data.Items[0].Format)
}

// TestManualSessionSendsRealCopies runs a session whose Work side is this
// PC's real clipboard and checks a copy made by another process reaches the
// viewer.
func TestManualSessionSendsRealCopies(t *testing.T) {
	if os.Getenv("DESKFERRY_CLIPBOARD_TEST") != "1" {
		t.Skip("set DESKFERRY_CLIPBOARD_TEST=1 to use this PC's clipboard")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := startClipboardSessionWith(t, ctx, NewWindowsClipboard(t.TempDir()))
	if err := s.client.SetControl(ctx, true, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if out, err := exec.Command("powershell", "-NoProfile", "-Command", "Set-Clipboard -Value 'session copy check'").CombinedOutput(); err != nil {
		t.Fatalf("set the clipboard: %v %s", err, out)
	}
	select {
	case data := <-s.received:
		text, _ := data.Item("text/plain")
		t.Logf("received %s: %q", data.Summary(), text)
	case <-time.After(10 * time.Second):
		t.Fatal("the copy never reached the viewer")
	}
}
