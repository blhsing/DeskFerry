package screenview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"deskferry/internal/buildinfo"
	"deskferry/internal/mfcodec"
)

var (
	user32                   = windows.NewLazySystemDLL("user32.dll")
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procOpenInputDesktop     = user32.NewProc("OpenInputDesktop")
	procSetThreadDesktop     = user32.NewProc("SetThreadDesktop")
	procGetThreadDesktop     = user32.NewProc("GetThreadDesktop")
	procCloseDesktop         = user32.NewProc("CloseDesktop")
	procGetCurrentThreadID   = kernel32.NewProc("GetCurrentThreadId")
	procSetProcessDPIAware   = user32.NewProc("SetProcessDPIAware")
	procSetProcessDPIContext = user32.NewProc("SetProcessDpiAwarenessContext")
)

const (
	desktopReadObjects   = 0x0001
	desktopWriteObjects  = 0x0080
	desktopSwitchDesktop = 0x0100
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2. Capturing with a DPI-unaware
	// helper can combine physical virtual-screen metrics with a DPI-virtualized
	// GDI device context, producing a frame whose unused right side is black.
	perMonitorAwareV2 = ^uintptr(3)
	// An RDP attach/detach, unlock, or input-desktop switch can leave both GDI
	// and Desktop Duplication temporarily unavailable.  A viewer request should
	// ride through that short transition instead of returning an error frame on
	// the first failed sample.
	initialCaptureAttempts = 12
	captureRetryDelay      = 250 * time.Millisecond
	// GetSystemMetrics index that is nonzero inside a Remote Desktop session.
	smRemoteSession = 0x1000
)

type desktopCapturer struct {
	dxgi *dxgiCapturer
}

func (c *desktopCapturer) Close() {
	if c.dxgi != nil {
		c.dxgi.Close()
		c.dxgi = nil
	}
}

func (c *desktopCapturer) Capture() (*image.RGBA, error) {
	if c.dxgi != nil {
		result, dxgiErr := c.dxgi.Capture()
		if dxgiErr == nil {
			return result, nil
		}
		c.Close()
		result, gdiErr := captureDesktopGDI()
		if gdiErr == nil {
			return result, nil
		}
		return c.captureDXGI(gdiErr, fmt.Errorf("existing DirectX desktop capture failed: %w", dxgiErr))
	}
	result, gdiErr := captureDesktopGDI()
	if gdiErr == nil {
		return result, nil
	}
	return c.captureDXGI(gdiErr)
}

func captureWithRetry(capture func() (*image.RGBA, error), attempts int, delay time.Duration) (*image.RGBA, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		result, err := capture()
		if err == nil {
			return result, nil
		}
		lastErr = err
		if attempt < attempts && delay > 0 {
			time.Sleep(delay)
		}
	}
	return nil, fmt.Errorf("capture remained unavailable after %d attempts: %w", attempts, lastErr)
}

func (c *desktopCapturer) captureDXGI(gdiErr error, previousErrors ...error) (*image.RGBA, error) {
	dxgiErrors := append([]error(nil), previousErrors...)
	// A display mode, RDP reconnect, lock/unlock, or input-desktop switch can
	// invalidate a duplication object. Initialize/recreate it once before
	// surfacing the combined GDI/DirectX error to the Home viewer.
	for attempt := 0; attempt < 2; attempt++ {
		replacement, err := newDXGICapturer()
		if err != nil {
			dxgiErrors = append(dxgiErrors, fmt.Errorf("DirectX desktop capture initialization failed: %w", err))
			break
		}
		c.dxgi = replacement
		if result, captureErr := c.dxgi.Capture(); captureErr == nil {
			return result, nil
		} else {
			dxgiErrors = append(dxgiErrors, fmt.Errorf("DirectX desktop capture attempt %d failed: %w", attempt+1, captureErr))
		}
		c.Close()
	}
	return nil, errors.Join(gdiErr, errors.Join(dxgiErrors...))
}

// CaptureDesktop captures the primary Windows display from the interactive
// session in which the process is running. A whole-virtual-desktop capture can
// contain large black secondary-display regions on the lock screen and cannot
// be fitted usefully by Home viewers that show one screen at a time.
func CaptureDesktop() (*image.RGBA, error) {
	capturer := &desktopCapturer{}
	defer capturer.Close()
	return capturer.Capture()
}

func captureDesktopGDI() (*image.RGBA, error) {
	return captureAreaGDI(image.Rect(0, 0, int(win.GetSystemMetrics(win.SM_CXSCREEN)), int(win.GetSystemMetrics(win.SM_CYSCREEN))))
}

// CaptureArea captures area of the virtual screen (any monitor) through GDI.
func CaptureArea(area image.Rectangle) (*image.RGBA, error) { return captureAreaGDI(area) }

// captureAreaGDI captures area (virtual-screen pixels) through GDI.
func captureAreaGDI(area image.Rectangle) (*image.RGBA, error) {
	x := int32(area.Min.X)
	y := int32(area.Min.Y)
	width := int32(area.Dx())
	height := int32(area.Dy())
	if width <= 0 || height <= 0 {
		return nil, errors.New("the interactive desktop is not available")
	}
	var attempts []error
	if screenDC := win.GetDC(0); screenDC != 0 {
		result, err := captureDesktopFromDC(screenDC, x, y, width, height)
		win.ReleaseDC(0, screenDC)
		if err == nil {
			return result, nil
		}
		attempts = append(attempts, fmt.Errorf("screen DC: %w", err))
	} else {
		attempts = append(attempts, windowsLastError("get screen device context"))
	}

	desktopWindow := win.GetDesktopWindow()
	if desktopDC := win.GetDC(desktopWindow); desktopDC != 0 {
		result, err := captureDesktopFromDC(desktopDC, x, y, width, height)
		win.ReleaseDC(desktopWindow, desktopDC)
		if err == nil {
			return result, nil
		}
		attempts = append(attempts, fmt.Errorf("desktop-window DC: %w", err))
	} else {
		attempts = append(attempts, windowsLastError("get desktop-window device context"))
	}

	displayDriver, _ := windows.UTF16PtrFromString("DISPLAY")
	if displayDC := win.CreateDC(displayDriver, nil, nil, nil); displayDC != 0 {
		result, err := captureDesktopFromDC(displayDC, x, y, width, height)
		win.DeleteDC(displayDC)
		if err == nil {
			return result, nil
		}
		attempts = append(attempts, fmt.Errorf("DISPLAY DC: %w", err))
	} else {
		attempts = append(attempts, windowsLastError("create DISPLAY device context"))
	}
	return nil, fmt.Errorf("GDI desktop capture failed: %w", errors.Join(attempts...))
}

func captureDesktopFromDC(screenDC win.HDC, x, y, width, height int32) (*image.RGBA, error) {
	memoryDC := win.CreateCompatibleDC(screenDC)
	if memoryDC == 0 {
		return nil, windowsLastError("create desktop capture context")
	}
	defer win.DeleteDC(memoryDC)
	header := win.BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
		BiWidth:       width,
		BiHeight:      -height,
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	var pixels unsafe.Pointer
	bitmap := win.CreateDIBSection(screenDC, &header, win.DIB_RGB_COLORS, &pixels, 0, 0)
	if bitmap == 0 || pixels == nil {
		return nil, windowsLastError("create desktop capture bitmap")
	}
	defer win.DeleteObject(win.HGDIOBJ(bitmap))
	previous := win.SelectObject(memoryDC, win.HGDIOBJ(bitmap))
	if previous == 0 {
		return nil, windowsLastError("select desktop capture bitmap")
	}
	selected := true
	defer func() {
		if selected {
			win.SelectObject(memoryDC, previous)
		}
	}()
	// CAPTUREBLT includes layered windows, but some RDP display drivers reject
	// it. Retry the same copy without CAPTUREBLT before reporting the desktop as
	// unavailable.
	if !win.BitBlt(memoryDC, 0, 0, width, height, screenDC, x, y, win.SRCCOPY|win.CAPTUREBLT) {
		layeredErr := windows.GetLastError()
		if !win.BitBlt(memoryDC, 0, 0, width, height, screenDC, x, y, win.SRCCOPY) {
			return nil, fmt.Errorf("copy %dx%d desktop pixels at (%d,%d) failed (layered=%v, basic=%v)",
				width, height, x, y, layeredErr, windows.GetLastError())
		}
	}
	// Restore the original object before deleting the capture bitmap.
	if restored := win.SelectObject(memoryDC, previous); restored == 0 {
		return nil, windowsLastError("restore desktop capture bitmap")
	}
	selected = false
	bgra := unsafe.Slice((*byte)(pixels), int(width*height*4))
	result := image.NewRGBA(image.Rect(0, 0, int(width), int(height)))
	for offset := 0; offset < len(bgra); offset += 4 {
		result.Pix[offset] = bgra[offset+2]
		result.Pix[offset+1] = bgra[offset+1]
		result.Pix[offset+2] = bgra[offset]
		result.Pix[offset+3] = 255
	}
	return result, nil
}

func windowsLastError(operation string) error {
	err := windows.GetLastError()
	if err == nil {
		return errors.New(operation + " failed")
	}
	return fmt.Errorf("%s failed: %w", operation, err)
}

// bindThreadToInputDesktop makes capture follow the desktop that is actually
// visible in the selected interactive session. STARTUPINFO.lpDesktop normally
// attaches the helper to winsta0\default, but RDP reconnects, lock/unlock and
// secure-desktop transitions can make another desktop the current input
// desktop before capture starts.
func bindThreadToInputDesktop() (func(), error) {
	threadID, _, _ := procGetCurrentThreadID.Call()
	original, _, _ := procGetThreadDesktop.Call(threadID)
	input, _, openErr := procOpenInputDesktop.Call(0, 0,
		desktopReadObjects|desktopWriteObjects|desktopSwitchDesktop)
	if input == 0 {
		return func() {}, fmt.Errorf("open input desktop: %w", openErr)
	}
	if switched, _, switchErr := procSetThreadDesktop.Call(input); switched == 0 {
		procCloseDesktop.Call(input)
		return func() {}, fmt.Errorf("set capture thread desktop: %w", switchErr)
	}
	return func() {
		if original != 0 {
			procSetThreadDesktop.Call(original)
		}
		procCloseDesktop.Call(input)
	}, nil
}

// HelperPreamble is the first line the Work service writes to the capture
// helper's standard input, before the Home client's request.
type HelperPreamble struct {
	DeskFerryHelper int    `json:"deskferry_helper"`
	ScreenKey       string `json:"screen_key,omitempty"`
	ControlAllowed  bool   `json:"control_allowed,omitempty"`
}

// HelperOptions configures the capture helper process.
type HelperOptions struct {
	// RunBanner shows the Work PC's sharing banner until ctx is done. It is
	// called on its own goroutine.
	RunBanner func(ctx context.Context, states <-chan SessionState, stopControl, stopSharing func())
}

type stdioConn struct {
	io.Reader
	io.Writer
}

// RunCaptureHelper is the interactive-session side of the Work agent screen
// service. Its stdout is reserved for the screen stream.
func RunCaptureHelper(opts HelperOptions) error {
	enablePhysicalDesktopCoordinates()
	first, err := readLine(os.Stdin, maxMetadataSize)
	if err != nil {
		return fmt.Errorf("read screen helper input: %w", err)
	}
	var preamble HelperPreamble
	requestLine := first
	if json.Unmarshal(first, &preamble) == nil && preamble.DeskFerryHelper == 1 {
		if requestLine, err = readLine(os.Stdin, maxMetadataSize); err != nil {
			return fmt.Errorf("read screen request: %w", err)
		}
	}
	request, err := ReadRequest(bytes.NewReader(requestLine))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	states := make(chan SessionState, 32)
	publish := func(state SessionState) {
		select {
		case states <- state:
		default:
		}
	}
	control := make(chan bool, 1)
	// Stop sharing tells a live viewer before the session ends, so it does
	// not reconnect; the legacy stream, and a session that cannot say so in
	// time, are simply cancelled.
	stopSharing := make(chan struct{})
	var stopOnce sync.Once
	bannerDone := make(chan struct{})
	if opts.RunBanner != nil {
		go func() {
			defer close(bannerDone)
			opts.RunBanner(ctx, states,
				func() {
					select {
					case control <- false:
					default:
					}
				},
				func() {
					stopOnce.Do(func() {
						log.Printf("screen sharing stopped from the Work PC banner")
						close(stopSharing)
						time.AfterFunc(5*time.Second, cancel)
					})
				})
		}()
	} else {
		close(bannerDone)
	}
	defer func() {
		publish(SessionState{Ended: true})
		cancel()
		select {
		case <-bannerDone:
		case <-time.After(2 * time.Second):
		}
	}()
	if request.Protocol == ProtocolLive && request.ClientHello != "" && preamble.ScreenKey != "" {
		source := NewLiveSource()
		defer source.Close()
		host := NewLiveHost()
		var mic MicSinkFactory
		if VirtualMicAvailable() {
			mic = VirtualMicSink
		}
		return ServeLive(ctx, stdioConn{Reader: os.Stdin, Writer: os.Stdout}, request, LiveServerOptions{
			ScreenKey:       preamble.ScreenKey,
			ControlAllowed:  preamble.ControlAllowed,
			Version:         buildinfo.Version,
			Source:          source,
			Host:            host,
			OnState:         publish,
			Control:         control,
			StopSharing:     stopSharing,
			VideoEncoder:    mediaFoundationEncoder,
			Audio:           WindowsAudioSource,
			AudioEncoders:   WindowsAudioEncoders,
			Mic:             mic,
			Clipboard:       NewSessionClipboard(WorkClipboardRoot()),
			ClipboardListen: ListenClipboardPipes,
		})
	}
	publish(SessionState{ClientName: request.Name, ClientUser: request.User, ClientKind: request.Client})
	legacyCtx, legacyCancel := context.WithCancel(ctx)
	defer legacyCancel()
	go func() {
		select {
		case <-stopSharing:
			legacyCancel()
		case <-legacyCtx.Done():
		}
	}()
	err = runLegacyCaptureHelper(legacyCtx, request)
	select {
	case <-stopSharing:
		return nil
	default:
		return err
	}
}

func runLegacyCaptureHelper(ctx context.Context, request Request) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restoreDesktop, desktopErr := bindThreadToInputDesktop()
	defer restoreDesktop()
	capturer := &desktopCapturer{}
	defer capturer.Close()
	first, err := captureWithRetry(capturer.Capture, initialCaptureAttempts, captureRetryDelay)
	if err != nil {
		if desktopErr != nil {
			err = errors.Join(fmt.Errorf("bind capture helper to input desktop: %w", desktopErr), err)
		}
		err = explainRemoteSessionCaptureFailure(err)
		_ = WriteFrame(os.Stdout, Frame{Type: FrameError, Error: err.Error()}, nil)
		return err
	}
	frame, payloads, err := EncodeFull(1, first)
	if err != nil {
		return err
	}
	if err := WriteFrame(os.Stdout, frame, payloads); err != nil {
		return err
	}
	if request.Mode == ModeSingle {
		return nil
	}
	previous := first
	ticker := time.NewTicker(time.Duration(request.IntervalMS) * time.Millisecond)
	defer ticker.Stop()
	for sequence := uint64(2); ; sequence++ {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		current, err := captureWithRetry(capturer.Capture, initialCaptureAttempts, captureRetryDelay)
		if err != nil {
			err = explainRemoteSessionCaptureFailure(err)
			_ = WriteFrame(os.Stdout, Frame{Type: FrameError, Seq: sequence, Error: err.Error()}, nil)
			return err
		}
		frame, payloads, err := EncodeDelta(sequence, previous, current, request.TileSize)
		if err != nil {
			_ = WriteFrame(os.Stdout, Frame{Type: FrameError, Seq: sequence, Error: err.Error()}, nil)
			return err
		}
		if err := WriteFrame(os.Stdout, frame, payloads); err != nil {
			return err
		}
		previous = current
	}
}

// explainRemoteSessionCaptureFailure leads a capture error with its usual
// cause when the Work PC's session is itself a Remote Desktop session: a
// minimized Remote Desktop client stops the session from drawing its desktop,
// so GDI and Desktop Duplication both fail. Viewers truncate long errors, so
// the actionable part comes first.
func explainRemoteSessionCaptureFailure(err error) error {
	if win.GetSystemMetrics(smRemoteSession) == 0 {
		return err
	}
	return fmt.Errorf("the Work PC's Remote Desktop session is not drawing its screen, usually because a Remote Desktop window connected to it is minimized; restore that window, or reconnect it from DeskFerry Home 0.13.1 or later, which keeps it drawing while minimized: %w", err)
}

func enablePhysicalDesktopCoordinates() {
	if procSetProcessDPIContext.Find() == nil {
		if ok, _, _ := procSetProcessDPIContext.Call(perMonitorAwareV2); ok != 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		_, _, _ = procSetProcessDPIAware.Call()
	}
}

// mediaFoundationEncoder opens a Media Foundation H.264 encoder, preferring
// hardware.
func mediaFoundationEncoder(width, height, fps, bitrate int) (VideoEncoder, error) {
	encoder, err := mfcodec.NewEncoder(mfcodec.EncoderOptions{Width: width, Height: height, FPS: fps, Bitrate: bitrate})
	if err != nil {
		return nil, err
	}
	return encoder, nil
}

// MediaFoundationDecoder opens a Media Foundation H.264 decoder.
func MediaFoundationDecoder() (VideoDecoder, error) {
	decoder, err := mfcodec.NewDecoder()
	if err != nil {
		return nil, err
	}
	return decoder, nil
}
