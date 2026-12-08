package screenview

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"
	"time"
)

type fakePCMSource struct{}

func (fakePCMSource) Run(ctx context.Context, deliver func([]byte)) error { return nil }
func (fakePCMSource) RunPCM(ctx context.Context, deliver func([]byte)) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			deliver(make([]byte, 480*4))
		}
	}
}

type fakeTierEncoder struct{ tier AudioTier }

func (e fakeTierEncoder) Start() [][]byte {
	if e.tier.Codec == AudioCodecFLAC {
		return [][]byte{{AudioTagFLACConfig, 'f'}}
	}
	return nil
}
func (e fakeTierEncoder) Encode(pcm []byte) ([][]byte, error) {
	if e.tier.Codec == AudioCodecFLAC {
		return [][]byte{{AudioTagFLAC, 1}}, nil
	}
	return [][]byte{{AudioTagAAC, 1}}, nil
}
func (fakeTierEncoder) Close() {}

func TestAudioQualityPinsATier(t *testing.T) {
	serverSide, clientSide := net.Pipe()
	key := DeriveScreenKey("room", "secret")
	go func() {
		line, err := readLine(serverSide, 1<<20)
		if err != nil {
			return
		}
		request, err := ReadRequest(bytes.NewReader(line))
		if err != nil {
			return
		}
		_ = ServeLive(context.Background(), serverSide, request, LiveServerOptions{
			ScreenKey: key, ControlAllowed: true, Source: newFakeSource(200, 130), Host: &fakeHost{}, Logf: t.Logf,
			Audio:         func() (AudioSource, error) { return fakePCMSource{}, nil },
			AudioEncoders: func(tier AudioTier) (AudioTierEncoder, error) { return fakeTierEncoder{tier}, nil },
		})
		_ = serverSide.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var mu sync.Mutex
	var tags []byte
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, Client: "viewer", Name: "test",
		AudioCodecs: []string{AudioCodecFLAC, AudioCodecAAC},
		OnAudioRecord: func(record []byte) {
			mu.Lock()
			tags = append(tags, record[0])
			mu.Unlock()
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	lastTag := func() byte {
		mu.Lock()
		defer mu.Unlock()
		if len(tags) == 0 {
			return 0
		}
		return tags[len(tags)-1]
	}
	waitTag := func(want byte, why string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); lastTag() != want; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: last record tag %d, want %d", why, lastTag(), want)
			}
		}
	}
	waitTag(AudioTagAAC, "adaptive starts on AAC")
	if err := client.SetAudioQuality(ctx, "lossless"); err != nil {
		t.Fatal(err)
	}
	waitTag(AudioTagFLAC, "after choosing lossless")
	// The old stream may keep going briefly; afterwards only FLAC arrives.
	time.Sleep(audioOverlap + 200*time.Millisecond)
	mu.Lock()
	tags = nil
	mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	for _, tag := range tags {
		if tag != AudioTagFLAC {
			t.Fatalf("pinned lossless but got tag %d", tag)
		}
	}
	mu.Unlock()
	if err := client.SetAudioQuality(ctx, "nonsense"); ErrorCode(err) != "bad_request" {
		t.Fatalf("unknown tier: %v", err)
	}
	if err := client.SetAudioQuality(ctx, AudioQualityAdaptive); err != nil {
		t.Fatal(err)
	}
	if status := client.Status(); status.AudioTier == "" {
		t.Log("status has not been pushed yet")
	}
}
