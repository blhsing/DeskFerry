//go:build windows

package mfcodec

import (
	"math"
	"testing"
)

func TestAACRoundTrip(t *testing.T) {
	const rate, channels = 48000, 2
	encoder, err := NewAACEncoder(rate, channels, 128000)
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()
	decoder, err := NewAACDecoder(rate, channels)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	// One second of a 1 kHz tone, fed in 10 ms chunks as capture delivers it.
	var adts, pcmOut []byte
	chunk := rate / 100
	for start := 0; start < rate; start += chunk {
		pcm := make([]byte, chunk*channels*2)
		for i := 0; i < chunk; i++ {
			value := int16(8000 * math.Sin(2*math.Pi*1000*float64(start+i)/rate))
			for c := 0; c < channels; c++ {
				pcm[(i*channels+c)*2] = byte(value)
				pcm[(i*channels+c)*2+1] = byte(uint16(value) >> 8)
			}
		}
		frames, err := encoder.Encode(pcm)
		if err != nil {
			t.Fatal(err)
		}
		adts = append(adts, frames...)
		if len(frames) > 0 {
			decoded, err := decoder.Decode(frames)
			if err != nil {
				t.Fatal(err)
			}
			pcmOut = append(pcmOut, decoded...)
		}
	}
	if len(adts) < 7 || adts[0] != 0xFF || adts[1]&0xF0 != 0xF0 {
		t.Fatalf("no ADTS output (%d bytes)", len(adts))
	}
	t.Logf("1 s of audio: %d bytes of AAC (%.0f kbit/s), %d bytes of PCM decoded", len(adts), float64(len(adts))*8/1000, len(pcmOut))
	if len(pcmOut) < rate*channels*2/2 {
		t.Fatalf("decoded only %d bytes of PCM", len(pcmOut))
	}
	peak := 0
	for i := len(pcmOut) / 2; i+1 < len(pcmOut); i += 2 {
		if v := int(int16(uint16(pcmOut[i]) | uint16(pcmOut[i+1])<<8)); v > peak {
			peak = v
		}
	}
	if peak < 6000 || peak > 10000 {
		t.Fatalf("decoded tone peaks at %d; want about 8000", peak)
	}
}
