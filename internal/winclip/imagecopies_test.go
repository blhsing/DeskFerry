package winclip

import (
	"testing"

	"deskferry/internal/clipdata"
)

func TestWithoutImageCopiesKeepsOnlyOtherFormats(t *testing.T) {
	raws := []clipdata.Item{
		{Format: clipdata.WindowsPrefix + "CF_ENHMETAFILE", Data: make([]byte, 27<<20)},
		{Format: clipdata.WindowsPrefix + "image/png", Data: []byte("png")},
		{Format: clipdata.WindowsPrefix + "Art::GVML ClipFormat", Data: []byte("office")},
		{Format: clipdata.WindowsPrefix + "GIF", Data: []byte("gif")},
	}
	kept := withoutImageCopies(raws)
	if len(kept) != 2 || kept[0].Format != clipdata.WindowsPrefix+"Art::GVML ClipFormat" || kept[1].Format != clipdata.WindowsPrefix+"GIF" {
		t.Fatalf("kept %v, want the Office drawing and the GIF only", formatsOf(kept))
	}
	if len(raws) != 4 || raws[0].Format != clipdata.WindowsPrefix+"CF_ENHMETAFILE" {
		t.Fatalf("the input was changed: %v", formatsOf(raws))
	}
}

func formatsOf(items []clipdata.Item) []string {
	var names []string
	for _, item := range items {
		names = append(names, item.Format)
	}
	return names
}
