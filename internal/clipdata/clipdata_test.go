package clipdata

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanPathRefusesEscapes(t *testing.T) {
	for _, bad := range []string{"", "/etc/passwd", `C:\x`, "../x", "a/../../x", "..", "a/b:c", "con?", "trailing."} {
		if _, err := CleanPath(bad); err == nil {
			t.Errorf("CleanPath(%q) accepted", bad)
		}
	}
	for in, want := range map[string]string{`a\b.txt`: "a/b.txt", "a/./b": "a/b", "報告.xlsx": "報告.xlsx"} {
		if got, err := CleanPath(in); err != nil || got != want {
			t.Errorf("CleanPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestWriteFilesReturnsTopLevelEntries(t *testing.T) {
	dir := t.TempDir()
	data := &Data{Files: []File{
		{Path: "folder", Dir: true},
		{Path: "folder/inner.txt", Data: []byte("inner")},
		{Path: "note.txt", Data: []byte("note")},
	}}
	top, err := WriteFiles(data, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != 2 || filepath.Base(top[0]) != "folder" || filepath.Base(top[1]) != "note.txt" {
		t.Fatalf("top = %v", top)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "folder", "inner.txt")); string(got) != "inner" {
		t.Fatalf("inner file = %q", got)
	}
	if _, err := WriteFiles(&Data{Files: []File{{Path: "../escape"}}}, dir); err == nil {
		t.Fatal("an escaping path was written")
	}
}

func TestSummary(t *testing.T) {
	data := &Data{Items: []Item{{Format: Text}, {Format: HTML}, {Format: PNG}}, Files: []File{{Path: "a"}, {Path: "b", Dir: true}, {Path: "b/c"}}}
	if got := data.Summary(); got != "formatted text, an image and 2 files" {
		t.Fatalf("summary %q", got)
	}
	if got := (&Data{Items: []Item{{Format: "windows:Biff12"}}}).Summary(); got != "app data" {
		t.Fatalf("summary %q", got)
	}
}
