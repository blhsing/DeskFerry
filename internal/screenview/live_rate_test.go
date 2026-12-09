package screenview

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// throttledWriter limits a writer to rate bytes per second.
type throttledWriter struct {
	w     io.Writer
	rate  float64
	start time.Time
	sent  float64
}

func (t *throttledWriter) Write(p []byte) (int, error) {
	if t.start.IsZero() {
		t.start = time.Now()
	}
	t.sent += float64(len(p))
	if due := t.start.Add(time.Duration(t.sent / t.rate * float64(time.Second))); time.Until(due) > 0 {
		time.Sleep(time.Until(due))
	}
	return t.w.Write(p)
}

// movingSource changes every tile on every capture, like full-screen video.
type movingSource struct {
	frames []*image.RGBA
	index  int
}

func (s *movingSource) Next(timeout time.Duration) (*image.RGBA, bool, error) {
	time.Sleep(10 * time.Millisecond)
	s.index++
	return s.frames[s.index%len(s.frames)], true, nil
}
func (s *movingSource) Cursor() CursorState { return CursorState{} }
func (s *movingSource) Method() string      { return "moving" }
func (s *movingSource) Close()              {}

func TestCompressionRaisesFrameRateOnASlowLink(t *testing.T) {
	if testing.Short() {
		t.Skip("takes about 20 seconds")
	}
	var frames []*image.RGBA
	for seed := int64(1); seed <= 6; seed++ {
		frames = append(frames, photoFrame(1280, 720, seed))
	}
	key := DeriveScreenKey("room", "secret")
	serverSide, clientSide := net.Pipe()
	var logMu sync.Mutex
	var levelLog []string
	go func() {
		defer serverSide.Close()
		reader := bufio.NewReader(serverSide)
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		request, err := ReadRequest(bytes.NewReader(line))
		if err != nil {
			return
		}
		conn := struct {
			io.Reader
			io.Writer
		}{reader, &throttledWriter{w: serverSide, rate: 1.5 * (1 << 20)}}
		_ = ServeLive(context.Background(), conn, request, LiveServerOptions{ScreenKey: key, Source: &movingSource{frames: frames}, Host: &fakeHost{},
			Logf: func(format string, args ...any) {
				logMu.Lock()
				levelLog = append(levelLog, time.Now().Format("15:04:05.000")+" "+sprintf(format, args...))
				logMu.Unlock()
			}})
	}()
	var mu sync.Mutex
	var stamps []time.Time
	scaled := 0
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, Client: "viewer", Name: "rate test",
		OnEncoded: func(event EncodedEvent) {
			for _, rect := range event.Rects {
				if rect.Enc == EncJPEGScaled {
					mu.Lock()
					scaled++
					mu.Unlock()
				}
			}
		},
		OnFrame: func(FrameUpdate) {
			mu.Lock()
			stamps = append(stamps, time.Now())
			mu.Unlock()
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	started := time.Now()
	time.Sleep(20 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	perSecond := make([]int, 20)
	for _, stamp := range stamps {
		if second := int(stamp.Sub(started) / time.Second); second >= 0 && second < len(perSecond) {
			perSecond[second]++
		}
	}
	t.Logf("frames per second: %v (scaled rects: %d)", perSecond, scaled)
	logMu.Lock()
	for _, line := range levelLog {
		t.Log(line)
	}
	logMu.Unlock()
	early := float64(perSecond[0]+perSecond[1]+perSecond[2]) / 3
	late := float64(perSecond[16]+perSecond[17]+perSecond[18]+perSecond[19]) / 4
	if late < early*2 {
		t.Fatalf("frame rate did not improve enough: early %.1f fps, late %.1f fps", early, late)
	}
	if scaled == 0 {
		t.Fatal("no reduced-resolution rects were sent")
	}
}

func sprintf(format string, args ...any) string {
	return fmt.Sprintf(format, args...)
}

func TestMinFPSZeroSendsOnlyLossless(t *testing.T) {
	var frames []*image.RGBA
	for seed := int64(1); seed <= 3; seed++ {
		frames = append(frames, photoFrame(320, 192, seed))
	}
	key := DeriveScreenKey("room", "secret")
	serverSide, clientSide := net.Pipe()
	go func() {
		defer serverSide.Close()
		reader := bufio.NewReader(serverSide)
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		request, err := ReadRequest(bytes.NewReader(line))
		if err != nil {
			return
		}
		_ = ServeLive(context.Background(), struct {
			io.Reader
			io.Writer
		}{reader, &throttledWriter{w: serverSide, rate: 150 << 10}}, request, LiveServerOptions{ScreenKey: key, Source: &movingSource{frames: frames}, Host: &fakeHost{}, Logf: t.Logf})
	}()
	var mu sync.Mutex
	lossy, total := 0, 0
	zero := 0
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, MinFPS: &zero, OnEncoded: func(event EncodedEvent) {
		mu.Lock()
		defer mu.Unlock()
		for _, rect := range event.Rects {
			total++
			if rect.Enc == EncJPEG || rect.Enc == EncJPEGScaled {
				lossy++
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	time.Sleep(2 * time.Second)
	if err := client.SetMinFPS(ctx, 30); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if total == 0 || lossy != 0 {
		mu.Unlock()
		t.Fatalf("with min fps 0: %d rects, %d lossy", total, lossy)
	}
	mu.Unlock()
	// The link is too slow for 30 lossless frames a second, so compression
	// must start.
	time.Sleep(4 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	if lossy == 0 {
		t.Fatal("photo tiles stayed lossless after raising min fps to 30 on a slow link")
	}
}

// delayedReader delivers what src produces delay later, like a link with
// latency in one direction.
type delayedReader struct {
	chunks  chan delayedChunk
	pending []byte
}

type delayedChunk struct {
	data []byte
	due  time.Time
}

func newDelayedReader(src io.Reader, delay time.Duration) *delayedReader {
	reader := &delayedReader{chunks: make(chan delayedChunk, 4096)}
	go func() {
		defer close(reader.chunks)
		buffer := make([]byte, 64<<10)
		for {
			n, err := src.Read(buffer)
			if n > 0 {
				reader.chunks <- delayedChunk{data: append([]byte(nil), buffer[:n]...), due: time.Now().Add(delay)}
			}
			if err != nil {
				return
			}
		}
	}()
	return reader
}

func (r *delayedReader) Read(p []byte) (int, error) {
	if len(r.pending) == 0 {
		chunk, ok := <-r.chunks
		if !ok {
			return 0, io.EOF
		}
		time.Sleep(time.Until(chunk.due))
		r.pending = chunk.data
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

// With 200 ms of latency on the acknowledgements, a sender that keeps only
// one frame in flight is limited to about five frames a second however fast
// the link is. The same stream without latency first measures what this
// machine delivers, since encoding photographs takes most of a slow CI
// runner's CPU; with latency it must keep most of that rate.
func TestFramesArePipelinedOverLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("takes about 24 seconds")
	}
	baseline := streamFrameRate(t, 0, "without latency")
	if baseline < 10 {
		// Below about ten frames a second a sender that waits for every
		// acknowledgement (about five) cannot be told apart from one that
		// pipelines: there is nothing to check on this machine.
		t.Skipf("this machine delivers only %.1f fps even without latency", baseline)
	}
	late := streamFrameRate(t, 200*time.Millisecond, "with 200 ms ack latency")
	if want := 0.6 * baseline; late < want {
		t.Fatalf("only %.1f fps with 200 ms ack latency, %.1f without: frames are not pipelined (want at least %.1f)", late, baseline, want)
	}
}

// streamFrameRate streams changing photographs over a 4 MB/s link whose
// acknowledgements arrive latency late, and returns the frame rate over the
// last four of twelve seconds, once compression has settled.
func streamFrameRate(t *testing.T, latency time.Duration, name string) float64 {
	t.Helper()
	var frames []*image.RGBA
	for seed := int64(1); seed <= 6; seed++ {
		frames = append(frames, photoFrame(1280, 720, seed))
	}
	key := DeriveScreenKey("room", "secret")
	serverSide, clientSide := net.Pipe()
	go func() {
		defer serverSide.Close()
		reader := bufio.NewReader(newDelayedReader(serverSide, latency))
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		request, err := ReadRequest(bytes.NewReader(line))
		if err != nil {
			return
		}
		_ = ServeLive(context.Background(), struct {
			io.Reader
			io.Writer
		}{reader, &throttledWriter{w: serverSide, rate: 4 << 20}}, request, LiveServerOptions{ScreenKey: key, Source: &movingSource{frames: frames}, Host: &fakeHost{}, Logf: t.Logf})
	}()
	var mu sync.Mutex
	var stamps []time.Time
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, OnFrame: func(FrameUpdate) {
		mu.Lock()
		stamps = append(stamps, time.Now())
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	started := time.Now()
	time.Sleep(12 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	perSecond := make([]int, 12)
	for _, stamp := range stamps {
		if second := int(stamp.Sub(started) / time.Second); second >= 0 && second < len(perSecond) {
			perSecond[second]++
		}
	}
	late := float64(perSecond[8]+perSecond[9]+perSecond[10]+perSecond[11]) / 4
	t.Logf("frames per second %s: %v (%.1f fps at the end)", name, perSecond, late)
	return late
}

func TestControllerSkipsAStepThatDidNotHelp(t *testing.T) {
	c := newFPSController([]string{FeatureScaledJPEG}, false, nil)
	now := time.Now()
	second := func(fps float64) {
		now = now.Add(time.Second)
		c.decide(now, fps, true, true, int64(fps), 0)
	}
	c.decide(now, 3, true, true, 3, 0)
	if c.level != 1 {
		t.Fatalf("level = %d, want a trial of 1", c.level)
	}
	second(3) // warm-up: frames of the old level still arriving
	second(6) // level 1 helped
	second(6)
	if c.level != 2 {
		t.Fatalf("level = %d, want a trial of 2", c.level)
	}
	second(6)   // warm-up
	second(6.2) // level 2 did not help
	if c.level != 1 {
		t.Fatalf("level = %d, want a revert to 1", c.level)
	}
	second(6)
	if c.level != 3 {
		t.Fatalf("level = %d, want level 2 skipped for a trial of 3", c.level)
	}
}

// TestControllerWaitsBeforeJudgingStrongerCompression: with slow
// acknowledgements the first window after a step still counts frames of the
// lighter level, so judging it then rejected every step and left the frame
// rate low. A step that helps only from its second window is kept.
func TestControllerWaitsBeforeJudgingStrongerCompression(t *testing.T) {
	c := newFPSController([]string{FeatureScaledJPEG}, false, nil)
	now := time.Now()
	c.decide(now, 3, true, true, 3, 0)
	if c.level != 1 {
		t.Fatalf("level = %d, want a trial of 1", c.level)
	}
	now = now.Add(time.Second)
	c.decide(now, 2, true, true, 2, 0) // no gain yet: still the old frames
	if c.level != 1 {
		t.Fatalf("level = %d after the first window, want the trial still running", c.level)
	}
	now = now.Add(time.Second)
	c.decide(now, 12, true, true, 12, 0)
	if c.level != 1 || c.trial != nil {
		t.Fatalf("level = %d, trial %+v: the step that helped was not kept", c.level, c.trial)
	}
}

// TestControllerKeepsVideoWhileMotionLasts covers a screen saver: once video
// keeps up, changes no longer wait for the link, but the screen is still
// moving, so the controller must neither call it calm nor try lighter levels.
func TestControllerKeepsVideoWhileMotionLasts(t *testing.T) {
	c := newFPSController([]string{FeatureScaledJPEG, FeatureH264}, true, nil)
	video := c.maxLevel
	if !c.levels[video].Video {
		t.Fatalf("strongest level %+v is not video", c.levels[video])
	}
	now := time.Now()
	second := func() time.Time { now = now.Add(time.Second); return now }
	c.setLevel(video, "test")
	c.keptTiles[video] = 1200
	for range 60 {
		c.decide(second(), 25, false, true, 25, 1150)
		if c.level != video {
			t.Fatalf("left video for level %d during sustained motion", c.level)
		}
	}
	// The screen calms down, then the motion returns: straight back to video.
	for range 6 {
		c.decide(second(), 0, false, false, 0, 0)
	}
	if c.level != 0 {
		t.Fatalf("level = %d after calm, want 0", c.level)
	}
	c.decide(second(), 3, true, true, 3, 1200)
	if c.level != video {
		t.Fatalf("level = %d when motion returned, want a trial of video (%d)", c.level, video)
	}
	// Motion shrinks to a small area (typing): lighter levels are tried.
	c.trial = nil
	for range headroomWindows {
		c.decide(second(), 20, false, true, 20, 40)
	}
	if c.level != video-1 {
		t.Fatalf("level = %d with little motion, want a trial of %d", c.level, video-1)
	}
	c.decide(second(), 20, false, true, 20, 40) // frames still arriving from video
	c.decide(second(), 20, false, true, 20, 40)
	if c.level != video-1 || c.trial != nil {
		t.Fatalf("lighter level was not kept (level %d)", c.level)
	}
}

func TestControllerGoesStraightToVideoForFullScreenMotion(t *testing.T) {
	c := newFPSController([]string{FeatureH264}, true, nil)
	c.totalTiles = 1000
	c.decide(time.Now(), 2, true, true, 2, 900)
	if c.level != c.maxLevel || !c.levels[c.level].Video {
		t.Fatalf("level = %d, want a trial of video (%d)", c.level, c.maxLevel)
	}
	c = newFPSController([]string{FeatureH264}, true, nil)
	c.totalTiles = 1000
	c.decide(time.Now(), 2, true, true, 2, 100)
	if c.level != 1 {
		t.Fatalf("level = %d for a small moving area, want the next step (1)", c.level)
	}
}

// tickerSource changes a photographic area until stopped and keeps changing
// a small corner, like a clock, all the time.
type tickerSource struct {
	photos  []*image.RGBA
	stopped atomic.Bool
	index   int
}

func (s *tickerSource) Next(timeout time.Duration) (*image.RGBA, bool, error) {
	time.Sleep(20 * time.Millisecond)
	s.index++
	photo := s.photos[0]
	if !s.stopped.Load() {
		photo = s.photos[s.index%len(s.photos)]
	}
	frame := image.NewRGBA(photo.Bounds())
	copy(frame.Pix, photo.Pix)
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			offset := frame.PixOffset(x, y)
			frame.Pix[offset], frame.Pix[offset+1], frame.Pix[offset+2] = uint8(s.index*40), uint8(s.index*90), 0
		}
	}
	return frame, true, nil
}
func (s *tickerSource) Cursor() CursorState { return CursorState{} }
func (s *tickerSource) Method() string      { return "ticker" }
func (s *tickerSource) Close()              {}

// TestStillAreasAreRefinedWhileAClockTicks checks that lossy areas are re-sent
// losslessly once they stop changing, even though another part of the screen
// never stops.
func TestStillAreasAreRefinedWhileAClockTicks(t *testing.T) {
	source := &tickerSource{}
	for seed := int64(1); seed <= 3; seed++ {
		source.photos = append(source.photos, photoFrame(640, 384, seed))
	}
	key := DeriveScreenKey("room", "secret")
	serverSide, clientSide := net.Pipe()
	go func() {
		defer serverSide.Close()
		reader := bufio.NewReader(serverSide)
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		request, err := ReadRequest(bytes.NewReader(line))
		if err != nil {
			return
		}
		_ = ServeLive(context.Background(), struct {
			io.Reader
			io.Writer
		}{reader, &throttledWriter{w: serverSide, rate: 300 << 10}}, request, LiveServerOptions{ScreenKey: key, Source: source, Host: &fakeHost{}, Logf: t.Logf})
	}()
	var mu sync.Mutex
	lossy := 0
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, OnEncoded: func(event EncodedEvent) {
		mu.Lock()
		defer mu.Unlock()
		for _, rect := range event.Rects {
			if rect.Enc == EncJPEG || rect.Enc == EncJPEGScaled {
				lossy++
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	time.Sleep(5 * time.Second)
	mu.Lock()
	sentLossy := lossy
	mu.Unlock()
	if sentLossy == 0 {
		t.Fatal("the moving photo was never compressed on a slow link")
	}
	source.stopped.Store(true)
	want := source.photos[0]
	deadline := time.Now().Add(8 * time.Second)
	for {
		snapshot, _, _ := client.Snapshot()
		differ := 0
		if snapshot != nil {
			for y := 64; y < want.Rect.Dy(); y++ {
				start, end := want.PixOffset(0, y), want.PixOffset(want.Rect.Dx(), y)
				if !bytes.Equal(snapshot.Pix[start:end], want.Pix[start:end]) {
					differ++
				}
			}
		}
		if differ == 0 && snapshot != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d rows of the still photo were not refined losslessly while the corner kept changing", differ)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestControllerLeavesVideoWithFrameRateToSpare: with Min fps 15 and video at
// 18 fps over the whole screen, a lighter level is tried after five windows
// to spare. When it cannot keep up, video comes back and the next try waits
// longer each time, up to maximumCooldown; when it can, it stays.
func TestControllerLeavesVideoWithFrameRateToSpare(t *testing.T) {
	c := newFPSController([]string{FeatureH264}, true, nil)
	c.setTarget(15)
	video := c.maxLevel
	c.setLevel(video, "test")
	c.keptTiles[video] = 1200
	now := time.Now()
	second := func() time.Time { now = now.Add(time.Second); return now }
	var tries []time.Time
	for range 600 {
		if c.level == video {
			c.decide(second(), 18, false, true, 18, 1100)
			if c.level == video-1 {
				tries = append(tries, now)
			}
			continue
		}
		// JPEG cannot keep the whole screen moving.
		c.decide(second(), 4, true, true, 4, 1100)
	}
	if len(tries) < 3 {
		t.Fatalf("tried a lighter level %d times in 10 minutes, want several", len(tries))
	}
	if c.level != video {
		t.Fatalf("level = %d after failed tries, want video (%d)", c.level, video)
	}
	for index := 2; index < len(tries); index++ {
		if gap := tries[index].Sub(tries[index-1]); gap < tries[index-1].Sub(tries[index-2]) && gap < maximumCooldown {
			t.Fatalf("tries %v apart after %v: the wait did not grow", gap, tries[index-1].Sub(tries[index-2]))
		}
	}
	if last := tries[len(tries)-1].Sub(tries[len(tries)-2]); last > maximumCooldown+2*headroomWindows*time.Second {
		t.Fatalf("tries %v apart, want at most about %v", last, maximumCooldown)
	}
	// The link recovered: the lighter level keeps the frame rate and stays.
	c = newFPSController([]string{FeatureH264}, true, nil)
	c.setTarget(15)
	c.setLevel(video, "test")
	c.keptTiles[video] = 1200
	for range headroomWindows {
		c.decide(second(), 18, false, true, 18, 1100)
	}
	if c.level != video-1 {
		t.Fatalf("level = %d with frame rate to spare, want a trial of %d", c.level, video-1)
	}
	c.decide(second(), 18, false, true, 18, 1100) // warmup
	c.decide(second(), 20, false, true, 20, 1100)
	if c.level != video-1 || c.trial != nil {
		t.Fatalf("lighter level was not kept (level %d)", c.level)
	}
}

// TestControllerWaitsWhileNothingArrives: at the start a large first frame
// can keep anything from arriving for seconds; a trial must not count that
// against the stronger level.
func TestControllerWaitsWhileNothingArrives(t *testing.T) {
	c := newFPSController([]string{FeatureH264}, true, nil)
	c.totalTiles = 1000
	now := time.Now()
	c.decide(now, 0, true, true, 0, 900)
	video := c.maxLevel
	if c.level != video {
		t.Fatalf("level = %d, want a trial of video", c.level)
	}
	for second := 1; second <= 8; second++ {
		c.decide(now.Add(time.Duration(second)*time.Second), 0, true, true, 0, 900)
		if c.level != video {
			t.Fatalf("left video after %d s although nothing arrived at either level", second)
		}
	}
	if !now.Add(9 * time.Second).After(c.upCooldown[video]) {
		t.Fatal("video was put on cooldown")
	}
}
