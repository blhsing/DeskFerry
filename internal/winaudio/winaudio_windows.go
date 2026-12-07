//go:build windows

// Package winaudio captures and plays 16-bit PCM audio through WASAPI: the
// sound a PC is playing (loopback), its microphone, and playback to the
// default output or to a named one (such as VB-CABLE's input). It calls the
// COM interfaces directly, so it needs no cgo. Each stream runs on its own
// OS thread with COM initialized.
package winaudio

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	procCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	procCoUninitialize   = ole32.NewProc("CoUninitialize")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree    = ole32.NewProc("CoTaskMemFree")
	procPropVariantClear = ole32.NewProc("PropVariantClear")
)

func mustGUID(text string) windows.GUID {
	guid, err := windows.GUIDFromString(text)
	if err != nil {
		panic(err)
	}
	return guid
}

var (
	clsidMMDeviceEnumerator = mustGUID("{BCDE0395-E52F-467C-8E3D-C4579291692E}")
	iidIMMDeviceEnumerator  = mustGUID("{A95664D2-9614-4F35-A746-DE8DB63617E6}")
	iidIAudioClient         = mustGUID("{1CB9AD4C-DBFA-4c32-B178-C2F568A703B2}")
	iidIAudioCaptureClient  = mustGUID("{C8ADBD64-E71E-48a0-A4DE-185C395CD317}")
	iidIAudioRenderClient   = mustGUID("{F294ACFC-3146-4483-A7BF-ADDCA7C260E2}")
	pkeyDeviceFriendlyName  = propertyKey{fmtid: mustGUID("{a45c254e-df1c-4efd-8020-67d146a850e0}"), pid: 14}
)

type propertyKey struct {
	fmtid windows.GUID
	pid   uint32
}

const (
	coinitMultithreaded = 0x0
	clsctxAll           = 0x17

	eRender     = 0
	eCapture    = 1
	eConsole    = 0
	stateActive = 0x1

	sharedMode             = 0
	streamFlagsLoopback    = 0x00020000
	streamFlagsAutoConvert = 0x80000000
	streamFlagsSRCQuality  = 0x08000000

	bufferFlagsSilent = 0x2
	waveFormatPCM     = 1
	stgmRead          = 0
)

type comObject struct {
	vtbl *[32]uintptr
}

// call invokes a vtable method; see mfcodec for why out-parameters need
// uintptrescapes.
//
//go:uintptrescapes
func (o *comObject) call(index int, args ...uintptr) uintptr {
	result, _, _ := syscallN(o.vtbl[index], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return result
}

func (o *comObject) release() {
	if o != nil {
		o.call(2)
	}
}

func failed(hr uintptr) bool { return int32(hr) < 0 }

func hrError(op string, hr uintptr) error {
	return fmt.Errorf("%s failed: HRESULT 0x%08X", op, uint32(hr))
}

// Format is 16-bit little-endian PCM.
type Format struct {
	Rate     int
	Channels int
}

// FrameBytes is the size of one sample frame.
func (f Format) FrameBytes() int { return 2 * f.Channels }

type waveFormat struct {
	FormatTag      uint16
	Channels       uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	Size           uint16
}

func (f Format) wave() waveFormat {
	return waveFormat{FormatTag: waveFormatPCM, Channels: uint16(f.Channels), SamplesPerSec: uint32(f.Rate),
		AvgBytesPerSec: uint32(f.Rate * f.FrameBytes()), BlockAlign: uint16(f.FrameBytes()), BitsPerSample: 16}
}

// comThread runs fn on a locked OS thread with COM initialized.
func comThread(fn func()) {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		procCoInitializeEx.Call(0, coinitMultithreaded)
		defer procCoUninitialize.Call()
		fn()
	}()
}

func enumerator() (*comObject, error) {
	var e *comObject
	if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&e))); failed(hr) {
		return nil, hrError("create the audio device enumerator", hr)
	}
	return e, nil
}

func defaultDevice(e *comObject, flow int) (*comObject, error) {
	var device *comObject
	if hr := e.call(4, uintptr(flow), eConsole, uintptr(unsafe.Pointer(&device))); failed(hr) {
		return nil, hrError("GetDefaultAudioEndpoint", hr)
	}
	return device, nil
}

// friendlyName returns an endpoint's name, such as "CABLE Input (VB-Audio
// Virtual Cable)".
func friendlyName(device *comObject) string {
	var store *comObject
	if hr := device.call(4, stgmRead, uintptr(unsafe.Pointer(&store))); failed(hr) {
		return ""
	}
	defer store.release()
	var value [24]byte // PROPVARIANT
	if hr := store.call(5, uintptr(unsafe.Pointer(&pkeyDeviceFriendlyName)), uintptr(unsafe.Pointer(&value[0]))); failed(hr) {
		return ""
	}
	defer procPropVariantClear.Call(uintptr(unsafe.Pointer(&value[0])))
	const vtLPWSTR = 31
	if *(*uint16)(unsafe.Pointer(&value[0])) != vtLPWSTR {
		return ""
	}
	return windows.UTF16PtrToString(*(**uint16)(unsafe.Pointer(&value[8])))
}

// namedDevice returns the active endpoint of flow whose name contains name.
func namedDevice(e *comObject, flow int, name string) (*comObject, string, error) {
	var collection *comObject
	if hr := e.call(3, uintptr(flow), stateActive, uintptr(unsafe.Pointer(&collection))); failed(hr) {
		return nil, "", hrError("EnumAudioEndpoints", hr)
	}
	defer collection.release()
	var count uint32
	collection.call(3, uintptr(unsafe.Pointer(&count)))
	for index := uint32(0); index < count; index++ {
		var device *comObject
		if hr := collection.call(4, uintptr(index), uintptr(unsafe.Pointer(&device))); failed(hr) {
			continue
		}
		if found := friendlyName(device); strings.Contains(strings.ToLower(found), strings.ToLower(name)) {
			return device, found, nil
		}
		device.release()
	}
	return nil, "", fmt.Errorf("no active audio device named %q", name)
}

// Devices lists the active endpoints' names; capture lists microphones,
// otherwise outputs.
func Devices(capture bool) ([]string, error) {
	var names []string
	var err error
	done := make(chan struct{})
	comThread(func() {
		defer close(done)
		e, openErr := enumerator()
		if openErr != nil {
			err = openErr
			return
		}
		defer e.release()
		flow := eRender
		if capture {
			flow = eCapture
		}
		var collection *comObject
		if hr := e.call(3, uintptr(flow), stateActive, uintptr(unsafe.Pointer(&collection))); failed(hr) {
			err = hrError("EnumAudioEndpoints", hr)
			return
		}
		defer collection.release()
		var count uint32
		collection.call(3, uintptr(unsafe.Pointer(&count)))
		for index := uint32(0); index < count; index++ {
			var device *comObject
			if hr := collection.call(4, uintptr(index), uintptr(unsafe.Pointer(&device))); failed(hr) {
				continue
			}
			names = append(names, friendlyName(device))
			device.release()
		}
	})
	<-done
	return names, err
}

// openClient activates and initializes an audio client in shared mode,
// letting Windows convert between format and the device's own format.
func openClient(device *comObject, format Format, flags uint32) (*comObject, uint32, error) {
	var client *comObject
	if hr := device.call(3, uintptr(unsafe.Pointer(&iidIAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&client))); failed(hr) {
		return nil, 0, hrError("activate the audio client", hr)
	}
	wave := format.wave()
	const bufferDuration = 200 * 10_000 // 200 ms in 100 ns units
	if hr := client.call(3, sharedMode, uintptr(flags|streamFlagsAutoConvert|streamFlagsSRCQuality), bufferDuration, 0,
		uintptr(unsafe.Pointer(&wave)), 0); failed(hr) {
		client.release()
		return nil, 0, hrError("initialize the audio client", hr)
	}
	var frames uint32
	client.call(4, uintptr(unsafe.Pointer(&frames)))
	return client, frames, nil
}

// Capture records from the default microphone, or from what the default
// output is playing.
type Capture struct {
	format   Format
	loopback bool
	device   string // part of a microphone's name; empty for the default
}

// NewLoopback captures what the default output plays.
func NewLoopback(format Format) *Capture { return &Capture{format: format, loopback: true} }

// NewMicrophone captures the default microphone.
func NewMicrophone(format Format) *Capture { return &Capture{format: format} }

// Run captures until ctx ends, calling deliver with each chunk of PCM (about
// 10 ms) on the capture thread. Silence from loopback is not delivered.
func (c *Capture) Run(ctx context.Context, deliver func(pcm []byte)) error {
	result := make(chan error, 1)
	comThread(func() { result <- c.run(ctx, deliver) })
	return <-result
}

func (c *Capture) run(ctx context.Context, deliver func(pcm []byte)) error {
	e, err := enumerator()
	if err != nil {
		return err
	}
	defer e.release()
	flow, flags := eCapture, uint32(0)
	if c.loopback {
		flow, flags = eRender, streamFlagsLoopback
	}
	var device *comObject
	if c.device != "" && !c.loopback {
		device, _, err = namedDevice(e, flow, c.device)
	} else {
		device, err = defaultDevice(e, flow)
	}
	if err != nil {
		return err
	}
	defer device.release()
	client, _, err := openClient(device, c.format, flags)
	if err != nil {
		return err
	}
	defer client.release()
	var capture *comObject
	if hr := client.call(14, uintptr(unsafe.Pointer(&iidIAudioCaptureClient)), uintptr(unsafe.Pointer(&capture))); failed(hr) {
		return hrError("GetService(capture)", hr)
	}
	defer capture.release()
	if hr := client.call(10); failed(hr) {
		return hrError("start capture", hr)
	}
	defer client.call(11)
	frameBytes := c.format.FrameBytes()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		for {
			var packet uint32
			if hr := capture.call(5, uintptr(unsafe.Pointer(&packet))); failed(hr) {
				return hrError("GetNextPacketSize", hr)
			}
			if packet == 0 {
				break
			}
			var data uintptr
			var frames, bufferFlags uint32
			if hr := capture.call(3, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&frames)), uintptr(unsafe.Pointer(&bufferFlags)), 0, 0); failed(hr) {
				return hrError("GetBuffer(capture)", hr)
			}
			if frames > 0 && data != 0 && (bufferFlags&bufferFlagsSilent == 0 || !c.loopback) {
				pcm := make([]byte, int(frames)*frameBytes)
				if bufferFlags&bufferFlagsSilent == 0 {
					copy(pcm, unsafe.Slice((*byte)(unsafe.Pointer(data)), len(pcm)))
				}
				deliver(pcm)
			}
			capture.call(4, uintptr(frames))
		}
	}
}

// Player plays PCM to an output with a small jitter buffer: it starts once
// target audio is queued, and drops the oldest audio when more than limit is
// queued, so latency stays bounded when the network bunches packets.
type Player struct {
	format Format
	mu     sync.Mutex
	queue  []byte
	target int
	limit  int
	primed bool
	cancel context.CancelFunc
	done   chan struct{}
	name   string
}

// PlayerOptions configure a Player.
type PlayerOptions struct {
	// Device is part of the output's name; empty plays to the default output.
	Device string
	// Target and Limit bound the jitter buffer (defaults 60 ms and 250 ms).
	Target, Limit time.Duration
}

// NewPlayer opens an output and starts playing whatever Write queues.
func NewPlayer(format Format, options PlayerOptions) (*Player, error) {
	if options.Target <= 0 {
		options.Target = 60 * time.Millisecond
	}
	if options.Limit <= options.Target {
		options.Limit = 250 * time.Millisecond
	}
	bytesPer := func(d time.Duration) int {
		return int(d.Seconds()*float64(format.Rate)) * format.FrameBytes()
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &Player{format: format, target: bytesPer(options.Target), limit: bytesPer(options.Limit), cancel: cancel, done: make(chan struct{})}
	ready := make(chan error, 1)
	comThread(func() {
		defer close(p.done)
		p.run(ctx, options.Device, ready)
	})
	if err := <-ready; err != nil {
		cancel()
		<-p.done
		return nil, err
	}
	return p, nil
}

// Name is the output device's name.
func (p *Player) Name() string { return p.name }

// Write queues PCM for playback.
func (p *Player) Write(pcm []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(p.queue, pcm...)
	if excess := len(p.queue) - p.limit; excess > 0 {
		excess -= excess % p.format.FrameBytes()
		p.queue = append(p.queue[:0], p.queue[excess:]...)
	}
}

// Close stops playback.
func (p *Player) Close() {
	p.cancel()
	<-p.done
}

func (p *Player) run(ctx context.Context, name string, ready chan<- error) {
	e, err := enumerator()
	if err != nil {
		ready <- err
		return
	}
	defer e.release()
	var device *comObject
	if name == "" {
		device, err = defaultDevice(e, eRender)
		if err == nil {
			p.name = friendlyName(device)
		}
	} else {
		device, p.name, err = namedDevice(e, eRender, name)
	}
	if err != nil {
		ready <- err
		return
	}
	defer device.release()
	client, bufferFrames, err := openClient(device, p.format, 0)
	if err != nil {
		ready <- err
		return
	}
	defer client.release()
	var render *comObject
	if hr := client.call(14, uintptr(unsafe.Pointer(&iidIAudioRenderClient)), uintptr(unsafe.Pointer(&render))); failed(hr) {
		ready <- hrError("GetService(render)", hr)
		return
	}
	defer render.release()
	if hr := client.call(10); failed(hr) {
		ready <- hrError("start playback", hr)
		return
	}
	defer client.call(11)
	ready <- nil
	frameBytes := p.format.FrameBytes()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var padding uint32
		if hr := client.call(6, uintptr(unsafe.Pointer(&padding))); failed(hr) {
			return
		}
		free := int(bufferFrames - padding)
		if free <= 0 {
			continue
		}
		p.mu.Lock()
		if !p.primed && len(p.queue) >= p.target {
			p.primed = true
		}
		available := 0
		if p.primed {
			available = len(p.queue) / frameBytes
			if available == 0 {
				p.primed = false // ran dry: wait for the target again
			}
		}
		frames := min(free, available)
		var chunk []byte
		if frames > 0 {
			chunk = append([]byte(nil), p.queue[:frames*frameBytes]...)
			p.queue = append(p.queue[:0], p.queue[frames*frameBytes:]...)
		}
		p.mu.Unlock()
		if frames == 0 {
			continue
		}
		var data uintptr
		if hr := render.call(3, uintptr(frames), uintptr(unsafe.Pointer(&data))); failed(hr) || data == 0 {
			continue
		}
		copy(unsafe.Slice((*byte)(unsafe.Pointer(data)), len(chunk)), chunk)
		render.call(4, uintptr(frames), 0)
	}
}

// ErrNoDevice reports that no matching audio device exists.
var ErrNoDevice = errors.New("audio device not found")

var (
	clsidPolicyConfigClient = mustGUID("{870af99c-171d-4f9e-af0d-e63df40c2bc9}")
	iidIPolicyConfig        = mustGUID("{f8679f50-850a-41cf-9c72-430f290290c8}")
)

// DefaultEndpoints returns the IDs of the default output and microphone
// ("" when there is none).
func DefaultEndpoints() (output, microphone string, err error) {
	done := make(chan struct{})
	comThread(func() {
		defer close(done)
		e, openErr := enumerator()
		if openErr != nil {
			err = openErr
			return
		}
		defer e.release()
		id := func(flow int) string {
			device, err := defaultDevice(e, flow)
			if err != nil {
				return ""
			}
			defer device.release()
			var text *uint16
			if hr := device.call(5, uintptr(unsafe.Pointer(&text))); failed(hr) || text == nil {
				return ""
			}
			defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(text)))
			return windows.UTF16PtrToString(text)
		}
		output, microphone = id(eRender), id(eCapture)
	})
	<-done
	return output, microphone, err
}

// SetDefaultEndpoint makes the endpoint the default for every role, as the
// Sound settings do. It uses Windows' undocumented but long-stable policy
// interface, the one tools such as SoundSwitch use.
func SetDefaultEndpoint(id string) error {
	if id == "" {
		return nil
	}
	var err error
	done := make(chan struct{})
	comThread(func() {
		defer close(done)
		var policy *comObject
		if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidPolicyConfigClient)), 0, clsctxAll,
			uintptr(unsafe.Pointer(&iidIPolicyConfig)), uintptr(unsafe.Pointer(&policy))); failed(hr) {
			err = hrError("create the audio policy client", hr)
			return
		}
		defer policy.release()
		text, convErr := windows.UTF16PtrFromString(id)
		if convErr != nil {
			err = convErr
			return
		}
		for role := 0; role < 3; role++ {
			if hr := policy.call(13, uintptr(unsafe.Pointer(text)), uintptr(role)); failed(hr) {
				err = hrError("SetDefaultEndpoint", hr)
				return
			}
		}
	})
	<-done
	return err
}
