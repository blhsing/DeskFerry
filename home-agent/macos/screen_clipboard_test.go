//go:build darwin

package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"deskferry/internal/clipdata"
)

func TestPasteboardDataArgsMapsPortableFormats(t *testing.T) {
	dir := t.TempDir()
	data := &clipdata.Data{Items: []clipdata.Item{
		{Format: clipdata.Text, Data: []byte("a\tb")},
		{Format: "windows:Biff12", Data: []byte{1, 2, 3}},
		{Format: clipdata.HTML, Data: []byte("<table><tr><td>a</td></tr></table>")},
		{Format: clipdata.RTF, Data: []byte(`{\rtf1 a}`)},
		{Format: clipdata.PNG, Data: []byte("png")},
		{Format: clipdata.Text, Data: []byte("duplicate")},
	}}
	args, err := pasteboardDataArgs(data, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"data", "public.utf8-plain-text", filepath.Join(dir, "text.txt"),
		"data", "public.html", filepath.Join(dir, "text.html"),
		"data", "public.rtf", filepath.Join(dir, "text.rtf"),
		"data", "public.png", filepath.Join(dir, "image.png"),
	}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %q\nwant %q", args, want)
	}
	if text, _ := os.ReadFile(filepath.Join(dir, "text.txt")); string(text) != "a\tb" {
		t.Fatalf("text payload = %q", text)
	}
	if html, _ := os.ReadFile(filepath.Join(dir, "text.html")); !strings.HasPrefix(string(html), `<meta charset="utf-8">`) {
		t.Fatalf("html payload lacks a charset: %q", html)
	}
	if args, _ := pasteboardDataArgs(&clipdata.Data{Items: []clipdata.Item{{Format: "windows:CF_ENHMETAFILE", Data: []byte{1}}}}, dir); len(args) != 0 {
		t.Fatalf("windows-only copy gave %q", args)
	}
}

func TestPasteboardFileArgsUseReceivedFilesInPlace(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "Reports", "q1.xlsx")
	odd := filepath.Join(dir, "notes's $(rm) `x`.txt")
	for _, path := range []string{report, odd} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data := &clipdata.Data{FilesDir: dir, Files: []clipdata.File{
		{Path: "Reports", Dir: true},
		{Path: "Reports/q1.xlsx", Source: report, Size: 1},
		{Path: "notes's $(rm) `x`.txt", Source: odd, Size: 1},
	}}
	args, err := pasteboardFileArgs(data)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"file", filepath.Join(dir, "Reports"), "file", odd}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %q\nwant %q", args, want)
	}
	if _, err := pasteboardFileArgs(&clipdata.Data{Files: []clipdata.File{{Path: "a.txt", Data: []byte("a")}}}); err == nil {
		t.Fatal("files without FilesDir were accepted")
	}
	if _, err := pasteboardFileArgs(&clipdata.Data{FilesDir: dir, Files: []clipdata.File{{Path: "../escape.txt", Data: []byte("a")}}}); err == nil {
		t.Fatal("an unsafe path was accepted")
	}
}

func TestHTMLWithCharsetKeepsDeclaredCharset(t *testing.T) {
	html := []byte(`<html><head><meta http-equiv=Content-Type content="text/html; charset=utf-8"></head></html>`)
	if got := htmlWithCharset(html); string(got) != string(html) {
		t.Fatalf("html changed: %q", got)
	}
}

func TestOsascriptArgsKeepDataOutOfTheScript(t *testing.T) {
	args := osascriptArgs(pasteboardWriteScript, "data", "public.utf8-plain-text", "/tmp/a b/text.txt")
	want := []string{"-l", "JavaScript", "-e", pasteboardWriteScript, "data", "public.utf8-plain-text", "/tmp/a b/text.txt"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %q", args)
	}
	for _, script := range []string{pasteboardWriteScript, pasteboardWatchScript, pasteboardReadScript} {
		if !strings.Contains(script, "function run(argv)") {
			t.Fatal("a script does not read its arguments")
		}
	}
}

func TestOutgoingDataReadsItems(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	output := `{"change":12,"items":[{"type":"public.utf8-plain-text","path":` + quote(write("text.txt", "hi")) +
		`},{"type":"public.html","path":` + quote(write("text.html", "<b>hi</b>")) +
		`},{"type":"public.png","path":` + quote(write("image.png", "png")) + `},{"type":"com.example.other","path":"x"}],"files":[]}`
	read, err := parsePasteboardRead([]byte(output))
	if err != nil {
		t.Fatal(err)
	}
	if read.Change != 12 {
		t.Fatalf("change = %d", read.Change)
	}
	data, err := outgoingData(read)
	if err != nil {
		t.Fatal(err)
	}
	want := []clipdata.Item{{Format: clipdata.Text, Data: []byte("hi")}, {Format: clipdata.HTML, Data: []byte("<b>hi</b>")}, {Format: clipdata.PNG, Data: []byte("png")}}
	if !reflect.DeepEqual(data.Items, want) || len(data.Files) != 0 {
		t.Fatalf("data = %+v", data)
	}
	if _, err := parsePasteboardRead([]byte("not json")); err == nil {
		t.Fatal("bad output was accepted")
	}
}

func TestOutgoingDataSendsFilesOnly(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "Reports")
	if err := os.MkdirAll(filepath.Join(folder, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(folder, "q1.xlsx"):      "1234",
		filepath.Join(folder, "sub", "b.txt"): "b",
		filepath.Join(folder, "bad?.txt"):     "?",
		filepath.Join(folder, ".DS_Store"):    "ds",
		filepath.Join(dir, "single.pdf"):      "pdf",
	}
	badName := filepath.Join(folder, "bad?.txt")
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil && path != badName {
			t.Fatal(err)
		}
	}
	_, badErr := os.Stat(badName) // Windows cannot hold the name at all
	text := filepath.Join(dir, "names.txt")
	if err := os.WriteFile(text, []byte("Reports"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := pasteboardRead{Files: []string{folder, filepath.Join(dir, "single.pdf")}}
	read.Items = append(read.Items, struct {
		Type string `json:"type"`
		Path string `json:"path"`
	}{"public.utf8-plain-text", text})
	data, err := outgoingData(read)
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Items) != 0 {
		t.Fatalf("items sent with files: %+v", data.Items)
	}
	want := []clipdata.File{
		{Path: "Reports", Dir: true},
		{Path: "Reports/q1.xlsx", Source: filepath.Join(folder, "q1.xlsx"), Size: 4},
		{Path: "Reports/sub", Dir: true},
		{Path: "Reports/sub/b.txt", Source: filepath.Join(folder, "sub", "b.txt"), Size: 1},
		{Path: "single.pdf", Source: filepath.Join(dir, "single.pdf"), Size: 3},
	}
	if !reflect.DeepEqual(data.Files, want) {
		t.Fatalf("files = %+v\nwant %+v", data.Files, want)
	}
	if badErr == nil && (len(data.Omitted) != 1 || !strings.HasPrefix(data.Omitted[0], "Reports/bad?.txt")) {
		t.Fatalf("omitted = %q", data.Omitted)
	}
	if data.Summary() != "2 files" {
		t.Fatalf("summary = %q", data.Summary())
	}
}

func TestClipboardFilesOmitsDuplicateNames(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"a", "b"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sub, "same.txt"), []byte(sub), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, omitted := clipboardFiles([]string{filepath.Join(dir, "a", "same.txt"), filepath.Join(dir, "b", "same.txt")})
	if len(files) != 1 || len(omitted) != 1 {
		t.Fatalf("files = %+v, omitted = %q", files, omitted)
	}
}

func TestCleanClipboardCache(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"1", "items-2"} {
		if err := os.MkdirAll(filepath.Join(root, name, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := cleanClipboardCache(root); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("left %v", entries)
	}
	if err := cleanClipboardCache(filepath.Join(root, "missing")); err != nil {
		t.Fatalf("missing root: %v", err)
	}
}

func TestClipboardUnavailableText(t *testing.T) {
	if got := clipboardUnavailableText(errors.New(`relay does not confirm support for service "clipboard"`)); !strings.Contains(got, "newer relay") {
		t.Fatalf("got %q", got)
	}
	if got := clipboardUnavailableText(errors.New("boom")); got != "Clipboard sync is not available: boom" {
		t.Fatalf("got %q", got)
	}
}

func quote(path string) string {
	return `"` + strings.ReplaceAll(path, `\`, `\\`) + `"`
}
