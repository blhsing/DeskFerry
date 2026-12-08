//go:build windows

package homewindows

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
)

// soundMark is where in the played sound a sound quality was chosen.
type soundMark struct {
	tier   string
	sample int
}

// listenThroughTiers listens to a saved destination with adaptive audio,
// pins every sound quality in turn and then Adaptive for perTier each, and
// returns the left channel as the viewer played it, where each choice was
// made, and the number of records that failed to decode.
func listenThroughTiers(t *testing.T, name string, perTier time.Duration) ([]int16, []soundMark, int) {
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	conn, _, err := dialRelayService(ctx, cfg, tunnel.ServiceScreen)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var played []int16
	var decodeErrors int
	receiver := screenview.NewAudioReceiver(newViewerAudioDecoder, func(pcm []byte) {
		mu.Lock()
		for i := 0; i+1 < len(pcm); i += 4 {
			played = append(played, int16(binary.LittleEndian.Uint16(pcm[i:])))
		}
		mu.Unlock()
	})
	defer receiver.Close()
	var receiverMu sync.Mutex
	client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{
		ScreenKey: cfg.screenKey(), Client: "viewer", Name: "DeskFerry sound check",
		AudioCodecs: viewerAudioCodecs,
		OnAudioRecord: func(record []byte) {
			receiverMu.Lock()
			defer receiverMu.Unlock()
			if err := receiver.Add(append([]byte(nil), record...)); err != nil {
				mu.Lock()
				decodeErrors++
				mu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	time.Sleep(3 * time.Second)
	tiers := []string{}
	for _, tier := range screenview.AudioTiers {
		tiers = append(tiers, tier.Name)
	}
	tiers = append(tiers, screenview.AudioQualityAdaptive)
	var marks []soundMark
	for _, tier := range tiers {
		mu.Lock()
		marks = append(marks, soundMark{tier: tier, sample: len(played)})
		mu.Unlock()
		if err := client.SetAudioQuality(ctx, tier); err != nil {
			t.Fatalf("choose %s: %v", tier, err)
		}
		time.Sleep(perTier)
		mu.Lock()
		count := len(played)
		mu.Unlock()
		t.Logf("chose %-13s -> Work PC sends %-13q; %.1f s played so far", tier, client.Status().AudioTier, float64(count)/48000)
	}
	mu.Lock()
	defer mu.Unlock()
	return append([]int16(nil), played...), marks, decodeErrors
}

// countGaps counts runs of silence longer than 30 ms after the sound starts.
func countGaps(played []int16) int {
	gaps, run, started := 0, 0, false
	for _, v := range played {
		if v > -60 && v < 60 {
			run++
			continue
		}
		if started && run > 1440 {
			gaps++
		}
		started, run = true, 0
	}
	return gaps
}

// TestManualSoundQualitySwitching listens while every sound quality is
// chosen in turn and checks the played sound for gaps and jumps. Play a
// steady 440 Hz tone on that Work PC meanwhile. Set
// DESKFERRY_MANUAL_SOUND_DESTINATION to a destination.
func TestManualSoundQualitySwitching(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_SOUND_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_SOUND_DESTINATION to listen to a destination")
	}
	played, marks, decodeErrors := listenThroughTiers(t, name, 4*time.Second)
	seconds := float64(len(played)) / 48000
	gaps := countGaps(played)
	peak := 0.0
	for _, v := range played {
		peak = max(peak, math.Abs(float64(v)))
	}
	natural := 2 * math.Pi * 440 / 48000 * peak
	worst := 0.0
	for i := 1; i < len(played); i++ {
		worst = max(worst, math.Abs(float64(played[i])-float64(played[i-1])))
	}
	t.Logf("played %.1f s; %d gaps over 30 ms; largest step %.0f (tone's own %.0f at peak %.0f); %d decode errors", seconds, gaps, worst, natural, peak, decodeErrors)
	if seconds < float64(len(marks))*4*0.9 {
		t.Errorf("only %.1f s of sound played", seconds)
	}
	if gaps > 0 || decodeErrors > 0 {
		t.Errorf("sound broke up")
	}
}

// The sweep tone is a sine whose pitch glides between 300 and 900 Hz and back
// every 4 seconds, f(t) = 600 + 300 sin(pi t / 2), so its phase is
// 2 pi 600 t - 1200 cos(pi t / 2). It repeats exactly every 4 seconds and
// never within that, so where a stretch of played sound sits in it is known
// to a fraction of a sample.
const (
	sweepRate   = 48000
	sweepPeriod = 4 * sweepRate
	sweepLevel  = 9000.0
)

func sweepSample(t float64) float64 {
	return sweepLevel * math.Sin(2*math.Pi*600*t-1200*math.Cos(math.Pi*t/2))
}

// TestManualWriteSweepWAV writes the sweep tone, 16-bit stereo at 48 kHz, to
// DESKFERRY_MANUAL_SOUND_WAV, DESKFERRY_MANUAL_SOUND_WAV_SECONDS long
// (default 90).
func TestManualWriteSweepWAV(t *testing.T) {
	path := os.Getenv("DESKFERRY_MANUAL_SOUND_WAV")
	if path == "" {
		t.Skip("set DESKFERRY_MANUAL_SOUND_WAV to a file to write")
	}
	seconds := 90
	if value, err := strconv.Atoi(os.Getenv("DESKFERRY_MANUAL_SOUND_WAV_SECONDS")); err == nil && value > 0 {
		seconds = value
	}
	frames := seconds * sweepRate
	out := make([]byte, 44+frames*4)
	copy(out, "RIFF")
	binary.LittleEndian.PutUint32(out[4:], uint32(36+frames*4))
	copy(out[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(out[16:], 16)
	binary.LittleEndian.PutUint16(out[20:], 1)
	binary.LittleEndian.PutUint16(out[22:], 2)
	binary.LittleEndian.PutUint32(out[24:], sweepRate)
	binary.LittleEndian.PutUint32(out[28:], sweepRate*4)
	binary.LittleEndian.PutUint16(out[32:], 4)
	binary.LittleEndian.PutUint16(out[34:], 16)
	copy(out[36:], "data")
	binary.LittleEndian.PutUint32(out[40:], uint32(frames*4))
	for i := 0; i < frames; i++ {
		v := uint16(int16(math.Round(sweepSample(float64(i) / sweepRate))))
		binary.LittleEndian.PutUint16(out[44+4*i:], v)
		binary.LittleEndian.PutUint16(out[46+4*i:], v)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// sweepScore compares played[start:start+length] with the sweep tone shifted
// by offset samples: the best gain, the normalised correlation, and the
// energy left after subtracting the scaled tone.
func sweepScore(played []int16, start, length int, offset float64) (gain, corr, residual float64) {
	var pr, rr, pp float64
	for i := start; i < start+length; i++ {
		r := sweepSample((float64(i) + offset) / sweepRate)
		p := float64(played[i])
		pr += p * r
		rr += r * r
		pp += p * p
	}
	gain = pr / rr
	return gain, pr / math.Sqrt(rr*pp+1e-9), pp - gain*pr
}

// sweepFit finds where a stretch of played sound sits in the sweep tone:
// it searches whole-sample offsets within span of guess, refines to a
// fraction of a sample, and returns the offset (modulo the period), the gain
// and the ratio of tone to everything else in dB.
func sweepFit(played []int16, start, length int, guess float64, span int) (offset, gain, snr float64) {
	best, bestCorr := guess, math.Inf(-1)
	for k := -span; k <= span; k++ {
		if _, c, _ := sweepScore(played, start, length, guess+float64(k)); c > bestCorr {
			best, bestCorr = guess+float64(k), c
		}
	}
	lo, hi := best-1, best+1
	for range 30 {
		a := hi - (hi-lo)*0.618
		b := lo + (hi-lo)*0.618
		_, ca, _ := sweepScore(played, start, length, a)
		_, cb, _ := sweepScore(played, start, length, b)
		if ca > cb {
			hi = b
		} else {
			lo = a
		}
	}
	offset = (lo + hi) / 2
	gain, _, residual := sweepScore(played, start, length, offset)
	signal := 0.0
	for i := start; i < start+length; i++ {
		r := gain * sweepSample((float64(i)+offset)/sweepRate)
		signal += r * r
	}
	snr = 10 * math.Log10(signal/math.Max(residual, 1e-9))
	return math.Mod(offset+10*sweepPeriod, sweepPeriod), gain, snr
}

// TestManualSoundQualitySweep listens while every sound quality is chosen in
// turn, with the sweep tone playing on the Work PC (write it with
// TestManualWriteSweepWAV), and checks how seamlessly one stream hands over
// to the next. It follows where the played sound sits in the tone every
// 20 ms: a switch that is not lined up moves that position, and a crossfade
// between misaligned streams loses accuracy against the tone or dips in
// level. Set DESKFERRY_MANUAL_SOUND_DESTINATION to a destination.
func TestManualSoundQualitySweep(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_SOUND_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_SOUND_DESTINATION to listen to a destination")
	}
	played, marks, decodeErrors := listenThroughTiers(t, name, 5*time.Second)
	if path := os.Getenv("DESKFERRY_MANUAL_SOUND_SAVE"); path != "" {
		saveSweepRecording(t, path, played, marks)
	}
	analyzeSweep(t, played, marks, decodeErrors)
}

// TestManualSoundSweepAnalysis analyses a recording saved with
// DESKFERRY_MANUAL_SOUND_SAVE again, from DESKFERRY_MANUAL_SOUND_LOAD.
func TestManualSoundSweepAnalysis(t *testing.T) {
	path := os.Getenv("DESKFERRY_MANUAL_SOUND_LOAD")
	if path == "" {
		t.Skip("set DESKFERRY_MANUAL_SOUND_LOAD to a saved recording")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved sweepRecording
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	var marks []soundMark
	for _, mark := range saved.Marks {
		marks = append(marks, soundMark{tier: mark.Tier, sample: mark.Sample})
	}
	analyzeSweep(t, saved.Played, marks, 0)
}

type sweepRecording struct {
	Played []int16
	Marks  []struct {
		Tier   string
		Sample int
	}
}

func saveSweepRecording(t *testing.T, path string, played []int16, marks []soundMark) {
	saved := sweepRecording{Played: played}
	for _, mark := range marks {
		saved.Marks = append(saved.Marks, struct {
			Tier   string
			Sample int
		}{mark.tier, mark.sample})
	}
	raw, err := json.Marshal(saved)
	if err == nil {
		err = os.WriteFile(path, raw, 0o644)
	}
	if err != nil {
		t.Errorf("save the recording: %v", err)
	}
}

// sweepLocate searches the whole period for where a stretch of played sound
// sits in the sweep tone, comparing every other sample.
func sweepLocate(played []int16, start, length int) (float64, float64) {
	best, bestCorr := 0.0, math.Inf(-1)
	for offset := 0; offset < sweepPeriod; offset += 2 {
		var pr, rr, pp float64
		for i := start; i < start+length; i += 3 {
			r := sweepSample(float64(i+offset) / sweepRate)
			p := float64(played[i])
			pr += p * r
			rr += r * r
			pp += p * p
		}
		if c := pr / math.Sqrt(rr*pp+1e-9); c > bestCorr {
			best, bestCorr = float64(offset), c
		}
	}
	return best, bestCorr
}

func analyzeSweep(t *testing.T, played []int16, marks []soundMark, decodeErrors int) {
	gaps := countGaps(played)
	t.Logf("played %.1f s; %d gaps over 30 ms; %d decode errors", float64(len(played))/sweepRate, gaps, decodeErrors)
	const window, hop = 4800, 960
	// Find the tone (the first loud 100 ms) and place it by a search over
	// the whole period.
	start := -1
	for i := 0; i+window < len(played); i += hop {
		loud := 0.0
		for _, v := range played[i : i+window] {
			loud = max(loud, math.Abs(float64(v)))
		}
		if loud > sweepLevel/8 {
			start = i + window
			break
		}
	}
	if start < 0 || start+sweepRate > len(played) {
		t.Fatal("the sweep tone was not heard; play it on the Work PC")
	}
	coarse, _ := sweepLocate(played, start, window)
	type point struct {
		at                      int
		offset, gain, snr, jump float64
	}
	var points []point
	guess := coarse
	relocks := 0
	for at := start; at+window <= len(played); at += hop {
		offset, gain, snr := sweepFit(played, at, window, guess, 6)
		if snr < 10 {
			// Lost the tone: search the whole period again, and say where.
			found, corr := sweepLocate(played, at, window)
			offset, gain, snr = sweepFit(played, at, window, found, 3)
			relocks++
			if relocks <= 12 {
				peak := 0.0
				for _, v := range played[at : at+window] {
					peak = max(peak, math.Abs(float64(v)))
				}
				t.Logf("at %.2f s the tone moved: now at %.1f (was %.1f), correlation %.2f, %.1f dB, peak %.0f", float64(at)/sweepRate, offset, guess, corr, snr, peak)
			}
		}
		jump := 0.0
		if len(points) > 0 {
			jump = math.Mod(offset-points[len(points)-1].offset+1.5*sweepPeriod, sweepPeriod) - sweepPeriod/2
		}
		points = append(points, point{at: at, offset: offset, gain: gain, snr: snr, jump: jump})
		guess = offset
	}
	t.Logf("searched again %d times", relocks)
	if from, err := strconv.ParseFloat(os.Getenv("DESKFERRY_MANUAL_SOUND_DUMP_FROM"), 64); err == nil {
		to, _ := strconv.ParseFloat(os.Getenv("DESKFERRY_MANUAL_SOUND_DUMP_TO"), 64)
		for _, p := range points {
			if at := float64(p.at) / sweepRate; at >= from && at <= to {
				t.Logf("%6.2f s  position %9.2f  jump %+8.2f  gain %.3f  %5.1f dB", at, p.offset, p.jump, p.gain, p.snr)
			}
		}
	}
	// Per chosen quality: its steady accuracy over its last 2 seconds, and
	// over the 3 seconds after it was chosen (when the switch happens) the
	// worst accuracy, the largest move of the sound and the largest change
	// of level from one 20 ms step to the next. The Work PC's own sound path
	// drifts slowly in level and timing with pitch; a switch that is not
	// seamless moves the sound or changes its level suddenly.
	failed := false
	for k, mark := range marks {
		end := len(played)
		if k+1 < len(marks) {
			end = marks[k+1].sample
		}
		var steady []float64
		worstSNR, worstJump, worstStep := math.Inf(1), 0.0, 0.0
		for j, p := range points {
			if p.at >= end-2*sweepRate && p.at+window <= end {
				steady = append(steady, p.snr)
			}
			if p.at >= mark.sample && p.at < mark.sample+3*sweepRate && p.at+window <= end {
				worstSNR = min(worstSNR, p.snr)
				if math.Abs(p.jump) > math.Abs(worstJump) {
					worstJump = p.jump
				}
				if j > 0 && points[j-1].gain > 0 && p.gain > 0 {
					worstStep = max(worstStep, math.Abs(20*math.Log10(p.gain/points[j-1].gain)))
				}
			}
		}
		if len(steady) == 0 || math.IsInf(worstSNR, 1) {
			t.Logf("%-13s not enough tone heard", mark.tier)
			continue
		}
		sort.Float64s(steady)
		median := steady[len(steady)/2]
		// The accuracy of the stream being left, over its last 2 seconds.
		before := steady[0]
		for _, p := range points {
			if p.at >= mark.sample-2*sweepRate && p.at+window <= mark.sample {
				before = min(before, p.snr)
			}
		}
		t.Logf("%-13s steady %5.1f dB; around the switch: worst %5.1f dB (before it %5.1f), sound moved %+.2f samples, level stepped %.2f dB",
			mark.tier, median, worstSNR, before, worstJump, worstStep)
		if math.Abs(worstJump) > 4 || worstSNR < min(before, steady[0])-6 || worstStep > 0.5 {
			failed = true
		}
	}
	if gaps > 0 || decodeErrors > 0 || failed {
		t.Errorf("a switch was not seamless")
	}
}
