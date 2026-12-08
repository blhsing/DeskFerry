// Package clipdata describes one clipboard copy synced between a Work PC and
// a viewer: portable items (text, HTML, RTF, PNG), Windows formats by name,
// and files. Items travel in memory; files stream from and to disk, so a copy
// has no size limit.
package clipdata

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Portable item formats every viewer understands.
const (
	Text = "text/plain" // UTF-8
	HTML = "text/html"  // UTF-8, a whole HTML document
	RTF  = "text/rtf"
	PNG  = "image/png"
	// WindowsPrefix marks a Windows clipboard format by name, for example
	// "windows:Biff12" or "windows:CF_ENHMETAFILE", with its raw bytes.
	WindowsPrefix = "windows:"
)

// Item is one clipboard format.
type Item struct {
	Format string
	Data   []byte
}

// File is a copied file or folder; Path is relative and uses "/". Its
// content is Data, or the file at Source when Source is set (Size bytes).
// OpenSource, when set, opens Source in place of os.Open, for a file only
// another identity can open (a Work PC user's mapped drive, say); it does
// not travel.
type File struct {
	Path       string
	Dir        bool
	Data       []byte
	Source     string
	Size       int64
	OpenSource func() (io.ReadCloser, error) `json:"-"`
}

// Length is the file's size in bytes.
func (f File) Length() int64 {
	if f.Dir {
		return 0
	}
	if f.Source != "" {
		return f.Size
	}
	return int64(len(f.Data))
}

// Open returns the file's content.
func (f File) Open() (io.ReadCloser, error) {
	if f.Source != "" {
		if f.OpenSource != nil {
			return f.OpenSource()
		}
		return os.Open(f.Source)
	}
	return io.NopCloser(strings.NewReader(string(f.Data))), nil
}

// Data is one copy.
type Data struct {
	Items []Item
	Files []File
	// FilesDir holds the files when they were received into it: their
	// Source paths are inside it.
	FilesDir string
	// Omitted names what could not be copied.
	Omitted []string
}

// Size is the number of data bytes.
func (d *Data) Size() int64 {
	var total int64
	for _, item := range d.Items {
		total += int64(len(item.Data))
	}
	for _, file := range d.Files {
		total += file.Length()
	}
	return total
}

// Digest identifies the copy, so the same copy is not sent twice in a row
// (for example when a viewer on the same PC writes it back). Files count by
// name and size, so large files are not read to compare them.
func (d *Data) Digest() [32]byte {
	hash := sha256.New()
	field := func(data []byte) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(data)))
		hash.Write(size[:])
		hash.Write(data)
	}
	for _, item := range d.Items {
		field([]byte(item.Format))
		field(item.Data)
	}
	for _, file := range d.Files {
		field([]byte(file.Path))
		var size [9]byte
		if file.Dir {
			size[0] = 1
		}
		binary.BigEndian.PutUint64(size[1:], uint64(file.Length()))
		field(size[:])
	}
	var out [32]byte
	copy(out[:], hash.Sum(nil))
	return out
}

// Item returns the item with format, if any.
func (d *Data) Item(format string) ([]byte, bool) {
	for _, item := range d.Items {
		if item.Format == format {
			return item.Data, true
		}
	}
	return nil, false
}

// Empty reports whether there is nothing to paste.
func (d *Data) Empty() bool { return d == nil || (len(d.Items) == 0 && len(d.Files) == 0) }

// Summary describes the copy for a status line, such as "text, an image and 2 files".
func (d *Data) Summary() string {
	var parts []string
	has := func(format string) bool { _, ok := d.Item(format); return ok }
	switch {
	case has(HTML) || has(RTF):
		parts = append(parts, "formatted text")
	case has(Text):
		parts = append(parts, "text")
	}
	if has(PNG) {
		parts = append(parts, "an image")
	}
	files := 0
	for _, file := range d.Files {
		if !strings.Contains(file.Path, "/") {
			files++
		}
	}
	switch files {
	case 0:
	case 1:
		parts = append(parts, "1 file")
	default:
		parts = append(parts, fmt.Sprintf("%d files", files))
	}
	if len(parts) == 0 && len(d.Items) > 0 {
		parts = append(parts, "app data")
	}
	switch len(parts) {
	case 0:
		return "nothing"
	case 1:
		return parts[0]
	default:
		return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
	}
}

// SizeText formats a byte count for people, such as "340 MB".
func SizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 10<<20:
		return fmt.Sprintf("%d MB", n>>20)
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%d KB", (n+1023)/1024)
	}
}

// CleanPath validates a relative file path from a peer and returns it in
// slash form; it refuses absolute paths, drive letters and "..".
func CleanPath(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, ":") {
		return "", fmt.Errorf("unsafe clipboard file path %q", name)
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("unsafe clipboard file path %q", name)
	}
	for _, part := range strings.Split(clean, "/") {
		if strings.ContainsAny(part, `<>"|?*`) || strings.TrimRight(part, ". ") != part {
			return "", fmt.Errorf("unsafe clipboard file path %q", name)
		}
	}
	return clean, nil
}

// WriteFiles puts the copy's files under dir and returns the paths of the
// top-level entries, in order. Files already received into dir (their Source
// is their place there) are left as they are.
func WriteFiles(d *Data, dir string) ([]string, error) {
	var top []string
	seen := map[string]bool{}
	for _, file := range d.Files {
		clean, err := CleanPath(file.Path)
		if err != nil {
			return nil, err
		}
		target := filepath.Join(dir, filepath.FromSlash(clean))
		switch {
		case file.Dir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return nil, err
			}
		case file.Source != "" && filepath.Clean(file.Source) == filepath.Clean(target):
		default:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return nil, err
			}
			if err := copyInto(file, target); err != nil {
				return nil, err
			}
		}
		first := strings.SplitN(clean, "/", 2)[0]
		if !seen[first] {
			seen[first] = true
			top = append(top, filepath.Join(dir, first))
		}
	}
	if len(top) == 0 && len(d.Files) > 0 {
		return nil, errors.New("no clipboard files to write")
	}
	return top, nil
}

func copyInto(file File, target string) error {
	in, err := file.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(target)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	if closeErr := out.Close(); copyErr == nil {
		copyErr = closeErr
	}
	return copyErr
}
