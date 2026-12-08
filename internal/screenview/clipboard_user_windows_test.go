//go:build windows

package screenview

import (
	"encoding/gob"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"deskferry/internal/clipdata"
)

// TestUserClipboardProcessServesTheHelper runs the user's clipboard process
// in this process over pipes: a read with a copied file, opening that file
// through a duplicated handle, a write, and an error coming back.
func TestUserClipboardProcessServesTheHelper(t *testing.T) {
	file := filepath.Join(t.TempDir(), "copied.txt")
	if err := os.WriteFile(file, []byte("file content"), 0o644); err != nil {
		t.Fatal(err)
	}
	var written *clipdata.Data
	var writtenDir string
	failWrite := false
	ops := userClipboardOps{
		read: func() (*clipdata.Data, error) {
			return &clipdata.Data{
				Items: []clipdata.Item{{Format: clipdata.Text, Data: []byte("hello")}},
				Files: []clipdata.File{{Path: "copied.txt", Source: file, Size: 12}},
			}, nil
		},
		write: func(d *clipdata.Data, dir string) error {
			if failWrite {
				return errors.New("clipboard busy")
			}
			written, writtenDir = d, dir
			return nil
		},
	}
	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serveUserClipboard(toServer, fromServer, ops); fromServer.Close() }()
	client := &userClipboardClient{enc: gob.NewEncoder(fromClient), dec: gob.NewDecoder(toClient), process: windows.CurrentProcess()}

	data, err := client.read()
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := data.Item(clipdata.Text); string(text) != "hello" || len(data.Files) != 1 {
		t.Fatalf("read %+v", data)
	}
	in, err := data.Files[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(in)
	in.Close()
	if err != nil || string(content) != "file content" {
		t.Fatalf("file read %q %v", content, err)
	}
	if err := client.write(&clipdata.Data{Items: []clipdata.Item{{Format: clipdata.Text, Data: []byte("back")}}}, `C:\dir`); err != nil {
		t.Fatal(err)
	}
	if text, _ := written.Item(clipdata.Text); string(text) != "back" || writtenDir != `C:\dir` {
		t.Fatalf("wrote %+v in %q", written, writtenDir)
	}
	failWrite = true
	if err := client.write(&clipdata.Data{}, ""); err == nil || err.Error() != "clipboard busy" || !client.alive() {
		t.Fatalf("write error %v alive %t", err, client.alive())
	}
	if _, err := client.open(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("opened a missing file")
	}
	fromClient.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := client.read(); err == nil || client.alive() {
		t.Fatalf("read after the process ended: %v", err)
	}
}
