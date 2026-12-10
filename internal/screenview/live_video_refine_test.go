package screenview

import (
	"image"
	"testing"
	"time"
)

// fakeVideoEncoder returns a few bytes per picture.
type fakeVideoEncoder struct{}

func (fakeVideoEncoder) Encode(*image.RGBA, image.Rectangle, bool) ([]byte, error) {
	return []byte{0, 0, 0, 1, 0x65}, nil
}
func (fakeVideoEncoder) SetBitrate(int) {}
func (fakeVideoEncoder) Name() string   { return "fake" }
func (fakeVideoEncoder) Close()         {}

// TestVideoMarksStillTilesItRepaintsLossy: the viewer repaints the whole
// video rectangle from the decoded picture, so still tiles inside it become
// lossy too. They were not marked, were never refined, and stayed blurry
// after the stream ended.
func TestVideoMarksStillTilesItRepaintsLossy(t *testing.T) {
	grid := newTileGrid(LiveTileSize*12, LiveTileSize*10)
	reference := image.NewRGBA(image.Rect(0, 0, grid.width, grid.height))
	server := &liveServer{
		opts: LiveServerOptions{VideoEncoder: func(int, int, int, int) (VideoEncoder, error) { return fakeVideoEncoder{}, nil }},
		logf: func(string, ...any) {},
		rate: newFPSController([]string{FeatureScaledJPEG}, true, nil),
	}
	now := time.Now()
	// A frame of moving tiles around a still middle, like a window moved
	// around a still picture: the stream's rectangle covers both.
	still := map[int]bool{}
	for row := 1; row <= 8; row++ {
		for col := 1; col <= 10; col++ {
			index := row*grid.cols + col
			if row == 1 || row == 8 || col == 1 || col == 10 {
				grid.lastChange[index] = now
				grid.motionSince[index] = now.Add(-time.Second)
				grid.dirty[index] = true
			} else {
				still[index] = true
			}
		}
	}
	if rects := server.encodeVideo(grid, reference, now); len(rects) != 1 || rects[0].Enc != EncH264 {
		t.Fatalf("encodeVideo sent %d rects, want one video rect", len(rects))
	}
	for index := range still {
		if !grid.lossy[index] {
			t.Fatalf("still tile %d inside the video rectangle %v is not marked lossy", index, server.video.rect)
		}
	}
	// Once everything is still, the stream ends and those tiles are re-sent
	// losslessly.
	later := now.Add(time.Second)
	for index := range grid.lastChange {
		grid.motionSince[index] = time.Time{}
	}
	stale := map[int]bool{}
	for _, index := range server.staleLossyTiles(grid, later) {
		stale[index] = true
	}
	if server.video != nil {
		t.Fatal("the stream did not end once its area was still")
	}
	for index := range still {
		if !stale[index] {
			t.Fatalf("still tile %d under the ended stream is not refined", index)
		}
	}
}
