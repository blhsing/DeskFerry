//go:build darwin

package main

import (
	"bytes"
	"slices"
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

func TestPageAudioCodecs(t *testing.T) {
	got := pageAudioCodecs([]string{"aac", "opus", "flac", "aac", ""})
	if len(got) != 2 || got[0] != "aac" || got[1] != "flac" {
		t.Fatalf("codecs = %q", got)
	}
	if pageAudioCodecs(nil) != nil {
		t.Fatal("no codecs should stay nil")
	}
}

func TestEncodePageAudioRecord(t *testing.T) {
	record := []byte{4, 0, 1, 0, 0, 0, 0, 0, 0, 0, 9, 0xAA}
	got := encodePageAudioRecord(record)
	if got[0] != pageAudioRecord || string(got[1:]) != string(record) {
		t.Fatalf("message = %x", got)
	}
}

func TestAudioQualities(t *testing.T) {
	if got := audioQualities(nil); len(got) != 0 {
		t.Fatalf("no codecs gave %q", got)
	}
	got := audioQualities([]string{"aac"})
	if got[0] != screenview.AudioQualityAdaptive || slices.Contains(got, "lossless") || !slices.Contains(got, "AAC 32k mono") {
		t.Fatalf("aac gave %q", got)
	}
	if all := audioQualities([]string{"aac", "flac"}); len(all) != len(screenview.AudioTiers)+1 || all[1] != "lossless" {
		t.Fatalf("aac+flac gave %q", all)
	}
}
