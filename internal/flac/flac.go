// Package flac encodes and decodes 16-bit PCM as standard FLAC (RFC 9639)
// in fixed-size blocks, for low-latency lossless audio.
//
// The encoder uses the constant, verbatim and fixed-predictor subframe types
// with stereo decorrelation and partitioned Rice coding, so every frame is
// independent and costs well under a millisecond to produce. Its output is
// ordinary FLAC: Header followed by the frames from Encode is a valid .flac
// stream that Media Foundation, WebCodecs and Android MediaCodec decode.
package flac

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const bitsPerSample = 16

// Limits of what this package encodes.
const (
	MinBlockSize = 16
	MaxBlockSize = 65535
)

// sampleRateCodes are the frame-header codes with a fixed meaning.
var sampleRateCodes = map[int]uint8{
	88200: 0x1, 176400: 0x2, 192000: 0x3, 8000: 0x4, 16000: 0x5, 22050: 0x6,
	24000: 0x7, 32000: 0x8, 44100: 0x9, 48000: 0xA, 96000: 0xB,
}

// sampleRateField returns the frame-header sample rate code and the bytes
// that follow the header's fixed part for that code.
func sampleRateField(rate int) (uint8, []byte) {
	if code, ok := sampleRateCodes[rate]; ok {
		return code, nil
	}
	switch {
	case rate%1000 == 0 && rate/1000 <= 255:
		return 0xC, []byte{byte(rate / 1000)}
	case rate <= 65535:
		return 0xD, []byte{byte(rate >> 8), byte(rate)}
	case rate%10 == 0 && rate/10 <= 65535:
		return 0xE, []byte{byte(rate / 10 >> 8), byte(rate / 10)}
	}
	return 0x0, nil // read it from STREAMINFO
}

// blockSizeField returns the frame-header block size code and its trailing
// bytes.
func blockSizeField(size int) (uint8, []byte) {
	switch size {
	case 192:
		return 0x1, nil
	case 576, 1152, 2304, 4608:
		code := uint8(0x2)
		for s := 576; s < size; s <<= 1 {
			code++
		}
		return code, nil
	case 256, 512, 1024, 2048, 4096, 8192, 16384, 32768:
		code := uint8(0x8)
		for s := 256; s < size; s <<= 1 {
			code++
		}
		return code, nil
	}
	if size <= 256 {
		return 0x6, []byte{byte(size - 1)}
	}
	return 0x7, []byte{byte((size - 1) >> 8), byte(size - 1)}
}

// StreamInfo is the stream description in a FLAC header.
type StreamInfo struct {
	MinBlockSize, MaxBlockSize int
	SampleRate                 int
	Channels                   int
	BitsPerSample              int
}

// ParseHeader reads "fLaC" and the metadata blocks that follow, returning
// the STREAMINFO and the header's length in bytes.
func ParseHeader(header []byte) (StreamInfo, int, error) {
	if len(header) < 4 || string(header[:4]) != "fLaC" {
		return StreamInfo{}, 0, errors.New("flac: missing fLaC marker")
	}
	pos := 4
	var info StreamInfo
	seen := false
	for {
		if len(header) < pos+4 {
			return StreamInfo{}, 0, errors.New("flac: metadata truncated")
		}
		last := header[pos]&0x80 != 0
		kind := header[pos] & 0x7F
		length := int(header[pos+1])<<16 | int(header[pos+2])<<8 | int(header[pos+3])
		pos += 4
		if len(header) < pos+length {
			return StreamInfo{}, 0, errors.New("flac: metadata truncated")
		}
		if kind == 0 {
			if length < 34 {
				return StreamInfo{}, 0, errors.New("flac: STREAMINFO too short")
			}
			b := header[pos:]
			info.MinBlockSize = int(binary.BigEndian.Uint16(b[0:]))
			info.MaxBlockSize = int(binary.BigEndian.Uint16(b[2:]))
			packed := binary.BigEndian.Uint64(b[10:])
			info.SampleRate = int(packed >> 44)
			info.Channels = int(packed>>41&7) + 1
			info.BitsPerSample = int(packed>>36&31) + 1
			seen = true
		}
		pos += length
		if last {
			break
		}
	}
	if !seen {
		return StreamInfo{}, 0, errors.New("flac: no STREAMINFO block")
	}
	return info, pos, nil
}

func checkFormat(rate, channels int) error {
	if channels < 1 || channels > 2 {
		return fmt.Errorf("flac: %d channels unsupported (1 or 2)", channels)
	}
	if rate < 1 || rate > 655350 {
		return fmt.Errorf("flac: sample rate %d unsupported", rate)
	}
	return nil
}
