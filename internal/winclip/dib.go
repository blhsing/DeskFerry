package winclip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math/bits"
)

// DIBToPNG converts a packed DIB (CF_DIB or CF_DIBV5: a BITMAPINFOHEADER or
// BITMAPV5HEADER followed by the pixels) with 24 or 32 bits per pixel to PNG.
func DIBToPNG(dib []byte) ([]byte, error) {
	img, err := decodeDIB(dib)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func decodeDIB(dib []byte) (image.Image, error) {
	if len(dib) < 40 {
		return nil, errors.New("DIB too short")
	}
	headerSize := int(binary.LittleEndian.Uint32(dib[0:]))
	width := int(int32(binary.LittleEndian.Uint32(dib[4:])))
	height := int(int32(binary.LittleEndian.Uint32(dib[8:])))
	bitCount := int(binary.LittleEndian.Uint16(dib[14:]))
	compression := binary.LittleEndian.Uint32(dib[16:])
	colorsUsed := int(binary.LittleEndian.Uint32(dib[32:]))
	if headerSize < 40 || headerSize > len(dib) || width <= 0 || height == 0 || width > 1<<15 || height > 1<<15 || height < -(1<<15) {
		return nil, errors.New("unsupported DIB header")
	}
	topDown := height < 0
	if topDown {
		height = -height
	}
	const biRGB, biBitfields = 0, 3
	masks := [4]uint32{0x00FF0000, 0x0000FF00, 0x000000FF, 0}
	offset := headerSize
	switch {
	case bitCount == 32 && compression == biBitfields:
		if headerSize >= 56 {
			for i := range 4 {
				masks[i] = binary.LittleEndian.Uint32(dib[40+4*i:])
			}
		} else {
			if len(dib) < headerSize+12 {
				return nil, errors.New("DIB masks missing")
			}
			for i := range 3 {
				masks[i] = binary.LittleEndian.Uint32(dib[headerSize+4*i:])
			}
			masks[3] = 0
			offset += 12
		}
	case (bitCount == 32 || bitCount == 24) && compression == biRGB:
		if bitCount == 32 {
			masks[3] = 0xFF000000
		}
	default:
		return nil, errors.New("unsupported DIB pixel format")
	}
	if colorsUsed > 0 && colorsUsed <= 256 {
		offset += 4 * colorsUsed
	}
	stride := ((width*bitCount + 31) / 32) * 4
	if offset+stride*height > len(dib) {
		return nil, errors.New("DIB pixels missing")
	}
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	sawAlpha := false
	channel := func(value, mask uint32) uint8 {
		if mask == 0 {
			return 0
		}
		shifted := (value & mask) >> bits.TrailingZeros32(mask)
		width := bits.OnesCount32(mask)
		if width >= 8 {
			return uint8(shifted >> (width - 8))
		}
		return uint8(shifted * 255 / (1<<width - 1))
	}
	for y := range height {
		row := y
		if !topDown {
			row = height - 1 - y
		}
		line := dib[offset+row*stride:]
		for x := range width {
			var value uint32
			if bitCount == 32 {
				value = binary.LittleEndian.Uint32(line[x*4:])
			} else {
				value = uint32(line[x*3]) | uint32(line[x*3+1])<<8 | uint32(line[x*3+2])<<16
			}
			alpha := uint8(255)
			if masks[3] != 0 {
				alpha = channel(value, masks[3])
				if alpha != 0 {
					sawAlpha = true
				}
			}
			img.SetNRGBA(x, y, color.NRGBA{R: channel(value, masks[0]), G: channel(value, masks[1]), B: channel(value, masks[2]), A: alpha})
		}
	}
	if !sawAlpha {
		// Most 32-bit DIBs leave the fourth byte at zero: they are opaque.
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	return img, nil
}

// PNGToDIBs converts PNG to a bottom-up 32-bit CF_DIBV5 with
// alpha, and the same pixels as a CF_DIB for programs that only read that.
func PNGToDIBs(data []byte) (dibV5, dib []byte, err error) {
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 {
		return nil, nil, errors.New("empty image")
	}
	pixels := make([]byte, width*height*4)
	for y := range height {
		row := (height - 1 - y) * width * 4 // bottom-up
		for x := range width {
			c := color.NRGBAModel.Convert(img.At(bounds.Min.X+x, bounds.Min.Y+y)).(color.NRGBA)
			i := row + x*4
			pixels[i], pixels[i+1], pixels[i+2], pixels[i+3] = c.B, c.G, c.R, c.A
		}
	}
	header := func(size int, v5 bool) []byte {
		h := make([]byte, size)
		binary.LittleEndian.PutUint32(h[0:], uint32(size))
		binary.LittleEndian.PutUint32(h[4:], uint32(width))
		binary.LittleEndian.PutUint32(h[8:], uint32(height))
		binary.LittleEndian.PutUint16(h[12:], 1)
		binary.LittleEndian.PutUint16(h[14:], 32)
		binary.LittleEndian.PutUint32(h[20:], uint32(len(pixels)))
		if v5 {
			binary.LittleEndian.PutUint32(h[16:], 3) // BI_BITFIELDS
			binary.LittleEndian.PutUint32(h[40:], 0x00FF0000)
			binary.LittleEndian.PutUint32(h[44:], 0x0000FF00)
			binary.LittleEndian.PutUint32(h[48:], 0x000000FF)
			binary.LittleEndian.PutUint32(h[52:], 0xFF000000)
			binary.LittleEndian.PutUint32(h[56:], 0x73524742) // LCS_sRGB
			binary.LittleEndian.PutUint32(h[108:], 4)         // LCS_GM_IMAGES
		}
		return h
	}
	dibV5 = append(header(124, true), pixels...)
	opaque := make([]byte, len(pixels))
	copy(opaque, pixels)
	dib = append(header(40, false), opaque...)
	return dibV5, dib, nil
}
