//go:build darwin

package main

import (
	"bytes"
	"testing"

	"deskferry/internal/screenview"
)

func TestEncodePageAudio(t *testing.T) {
	adts := []byte{0xFF, 0xF1, 0x50, 0x80, 0x01, 0x7F, 0xFC, 0x21}
	got := encodePageAudio(adts)
	if got[0] != pageAudio || !bytes.Equal(got[1:], adts) {
		t.Fatalf("encodePageAudio = % x", got)
	}
	adts[0] = 0
	if got[1] != 0xFF {
		t.Fatal("encodePageAudio must copy the frame")
	}
}

func TestParsePageMic(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		ok   bool
	}{
		{"one sample", []byte{pageMic, 0x01, 0x02}, true},
		{"20 ms", append([]byte{pageMic}, make([]byte, 640)...), true},
		{"one second", append([]byte{pageMic}, make([]byte, screenview.MicRate*2)...), true},
		{"too long", append([]byte{pageMic}, make([]byte, screenview.MicRate*2+2)...), false},
		{"odd length", []byte{pageMic, 0x01, 0x02, 0x03}, false},
		{"empty", []byte{pageMic}, false},
		{"other type", []byte{pageAudio, 0x01, 0x02}, false},
		{"nothing", nil, false},
	} {
		pcm, ok := parsePageMic(tc.data)
		if ok != tc.ok {
			t.Errorf("%s: ok = %v, want %v", tc.name, ok, tc.ok)
		}
		if ok && !bytes.Equal(pcm, tc.data[1:]) {
			t.Errorf("%s: pcm mismatch", tc.name)
		}
	}
}
