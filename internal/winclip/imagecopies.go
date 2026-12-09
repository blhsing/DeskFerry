package winclip

import (
	"strings"

	"deskferry/internal/clipdata"
)

// imageCopyFormats are formats that hold the same picture as a copy's PNG or
// bitmap: a metafile rendering (often tens of megabytes for a screenshot),
// TIFF, and browsers' and other programs' own names for PNG and bitmaps.
// The receiving PC rebuilds the bitmap formats from the PNG.
var imageCopyFormats = map[string]bool{
	"cf_enhmetafile": true, "cf_tiff": true,
	"image/png": true, "image/x-png": true, "image/bmp": true, "image/x-bmp": true,
	"png+": true, "bitmap": true,
}

// withoutImageCopies drops the raw formats that repeat a copy's picture.
func withoutImageCopies(raws []clipdata.Item) []clipdata.Item {
	kept := raws[:0:0]
	for _, item := range raws {
		name := strings.ToLower(strings.TrimPrefix(item.Format, clipdata.WindowsPrefix))
		if imageCopyFormats[name] {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}
