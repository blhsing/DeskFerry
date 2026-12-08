package flac

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// signal returns frames*blockSize*channels interleaved samples.
type signal func(i, ch int, rng *rand.Rand) int16

func clamp(v float64) int16 {
	return int16(max(-32768, min(32767, math.Round(v))))
}

var signals = map[string]signal{
	"silence": func(int, int, *rand.Rand) int16 { return 0 },
	"dc":      func(_, ch int, _ *rand.Rand) int16 { return int16(1234 - 5000*ch) },
	"square": func(i, _ int, _ *rand.Rand) int16 {
		if i/37%2 == 0 {
			return 32767
		}
		return -32768
	},
	"sine": func(i, ch int, _ *rand.Rand) int16 {
		freq := []float64{440, 1000}[ch]
		return clamp(20000 * math.Sin(2*math.Pi*freq*float64(i)/48000))
	},
	"noise": func(_ int, _ int, rng *rand.Rand) int16 { return int16(rng.Uint32()) },
	"identical": func(i, _ int, _ *rand.Rand) int16 {
		return clamp(12000*math.Sin(2*math.Pi*300*float64(i)/48000) + 3000*math.Sin(2*math.Pi*2500*float64(i)/48000))
	},
	"sine+noise": func(i, ch int, rng *rand.Rand) int16 {
		return clamp(16000*math.Sin(2*math.Pi*(440+float64(ch)*3)*float64(i)/48000) + 300*rng.NormFloat64())
	},
	// burst is quiet for half the block and full-scale noise for the rest.
	"burst": func(i, _ int, rng *rand.Rand) int16 {
		if i%960 < 480 {
			return int16(rng.IntN(3) - 1)
		}
		return int16(rng.Uint32())
	},
	// loud is a large low-frequency tone with full-scale noise bursts, so
	// residuals are large but not random enough for verbatim coding.
	"loud": func(i, _ int, rng *rand.Rand) int16 {
		return clamp(30000*math.Sin(2*math.Pi*50*float64(i)/48000) + float64(rng.IntN(1<<13)))
	},
	"ramp": func(i, ch int, _ *rand.Rand) int16 { return int16(i*(7+ch) - 30000) },
	"chirp": func(i, _ int, _ *rand.Rand) int16 {
		t := float64(i) / 48000
		return clamp(25000 * math.Sin(2*math.Pi*(100+4000*t)*t))
	},
	// correlated shares a loud noise between channels; the left channel
	// adds quieter noise of its own, so side/right coding is cheapest.
	"correlated": func(i, ch int, rng *rand.Rand) int16 {
		shared := int32(uint32(i)*2654435761>>17) - 16384
		if ch == 0 {
			shared += int32(rng.IntN(1<<10)) - 512
		}
		return int16(shared)
	},
	"edges": func(_ int, _ int, rng *rand.Rand) int16 {
		switch rng.IntN(4) {
		case 0:
			return -32768
		case 1:
			return 32767
		case 2:
			return int16(rng.Uint32())
		}
		return 0
	},
}

func newTestRand(seed uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, seed)) }

func sortedSignalNames() []string {
	return slices.Sorted(maps.Keys(signals))
}

func generate(fn signal, frames, blockSize, channels int, seed uint64) []int16 {
	rng := rand.New(rand.NewPCG(seed, 1))
	pcm := make([]int16, frames*blockSize*channels)
	for i := range frames * blockSize {
		for ch := range channels {
			pcm[i*channels+ch] = fn(i, ch, rng)
		}
	}
	return pcm
}

// encodeStream encodes pcm and returns the header and frames.
func encodeStream(t testing.TB, rate, channels, blockSize int, pcm []int16) ([]byte, [][]byte) {
	t.Helper()
	enc, err := NewEncoder(rate, channels, blockSize)
	if err != nil {
		t.Fatal(err)
	}
	step := blockSize * channels
	var frames [][]byte
	for off := 0; off+step <= len(pcm); off += step {
		frame, err := enc.Encode(pcm[off : off+step])
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, frame)
	}
	return enc.Header(), frames
}

func roundTrip(t *testing.T, rate, channels, blockSize int, pcm []int16) int {
	t.Helper()
	header, frames := encodeStream(t, rate, channels, blockSize, pcm)
	dec, err := NewDecoder(header)
	if err != nil {
		t.Fatal(err)
	}
	info := dec.Info()
	if info.SampleRate != rate || info.Channels != channels || info.MinBlockSize != blockSize || info.BitsPerSample != 16 {
		t.Fatalf("STREAMINFO %+v", info)
	}
	var out []int16
	size := 0
	for i, frame := range frames {
		size += len(frame)
		if out, err = dec.AppendDecode(out, frame); err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
	}
	if !slices.Equal(out, pcm[:len(out)]) || len(out) != len(pcm) {
		for i := range min(len(out), len(pcm)) {
			if out[i] != pcm[i] {
				t.Fatalf("sample %d (frame %d, channel %d): got %d want %d", i, i/(blockSize*channels), i%channels, out[i], pcm[i])
			}
		}
		t.Fatalf("decoded %d samples, want %d", len(out), len(pcm))
	}
	return size
}

func TestRoundTrip(t *testing.T) {
	formats := []struct{ rate, channels, blockSize int }{
		{48000, 2, 960}, {48000, 1, 960}, {44100, 2, 4096}, {44100, 1, 1152},
		{22050, 2, 192}, {16000, 1, 100}, {11025, 2, 4608}, {37800, 2, 960}, {96000, 2, 16},
	}
	for name, fn := range signals {
		for _, f := range formats {
			pcm := generate(fn, 40, f.blockSize, f.channels, 7)
			size := roundTrip(t, f.rate, f.channels, f.blockSize, pcm)
			if f.rate == 48000 && f.blockSize == 960 {
				t.Logf("%-10s %d ch: ratio %.3f", name, f.channels, float64(size)/float64(2*len(pcm)))
			}
		}
	}
}

// randomStream returns frames blocks that each take a random signal kind per
// channel (often the same for both), so a stream exercises every subframe
// type, stereo mode and residual coding choice.
func randomStream(rng *rand.Rand, frames, blockSize, channels int) []int16 {
	names := sortedSignalNames()
	pcm := make([]int16, 0, frames*blockSize*channels)
	for f := range frames {
		kinds := [2]signal{signals[names[rng.IntN(len(names))]], signals[names[rng.IntN(len(names))]]}
		if rng.IntN(3) == 0 {
			kinds[1] = kinds[0]
		}
		for i := range blockSize {
			for ch := range channels {
				pcm = append(pcm, kinds[ch](f*blockSize+i, ch, rng))
			}
		}
	}
	return pcm
}

func TestRandomBlocks(t *testing.T) {
	rng := newTestRand(42)
	for _, channels := range []int{1, 2} {
		roundTrip(t, 48000, channels, 960, randomStream(rng, 600, 960, channels))
	}
}

// TestCoverage checks that the random streams reach every coding choice.
func TestCoverage(t *testing.T) {
	seen := map[string]int{}
	rng := newTestRand(5)
	for _, channels := range []int{1, 2} {
		enc, err := NewEncoder(48000, channels, 960)
		if err != nil {
			t.Fatal(err)
		}
		pcm := randomStream(rng, 400, 960, channels)
		for off := 0; off < len(pcm); off += 960 * channels {
			frame, err := enc.Encode(pcm[off : off+960*channels])
			if err != nil {
				t.Fatal(err)
			}
			if frame[3]>>4 != enc.assignment {
				t.Fatalf("frame header assignment %d, planned %d", frame[3]>>4, enc.assignment)
			}
			seen[fmt.Sprintf("assignment %d", enc.assignment)]++
			for _, c := range enc.chosen {
				if c < 0 {
					break
				}
				plan := enc.plans[c]
				switch plan.kind {
				case kindConstant:
					seen["constant"]++
				case kindVerbatim:
					seen["verbatim"]++
				default:
					seen[fmt.Sprintf("fixed order %d", plan.order)]++
					seen[fmt.Sprintf("partition order %d", plan.porder)]++
					if plan.rice2 {
						seen["RICE2"]++
					}
					for j := range 1 << plan.porder {
						if plan.escWidths[j] != 0 {
							seen["escape"]++
						}
					}
				}
			}
		}
	}
	t.Logf("coding choices: %v", seen)
	want := []string{"assignment 0", "assignment 1", "assignment 8", "assignment 9", "assignment 10",
		"constant", "verbatim", "escape"}
	for o := range maxFixedOrder + 1 {
		want = append(want, fmt.Sprintf("fixed order %d", o), fmt.Sprintf("partition order %d", o))
	}
	for _, key := range want {
		if seen[key] == 0 {
			t.Errorf("no frame used %s", key)
		}
	}
}

// encodeForcedRice2 encodes pcm like encodeStream, but codes every
// fixed-predictor subframe with RICE2 and parameters raised by 3 (so many
// exceed RICE's 14), keeping escaped partitions. The encoder never needs
// RICE2 for 16-bit audio, so this is how its path gets tested.
func encodeForcedRice2(t testing.TB, rate, channels, blockSize int, pcm []int16) ([]byte, [][]byte) {
	t.Helper()
	enc, err := NewEncoder(rate, channels, blockSize)
	if err != nil {
		t.Fatal(err)
	}
	step := blockSize * channels
	var frames [][]byte
	forced := 0
	for off := 0; off+step <= len(pcm); off += step {
		enc.planFrame(pcm[off : off+step])
		for _, c := range enc.chosen {
			if c < 0 || enc.plans[c].kind != kindFixed {
				continue
			}
			plan := &enc.plans[c]
			plan.rice2 = true
			for j := range 1 << plan.porder {
				plan.params[j] = min(plan.params[j]+3, maxRice2Param)
				if plan.params[j] > maxRiceParam {
					forced++
				}
			}
		}
		frames = append(frames, enc.writeFrame(nil))
	}
	if forced == 0 {
		t.Fatal("no RICE2 parameter above 14 was written")
	}
	return enc.Header(), frames
}

func TestRice2(t *testing.T) {
	for _, channels := range []int{1, 2} {
		pcm := randomStream(newTestRand(11), 200, 960, channels)
		header, frames := encodeForcedRice2(t, 48000, channels, 960, pcm)
		dec, err := NewDecoder(header)
		if err != nil {
			t.Fatal(err)
		}
		var out []int16
		for i, frame := range frames {
			if out, err = dec.AppendDecode(out, frame); err != nil {
				t.Fatalf("frame %d: %v", i, err)
			}
		}
		if !slices.Equal(out, pcm) {
			t.Fatalf("%d channels: RICE2 round trip differs", channels)
		}
	}
}

func TestFrameNumbers(t *testing.T) {
	// Frame numbers beyond one UTF-8 byte must round trip too.
	enc, err := NewEncoder(48000, 2, 16)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := NewDecoder(enc.Header())
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]int16, 32)
	for _, number := range []uint32{0, 0x7F, 0x80, 0x7FF, 0x800, 0xFFFF, 0x10000, 0x1FFFFF, 0x200000, 0x3FFFFFF, 0x4000000, 0x7FFFFFFF} {
		enc.frame = number
		pcm[0] = int16(number)
		frame, err := enc.Encode(pcm)
		if err != nil {
			t.Fatal(err)
		}
		out, err := dec.Decode(frame)
		if err != nil || !slices.Equal(out, pcm) {
			t.Fatalf("frame number %#x: %v", number, err)
		}
	}
	if enc.frame != 0 {
		t.Fatalf("frame number did not wrap: %#x", enc.frame)
	}
}

func TestRejects(t *testing.T) {
	if _, err := NewEncoder(48000, 3, 960); err == nil {
		t.Error("3 channels accepted")
	}
	if _, err := NewEncoder(48000, 2, 8); err == nil {
		t.Error("block size 8 accepted")
	}
	enc, _ := NewEncoder(48000, 2, 960)
	if _, err := enc.Encode(make([]int16, 960)); err == nil {
		t.Error("short block accepted")
	}
	frame, _ := enc.Encode(make([]int16, 1920))
	dec, _ := NewDecoder(enc.Header())
	frame[len(frame)-1] ^= 1
	if _, err := dec.Decode(frame); err == nil {
		t.Error("corrupt frame accepted")
	}
}

// readWAV returns the 16-bit PCM of a WAV file, or ok false.
func readWAV(path string) (pcm []int16, rate, channels int, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, 0, 0, false
	}
	bitsPer := 0
	for pos := 12; pos+8 <= len(data); {
		id := string(data[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4:]))
		body := data[pos+8 : min(len(data), pos+8+size)]
		switch id {
		case "fmt ":
			if len(body) < 16 {
				return nil, 0, 0, false
			}
			format := binary.LittleEndian.Uint16(body)
			channels = int(binary.LittleEndian.Uint16(body[2:]))
			rate = int(binary.LittleEndian.Uint32(body[4:]))
			bitsPer = int(binary.LittleEndian.Uint16(body[14:]))
			if format != 1 && format != 0xFFFE {
				return nil, 0, 0, false
			}
		case "data":
			if bitsPer != 16 || channels < 1 || channels > 2 {
				return nil, 0, 0, false
			}
			pcm = make([]int16, len(body)/2)
			for i := range pcm {
				pcm[i] = int16(binary.LittleEndian.Uint16(body[2*i:]))
			}
			return pcm, rate, channels, true
		}
		pos += 8 + size + size&1
	}
	return nil, 0, 0, false
}

func TestCompression(t *testing.T) {
	const blockSize = 960
	report := func(name string, rate, channels int, pcm []int16) {
		step := blockSize * channels
		pcm = pcm[:len(pcm)/step*step]
		if len(pcm) == 0 {
			return
		}
		size := roundTrip(t, rate, channels, blockSize, pcm)
		t.Logf("%-32s %6d Hz %d ch %8d PCM bytes -> %8d (ratio %.3f)", name, rate, channels, 2*len(pcm), size, float64(size)/float64(2*len(pcm)))
	}
	paths, _ := filepath.Glob(`C:\Windows\Media\*.wav`)
	var totalPCM, totalFLAC int
	for _, path := range paths {
		pcm, rate, channels, ok := readWAV(path)
		if !ok {
			continue
		}
		step := blockSize * channels
		pcm = pcm[:len(pcm)/step*step]
		if len(pcm) == 0 {
			continue
		}
		size := roundTrip(t, rate, channels, blockSize, pcm)
		totalPCM += 2 * len(pcm)
		totalFLAC += size
		t.Logf("%-32s %6d Hz %d ch %8d PCM bytes -> %8d (ratio %.3f)", filepath.Base(path), rate, channels, 2*len(pcm), size, float64(size)/float64(2*len(pcm)))
	}
	if totalPCM > 0 {
		t.Logf("%-32s %26d PCM bytes -> %8d (ratio %.3f)", "all Windows WAV files", totalPCM, totalFLAC, float64(totalFLAC)/float64(totalPCM))
	}
	report("sine+noise (10 s)", 48000, 2, generate(signals["sine+noise"], 500, blockSize, 2, 3))
	report("silence (10 s)", 48000, 2, generate(signals["silence"], 500, blockSize, 2, 3))
	report("white noise (10 s)", 48000, 2, generate(signals["noise"], 500, blockSize, 2, 3))
}

func BenchmarkEncode48kStereo960(b *testing.B) {
	for _, name := range []string{"sine+noise", "noise", "silence"} {
		b.Run(name, func(b *testing.B) {
			const frames = 50
			pcm := generate(signals[name], frames, 960, 2, 9)
			enc, err := NewEncoder(48000, 2, 960)
			if err != nil {
				b.Fatal(err)
			}
			buf := make([]byte, 0, 8192)
			b.SetBytes(960 * 2 * 2)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; b.Loop(); i++ {
				off := i % frames * 1920
				if _, err := enc.AppendFrame(buf[:0], pcm[off:off+1920]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkDecode48kStereo960(b *testing.B) {
	pcm := generate(signals["sine+noise"], 50, 960, 2, 9)
	header, frames := encodeStream(b, 48000, 2, 960, pcm)
	dec, err := NewDecoder(header)
	if err != nil {
		b.Fatal(err)
	}
	out := make([]int16, 0, 1920)
	b.SetBytes(960 * 2 * 2)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if _, err := dec.AppendDecode(out[:0], frames[i%len(frames)]); err != nil {
			b.Fatal(err)
		}
	}
}

// TestFFmpegConformance decodes streams with ffmpeg's FLAC decoder (the
// libavcodec decoder behind Chrome's WebCodecs), when ffmpeg is installed.
func TestFFmpegConformance(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	decode := func(header []byte, frames [][]byte) []int16 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-err_detect", "crccheck+bitstream+buffer+explode",
			"-f", "flac", "-i", "pipe:0", "-f", "s16le", "-acodec", "pcm_s16le", "pipe:1")
		cmd.Stdin = bytes.NewReader(slices.Concat(append([][]byte{header}, frames...)...))
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil || stderr.Len() > 0 {
			t.Fatalf("ffmpeg: %v %s", err, stderr.String())
		}
		pcm := make([]int16, len(out)/2)
		for i := range pcm {
			pcm[i] = int16(binary.LittleEndian.Uint16(out[2*i:]))
		}
		return pcm
	}
	for _, channels := range []int{1, 2} {
		pcm := randomStream(newTestRand(13), 300, 960, channels)
		header, frames := encodeStream(t, 48000, channels, 960, pcm)
		if got := decode(header, frames); !slices.Equal(got, pcm) {
			t.Fatalf("%d channels: ffmpeg decoded %d samples, differing from the %d encoded", channels, len(got), len(pcm))
		}
		header, frames = encodeForcedRice2(t, 48000, channels, 960, pcm)
		if got := decode(header, frames); !slices.Equal(got, pcm) {
			t.Fatalf("%d channels, forced RICE2: ffmpeg decoded %d samples, differing from the %d encoded", channels, len(got), len(pcm))
		}
		t.Logf("%d channels: %d frames bit-exact through ffmpeg, also with forced RICE2", channels, len(frames))
	}
}

func FuzzDecode(f *testing.F) {
	for _, channels := range []int{1, 2} {
		header, frames := encodeStream(f, 48000, channels, 960, randomStream(newTestRand(3), 20, 960, channels))
		for _, frame := range frames {
			f.Add(header, frame)
		}
	}
	f.Fuzz(func(t *testing.T, header, frame []byte) {
		dec, err := NewDecoder(header)
		if err != nil {
			return
		}
		_, _ = dec.Decode(frame) // must not panic
	})
}
