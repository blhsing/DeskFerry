//go:build windows

package screenview

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestMatchWindow(t *testing.T) {
	list := []WindowInfo{
		{ID: "0x10", App: "chrome.exe", Title: "Claude - Google Chrome"},
		{ID: "0x20", App: "claude.exe", Title: "Claude"},
		{ID: "0x30", App: "excel.exe", Title: "Book1 - Excel"},
	}
	for _, test := range []struct {
		query string
		want  int
		ok    bool
	}{
		{"0x30", 2, true},
		{"0X20", 1, true},
		{"claude", 1, true}, // the app wins over a title containing it
		{"Claude.EXE", 1, true},
		{"book1", 2, true}, // title text
		{"Google", 0, true},
		{"0x99", 0, false},
		{"word", 0, false},
		{"", 0, false},
	} {
		got, ok := matchWindow(list, test.query)
		if ok != test.ok || (ok && got != test.want) {
			t.Errorf("matchWindow(%q) = %d, %v; want %d, %v", test.query, got, ok, test.want, test.ok)
		}
	}
}

func TestCappedBuffer(t *testing.T) {
	buffer := &cappedBuffer{limit: 5}
	_, _ = buffer.Write([]byte("abc"))
	_, _ = buffer.Write([]byte("defg"))
	_, _ = buffer.Write([]byte("h"))
	if buffer.buf.String() != "abcde" || !buffer.truncated {
		t.Fatalf("kept %q truncated=%v; want abcde, true", buffer.buf.String(), buffer.truncated)
	}
}

// TestManualUIActionsOnNotepad opens Notepad on this PC, switches to it,
// fills its text through UI Automation, reads it back, and runs an app
// automation script that uses a COM object. Set DESKFERRY_MANUAL_UIACTIONS=1.
func TestManualUIActionsOnNotepad(t *testing.T) {
	if os.Getenv("DESKFERRY_MANUAL_UIACTIONS") == "" {
		t.Skip("set DESKFERRY_MANUAL_UIACTIONS=1 to open Notepad on this PC")
	}
	notepad := exec.Command("notepad.exe")
	if err := notepad.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = notepad.Process.Kill() }()
	var hwnd uintptr
	deadline := time.Now().Add(10 * time.Second)
	for hwnd == 0 && time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
		for _, window := range listAppWindows() {
			if window.info.App == "notepad.exe" && window.info.PID == uint32(notepad.Process.Pid) {
				hwnd = window.hwnd
			}
		}
	}
	if hwnd == 0 {
		t.Fatal("Notepad's window did not appear in list_windows")
	}
	info := windowInfo(hwnd)
	t.Logf("notepad window %s %q", info.ID, info.Title)
	if err := activateAppWindow(hwnd); err != nil {
		t.Fatalf("activate: %v", err)
	}
	started := time.Now()
	nodes, err := runUIAutomation("find", Command{Text: "Text editor", Window: info.ID, Max: 5})
	t.Logf("find took %s: %+v", time.Since(started), nodes)
	if err != nil {
		t.Fatal(err)
	}
	// The editor: by role, in that window.
	edit := &ElementRef{Role: "Document", Window: info.ID}
	if _, err := runUIAction("text", Command{Element: edit}); err != nil {
		edit = &ElementRef{Role: "Edit", Window: info.ID}
	}
	result, err := runUIAction("set_value", Command{Element: edit, Value: "Hello from DeskFerry UI Automation"})
	if err != nil {
		t.Fatalf("set_value: %v", err)
	}
	t.Logf("set_value: %+v", result.Element)
	started = time.Now()
	read, err := runUIAction("text", Command{Element: edit})
	t.Logf("text took %s: %q", time.Since(started), read.Text)
	if err != nil || !strings.Contains(read.Text, "Hello from DeskFerry") {
		t.Fatalf("text = %q, %v", read.Text, err)
	}
	if read.Element.Ref == "" {
		t.Fatal("no ref came back")
	}
	if _, err := runUIAction("focus", Command{Element: &ElementRef{Ref: read.Element.Ref, Window: info.ID}}); err != nil {
		t.Fatalf("focus by ref: %v", err)
	}
	host := &liveHost{}
	automation, err := host.RunAutomation(context.Background(), "$shell = New-Object -ComObject Shell.Application\n$shell.Windows().Count | Out-Null\n(New-Object -ComObject WScript.Network).ComputerName", 30*time.Second)
	t.Logf("automation: %+v %v", automation, err)
	if err != nil || automation.ExitCode != 0 || !strings.EqualFold(strings.TrimSpace(automation.Output), os.Getenv("COMPUTERNAME")) {
		t.Fatalf("automation result %+v, %v", automation, err)
	}
	timed, err := host.RunAutomation(context.Background(), "Start-Sleep -Seconds 30", 2*time.Second)
	if err != nil || !timed.TimedOut {
		t.Fatalf("a long script was not stopped: %+v, %v", timed, err)
	}
}
