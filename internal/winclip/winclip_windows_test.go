//go:build windows

package winclip

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deskferry/internal/clipdata"
)

// TestClipboardRoundTrip writes text, HTML, RTF, an image, an app format and
// files to this PC's clipboard, reads them back and checks the watcher saw
// the change. It replaces the clipboard, so it runs only with
// DESKFERRY_CLIPBOARD_TEST=1, and puts back what it found.
func TestClipboardRoundTrip(t *testing.T) {
	if os.Getenv("DESKFERRY_CLIPBOARD_TEST") != "1" {
		t.Skip("set DESKFERRY_CLIPBOARD_TEST=1 to use this PC's clipboard")
	}
	saved, err := Read()
	if err != nil {
		t.Fatal(err)
	}
	restoreDir := t.TempDir()
	t.Cleanup(func() {
		if saved != nil && !saved.Empty() {
			_ = Write(saved, filepath.Join(restoreDir, "restore"))
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes, err := Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	img.SetNRGBA(1, 1, color.NRGBA{200, 100, 50, 255})
	var encoded bytes.Buffer
	_ = png.Encode(&encoded, img)
	want := &clipdata.Data{
		Items: []clipdata.Item{
			{Format: clipdata.Text, Data: []byte("報價\t100")},
			{Format: clipdata.HTML, Data: []byte("<html><body><table><tr><td>報價</td><td>100</td></tr></table></body></html>")},
			{Format: clipdata.RTF, Data: []byte(`{\rtf1 quote}`)},
			{Format: clipdata.PNG, Data: encoded.Bytes()},
			{Format: clipdata.WindowsPrefix + "DeskFerry Test Format", Data: []byte{1, 2, 3, 4}},
		},
		Files: []clipdata.File{{Path: "folder", Dir: true}, {Path: "folder/a.txt", Data: []byte("alpha")}, {Path: "b.txt", Data: []byte("beta")}},
	}
	before := Sequence()
	if err := Write(want, filepath.Join(t.TempDir(), "files")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changes:
	case <-time.After(3 * time.Second):
		t.Fatal("the watcher did not report the change")
	}
	if Sequence() == before {
		t.Fatal("the clipboard sequence did not change")
	}
	got, err := Read()
	if err != nil || got == nil {
		t.Fatalf("read back: %v, %v", got, err)
	}
	if text, _ := got.Item(clipdata.Text); string(text) != "報價\t100" {
		t.Errorf("text %q", text)
	}
	if html, _ := got.Item(clipdata.HTML); !strings.Contains(string(html), "<td>報價</td>") {
		t.Errorf("html %q", html)
	}
	if rtf, _ := got.Item(clipdata.RTF); string(rtf) != `{\rtf1 quote}` {
		t.Errorf("rtf %q", rtf)
	}
	if picture, ok := got.Item(clipdata.PNG); !ok {
		t.Error("no image")
	} else if decoded, err := png.Decode(bytes.NewReader(picture)); err != nil || color.NRGBAModel.Convert(decoded.At(1, 1)).(color.NRGBA) != (color.NRGBA{200, 100, 50, 255}) {
		t.Errorf("image %v", err)
	}
	if custom, _ := got.Item(clipdata.WindowsPrefix + "DeskFerry Test Format"); !bytes.HasPrefix(custom, []byte{1, 2, 3, 4}) {
		t.Errorf("custom format %v", custom)
	}
	paths := map[string]string{}
	for _, file := range got.Files {
		if file.Dir {
			continue
		}
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, _ := io.ReadAll(reader)
		reader.Close()
		paths[file.Path] = string(content)
	}
	if paths["folder/a.txt"] != "alpha" || paths["b.txt"] != "beta" {
		t.Errorf("files %v", paths)
	}
	t.Logf("read back %s (%d bytes); omitted %v", got.Summary(), got.Size(), got.Omitted)
	// A password manager's copy is synced too, keeping its private marker.
	secret := &clipdata.Data{Items: []clipdata.Item{
		{Format: clipdata.Text, Data: []byte("hunter2")},
		{Format: clipdata.WindowsPrefix + "ExcludeClipboardContentFromMonitorProcessing", Data: []byte{0}},
	}}
	if err := Write(secret, ""); err != nil {
		t.Fatal(err)
	}
	got, err = Read()
	if err != nil || got == nil {
		t.Fatalf("private copy not read: %v %v", got, err)
	}
	if text, _ := got.Item(clipdata.Text); string(text) != "hunter2" {
		t.Errorf("private text %q", text)
	}
	if _, ok := got.Item(clipdata.WindowsPrefix + "ExcludeClipboardContentFromMonitorProcessing"); !ok {
		t.Error("the private marker did not travel with the copy")
	}
}

func TestListFilesStreamsLargeFiles(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.bin")
	if err := os.WriteFile(big, make([]byte, 3<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := listFiles([]string{big})
	if err != nil || len(files) != 1 {
		t.Fatalf("files %v, %v", files, err)
	}
	if files[0].Source != big || files[0].Size != 3<<20 || files[0].Data != nil || files[0].Path != "big.bin" {
		t.Fatalf("file %+v", files[0])
	}
}

// TestManualReadsAnExplorerStyleFileCopy copies a file through an OLE data
// object, as Windows Forms programs do, handing the data over at once, and
// reads it back. It replaces the
// clipboard, so it runs only with DESKFERRY_CLIPBOARD_TEST=1.
func TestManualReadsAnExplorerStyleFileCopy(t *testing.T) {
	if os.Getenv("DESKFERRY_CLIPBOARD_TEST") != "1" {
		t.Skip("set DESKFERRY_CLIPBOARD_TEST=1 to use this PC's clipboard")
	}
	file := filepath.Join(t.TempDir(), "copied.bin")
	if err := os.WriteFile(file, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "Add-Type -AssemblyName System.Windows.Forms; $l = New-Object System.Collections.Specialized.StringCollection; [void]$l.Add('" + file + "'); $d = New-Object System.Windows.Forms.DataObject; $d.SetFileDropList($l); [System.Windows.Forms.Clipboard]::SetDataObject($d, $true); Start-Sleep 4"
	before := Sequence()
	cmd := exec.Command("powershell", "-NoProfile", "-Sta", "-Command", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	for deadline := time.Now().Add(15 * time.Second); Sequence() == before; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the copy never reached the clipboard")
		}
	}
	time.Sleep(200 * time.Millisecond)
	started := time.Now()
	data, err := Read()
	t.Logf("read took %s", time.Since(started))
	if err != nil || data == nil {
		t.Fatalf("read: %v %v", data, err)
	}
	for _, item := range data.Items {
		t.Logf("item %s (%d bytes)", item.Format, len(item.Data))
	}
	t.Logf("omitted %v; notes %s", data.Omitted, lastReadProblem)
	if len(data.Files) != 1 || data.Files[0].Size != 4096 {
		t.Fatalf("files %+v", data.Files)
	}
	t.Logf("read %s", data.Summary())
}
