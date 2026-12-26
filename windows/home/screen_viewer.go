//go:build windows

package homewindows

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"deskferry/internal/osuser"
	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
	"deskferry/windows/uikit"
)

type screenViewer struct {
	owner *clientApp
	// cfg is the destination the viewer was opened for. The viewer keeps it,
	// so choosing another destination in the main window, which stays usable,
	// does not redirect an open viewer.
	cfg         config
	mw          *walk.MainWindow
	viewport    *walk.ScrollView
	canvas      *walk.CustomWidget
	status      *walk.Label
	stats       *statsLine
	liveButton  *uikit.IconButton
	control     *uikit.IconButton
	cadButton   *uikit.IconButton
	clipSync    *uikit.IconButton
	soundButton *uikit.IconButton
	micButton   *uikit.IconButton
	// privacyButton turns the Work PC's privacy screen on and off;
	// privacyShown is the state the toolbar shows.
	privacyButton *uikit.IconButton
	privacyShown  atomic.Bool
	fullButton    *uikit.IconButton
	// toggles keeps the saved toggles' restore state (screen_toggles.go).
	toggles viewerToggleState
	// titleButtons are the minimize, maximize and close buttons.
	titleButtons   [3]win.HWND
	maximizeButton *uikit.CaptionButton
	// cameraButton takes a screenshot; cameraMenu chooses where it goes.
	cameraButton, cameraMenu *uikit.IconButton
	audio                    viewerAudio
	clip                     viewerClipboard
	zoomBox                  *walk.ComboBox
	minFPSBox                *walk.ComboBox
	qualityBox               *walk.ComboBox
	// displayBox shares every monitor of the Work PC or one; displayIDs
	// are its items' display IDs and displayKey the list they came from.
	displayBox *walk.ComboBox
	displayIDs []string
	displayKey string
	// displayShared and displayEnabled are what the list last showed, so
	// the periodic refresh touches it only when something changed.
	displayShared  string
	displayEnabled bool
	audioPin       string // sound quality: "Adaptive" or a tier name
	minFPS         int
	// Several monitors (screen_monitors.go): mainDisplay is the Work PC
	// monitor the main window shows ("" for the whole picture), views are
	// the other monitor windows, split and mapped say whether they are split
	// windows or full screen across this PC's monitors, and bar is the
	// floating control bar in full screen.
	mainDisplay string
	views       []*monitorView
	split       bool
	// loopHost is the computer name of the Work PC this session shows; the
	// viewer's windows carry it so a capture of this PC can hide them from it.
	loopHost string
	// singleFullscreen: full screen shows the one monitor chosen in
	// Display on the monitor the window was on.
	singleFullscreen bool
	// fullscreenPlaces are full screen's pictures and the monitors they were
	// put on; refitTimers fit them to monitors that changed.
	fullscreenPlaces []fullscreenPlace
	refitTimers      []*time.Timer
	mapped           bool
	bar              *floatingBar
	splitButton      *uikit.IconButton
	gatherButton     *uikit.IconButton
	// match keeps the Work PC's resolutions in step with full screen.
	match        viewerMatch
	restoreShare string // the shared display to go back to after split or full screen

	mu                   sync.Mutex
	cancel               context.CancelFunc
	client               *screenview.LiveClient
	closed               bool
	zoom                 float64
	zoomControlUpdating  bool
	startupSized         bool
	renderWidth          int
	renderHeight         int
	renderSource         image.Rectangle
	gestureStartDistance uint64
	gestureStartZoom     float64
	panActive            bool
	panStart             win.POINT
	panStartX            int
	panStartY            int

	// Framebuffer copy in the BGRA layout GDI draws.
	frameMu sync.Mutex
	// bgra is the pixel memory of frameDIB, a top-down 32-bit DIB section.
	bgra        []byte
	frameDIB    win.HBITMAP
	frameWidth  int
	frameHeight int
	lossless    bool
	legacy      bool

	cursor        screenview.CursorState
	cursorBitmap  win.HBITMAP
	cursorShapeID uint32
	// secureDesktop remembers that the status line shows the lock-screen
	// message, so it can be replaced once the Work PC is back.
	secureDesktop atomic.Bool
	localCursor   win.HCURSOR

	controlling    atomic.Bool
	controlAllowed atomic.Bool
	inputs         chan screenview.InputEvent
	lastMove       time.Time
	pendingMove    *screenview.InputEvent
	keyboardHook   uintptr
	paintPending   atomic.Bool

	framesShown atomic.Int64
	statsFrames int64
	statsBytes  uint64
	statsAt     time.Time
	statusText  string
}

const (
	minScreenZoom = 0.10
	maxScreenZoom = 16.0
	wmGesture     = 0x0119
	gidZoom       = 3
	gfBegin       = 1
	halftone      = 4
	srcCopy       = 0x00CC0020
	acSrcOver     = 0
	acSrcAlpha    = 1
	wmMouseHWheel = 0x020E
	wmXButtonDown = 0x020B
	wmXButtonUp   = 0x020C
	wmKeyboardLL  = 13
	llkhfUp       = 0x80
	llkhfExtended = 0x01
	llkhfInjected = 0x10
	wmSetCursor   = 0x0020
	wmKillFocus   = 0x0008
	wmActivateApp = 0x001C
	moveInterval  = 8 * time.Millisecond
)

var (
	user32ScreenViewer     = windows.NewLazySystemDLL("user32.dll")
	gdi32ScreenViewer      = windows.NewLazySystemDLL("gdi32.dll")
	msimg32ScreenViewer    = windows.NewLazySystemDLL("msimg32.dll")
	kernel32ScreenViewer   = windows.NewLazySystemDLL("kernel32.dll")
	getGestureInfoScreen   = user32ScreenViewer.NewProc("GetGestureInfo")
	closeGestureInfoScreen = user32ScreenViewer.NewProc("CloseGestureInfoHandle")
	setGestureConfigScreen = user32ScreenViewer.NewProc("SetGestureConfig")
	setStretchModeScreen   = gdi32ScreenViewer.NewProc("SetStretchBltMode")
	setBrushOrgScreen      = gdi32ScreenViewer.NewProc("SetBrushOrgEx")
	alphaBlendScreen       = msimg32ScreenViewer.NewProc("AlphaBlend")
	createIconIndirect     = user32ScreenViewer.NewProc("CreateIconIndirect")
	destroyCursorScreen    = user32ScreenViewer.NewProc("DestroyCursor")
	setWindowsHookScreen   = user32ScreenViewer.NewProc("SetWindowsHookExW")
	unhookScreen           = user32ScreenViewer.NewProc("UnhookWindowsHookEx")
	callNextHookScreen     = user32ScreenViewer.NewProc("CallNextHookEx")
	getModuleHandleScreen  = kernel32ScreenViewer.NewProc("GetModuleHandleW")

	// Only one viewer can own the keyboard hook at a time.
	activeHookViewer atomic.Pointer[screenViewer]
	keyboardHookProc uintptr
)

type screenGesturePoint struct {
	X int16
	Y int16
}

type screenGestureInfo struct {
	Size       uint32
	Flags      uint32
	ID         uint32
	Target     uintptr
	Location   screenGesturePoint
	InstanceID uint32
	SequenceID uint32
	Arguments  uint64
	ExtraSize  uint32
}

type screenGestureConfig struct {
	ID    uint32
	Want  uint32
	Block uint32
}

type screenCanvasWidget struct {
	*walk.CustomWidget
	viewer *screenViewer
}

func (w *screenCanvasWidget) WndProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	if w.viewer.controlling.Load() {
		if handled, result := w.viewer.handleControlMessage(hwnd, msg, wParam, lParam); handled {
			return result
		}
	} else {
		if isFullscreenShortcut(msg, wParam) {
			w.viewer.onUI(w.viewer.toggleFullscreen)
			return 0
		}
		if w.viewer.handlePanMessage(hwnd, msg, wParam) {
			return 0
		}
		if w.viewer.handleZoomMessage(msg, wParam, lParam) {
			return 0
		}
	}
	return w.CustomWidget.WndProc(hwnd, msg, wParam, lParam)
}

type screenZoomScrollView struct {
	*walk.ScrollView
	viewer *screenViewer
}

func (w *screenZoomScrollView) WndProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	if !w.viewer.controlling.Load() && w.viewer.handleZoomMessage(msg, wParam, lParam) {
		return 0
	}
	return w.ScrollView.WndProc(hwnd, msg, wParam, lParam)
}

func (a *clientApp) openScreenViewer() {
	if err := a.saveFromUI(false); err != nil {
		a.showError(err)
		return
	}
	cfg := a.currentConfig()
	if cfg.roomProof() == "" {
		a.showError(errors.New("save a room password for this destination before viewing its screen"))
		return
	}
	key := strings.ToLower(cfg.SelectedDestination)
	if open, ok := a.viewers[key]; ok && open.mw != nil {
		// One viewer per destination: bring the open one forward.
		if win.IsIconic(open.mw.Handle()) {
			win.ShowWindow(open.mw.Handle(), win.SW_RESTORE)
		}
		open.activateWindow()
		return
	}
	viewer := &screenViewer{owner: a, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	title := "DeskFerry Screen Viewer - " + cfg.SelectedDestination
	if err := viewer.createWindow(title); err != nil {
		a.showError(err)
		return
	}
	if a.viewers == nil {
		a.viewers = make(map[string]*screenViewer)
	}
	a.viewers[key] = viewer
	viewer.mw.Closing().Attach(func(_ *bool, _ walk.CloseReason) {
		if a.viewers[key] == viewer {
			delete(a.viewers, key)
		}
	})
	viewer.mw.Show()
	win.ShowWindow(viewer.mw.Handle(), win.SW_MAXIMIZE)
	viewer.activateWindow()
	viewer.start()
}

// createWindow builds the viewer window with its dark toolbar strip.
// The viewer is an independent top-level window with its own taskbar button.
// It used to be owned by the main window, so minimizing and restoring
// DeskFerry hid it and brought it back un-maximized.
func (v *screenViewer) createWindow(title string) error {
	toolbarLabel := func(text string) Widget {
		return Label{Text: text, Font: uikit.CaptionFont(), TextColor: uikit.ColorDarkTextSecondary, Alignment: AlignHNearVCenter}
	}
	// A tool is an icon button. updateControlButtons gives the ones that
	// change with the session their icon, name and tooltip.
	tool := func(assign **uikit.IconButton, icon uikit.Icon, name, tooltip string, onClicked walk.EventHandler) Widget {
		return uikit.ToolbarButton{AssignTo: assign, Icon: icon, Name: name, ToolTipText: tooltip, OnClicked: onClicked}
	}
	gap := func() Widget {
		return HSpacer{Size: uikit.Space4, MinSize: Size{Width: uikit.Space4}, MaxSize: Size{Width: uikit.Space4}}
	}
	var statsWidget *walk.CustomWidget
	var titleStrip *walk.Composite
	var minimizeButton, maximizeButton, closeButton *uikit.CaptionButton
	window := MainWindow{
		AssignTo:   &v.mw,
		Title:      title,
		Icon:       appIcon(),
		Font:       uikit.BodyFont(),
		Background: SolidColorBrush{Color: uikit.ColorDarkBg},
		MinSize:    Size{Width: 720, Height: 500},
		Size:       Size{Width: 1100, Height: 760},
		Layout:     VBox{MarginsZero: true, Spacing: 0},
		Children: []Widget{
			// The controls are the window's title bar (InstallTitleBar): its
			// empty parts drag the window, and it ends with the window buttons.
			Composite{
				AssignTo:   &titleStrip,
				Background: SolidColorBrush{Color: uikit.ColorDarkSurface},
				Layout:     HBox{MarginsZero: true, Spacing: 0},
				Children: []Widget{
					Composite{
						Background: SolidColorBrush{Color: uikit.ColorDarkSurface},
						Layout:     HBox{Margins: Margins{Left: uikit.Space12, Top: uikit.Space4, Right: uikit.Space12, Bottom: uikit.Space4}, Spacing: uikit.Space4},
						Children: []Widget{
							uikit.AppMark{Size: 20},
							// Session.
							uikit.ToolbarDivider{},
							tool(&v.liveButton, uikit.IconStop, "Stop", "", v.toggleLive),
							// Control and input.
							uikit.ToolbarDivider{},
							tool(&v.control, uikit.IconPointer, "Take control", "", v.toggleControl),
							tool(&v.cadButton, uikit.IconKeyboard, "Send Ctrl+Alt+Del", "", v.sendSAS),
							tool(&v.clipSync, uikit.IconClipboardSync, "Sync clipboard", "", v.toggleClipboardSync),
							// Media.
							uikit.ToolbarDivider{},
							tool(&v.soundButton, uikit.IconSpeaker, "Sound", "", v.toggleSound),
							tool(&v.micButton, uikit.IconMicrophoneOff, "Microphone", "", v.toggleMic),
							tool(&v.privacyButton, uikit.IconPrivacyOff, "Privacy screen", "", v.togglePrivacy),
							// View.
							uikit.ToolbarDivider{},
							toolbarLabel("Zoom"),
							ComboBox{
								AssignTo:              &v.zoomBox,
								Editable:              true,
								Model:                 zoomChoices,
								CurrentIndex:          0,
								Alignment:             AlignHNearVCenter,
								ToolTipText:           "Zoom: Auto Fit, or 10% to 1600%. The mouse wheel also zooms while you are not in control.",
								OnCurrentIndexChanged: v.applyZoomSelection,
								OnEditingFinished:     v.applyZoomSelection,
							},
							gap(),
							toolbarLabel("Display"),
							ComboBox{
								AssignTo:              &v.displayBox,
								Model:                 []string{displayAllLabel},
								Enabled:               false,
								Alignment:             AlignHNearVCenter,
								ToolTipText:           "Which of the Work PC's monitors to show: all of them, arranged as in its display settings, or one",
								OnCurrentIndexChanged: v.applyDisplaySelection,
							},
							gap(),
							toolbarLabel("Min fps"),
							ComboBox{
								AssignTo:              &v.minFPSBox,
								Editable:              true,
								Model:                 minFPSChoices,
								Alignment:             AlignHNearVCenter,
								ToolTipText:           "Lowest frame rate before the Work PC compresses changing areas; 0 sends everything losslessly",
								OnCurrentIndexChanged: v.applyMinFPSSelection,
								OnEditingFinished:     v.applyMinFPSSelection,
							},
							gap(),
							toolbarLabel("Sound"),
							ComboBox{
								AssignTo:              &v.qualityBox,
								Editable:              true,
								Model:                 soundQualityChoices(),
								Alignment:             AlignHNearVCenter,
								ToolTipText:           "Sound quality: Adaptive follows the connection, from lossless down to AAC 32k mono; any other choice keeps that quality",
								OnCurrentIndexChanged: v.applySoundQuality,
								OnEditingFinished:     v.applySoundQuality,
							},
							gap(),
							tool(&v.splitButton, uikit.IconSplit, "Split monitors", "", v.toggleSplit),
							tool(&v.gatherButton, uikit.IconGather, "Gather windows", "", func() { v.gatherWindows(v.gatherButton) }),
							tool(nil, uikit.IconMonitors, "Monitors", toolbarTip("Monitors", "Choose what each of this PC's monitors shows in full screen.", ""), v.showMonitorDialog),
							tool(&v.fullButton, uikit.IconFullScreen, "Full screen", "", v.toggleFullscreen),
							tool(&v.cameraButton, uikit.IconCamera, "Save screenshot as PNG", "", v.takeScreenshot),
							uikit.ToolbarButton{AssignTo: &v.cameraMenu, Icon: uikit.IconChevronDown, Name: "Where screenshots go", Narrow: true,
								ToolTipText: toolbarTip("Where screenshots go", "Copy them to the clipboard, or save them as PNG files.", ""),
								OnClicked:   func() { v.showScreenshotMenu(v.cameraMenu) }},
							// Always some room to drag the window by.
							HSpacer{MinSize: Size{Width: 48}},
						},
					},
					uikit.CaptionButtons{Minimize: &minimizeButton, Maximize: &maximizeButton, Close: &closeButton},
				},
			},
			ScrollView{
				AssignTo:      &v.viewport,
				StretchFactor: 1,
				Background:    SolidColorBrush{Color: walk.RGB(0, 0, 0)},
				// layoutScreen sets the margins that centre a smaller picture.
				Layout:        Grid{MarginsZero: true},
				OnSizeChanged: v.layoutScreen,
				Children: []Widget{
					CustomWidget{
						AssignTo:            &v.canvas,
						Alignment:           AlignHCenterVCenter,
						Background:          SolidColorBrush{Color: walk.RGB(0, 0, 0)},
						MinSize:             Size{Width: 1, Height: 1},
						PaintPixels:         v.paintScreen,
						InvalidatesOnResize: true,
						ClearsBackground:    false,
					},
				},
			},
			Composite{
				Background: SolidColorBrush{Color: uikit.ColorDarkSurfaceSubtle},
				// One line: the drawn figures would otherwise let the bar grow.
				MaxSize: Size{Height: 16 + 2*uikit.Space4},
				Layout:  HBox{Margins: Margins{Left: uikit.Space12, Top: uikit.Space4, Right: uikit.Space12, Bottom: uikit.Space4}},
				Children: []Widget{
					Label{AssignTo: &v.status, Text: "Connecting to the Work screen service...", Font: uikit.CaptionFont(), TextColor: uikit.ColorDarkTextMuted, EllipsisMode: EllipsisEnd},
					// Drawn, not a Label: a label's new width lays the whole
					// window out again every second, repositioning the toolbar.
					CustomWidget{
						AssignTo:      &statsWidget,
						StretchFactor: 1,
						MinSize:       Size{Height: 16},
						MaxSize:       Size{Height: 16},
						PaintPixels:   func(canvas *walk.Canvas, _ walk.Rectangle) error { return v.stats.paint(canvas) },
					},
				},
			},
		},
	}
	if err := window.Create(); err != nil {
		return err
	}
	v.stats = &statsLine{widget: statsWidget}
	uikit.InstallTitleBar(v.mw, titleStrip, minimizeButton, maximizeButton, closeButton)
	v.followDisplayChanges()
	v.titleButtons = [3]win.HWND{minimizeButton.Handle(), maximizeButton.Handle(), closeButton.Handle()}
	v.maximizeButton = maximizeButton
	uikit.ResizeWindow(v.mw, 1100, 760)
	// The drop-downs are exactly as wide as their widest value; the extra
	// texts are the widest ones the viewer itself writes into them.
	uikit.FitComboBox(v.zoomBox, widestZoomText)
	uikit.FitComboBox(v.minFPSBox, strconv.Itoa(screenview.MaxMinFPS))
	uikit.FitComboBox(v.qualityBox, "")
	uikit.FitComboBox(v.displayBox, displayAllLabel)
	_ = v.displayBox.SetCurrentIndex(0)
	v.showSoundQuality()
	canvas := &screenCanvasWidget{CustomWidget: v.canvas, viewer: v}
	if err := walk.InitWrapperWindow(canvas); err != nil {
		v.mw.Dispose()
		return err
	}
	zoomViewport := &screenZoomScrollView{ScrollView: v.viewport, viewer: v}
	if err := walk.InitWrapperWindow(zoomViewport); err != nil {
		v.mw.Dispose()
		return err
	}
	enableScreenZoomGesture(v.canvas.Handle())
	enableScreenZoomGesture(v.viewport.Handle())
	v.minFPS = loadViewerMinFPS(v.cfg.SelectedDestination)
	v.showMinFPS()
	v.restoreWindowToggles()
	v.showCameraTips()
	v.updateControlButtons()
	go v.inputSender()
	v.mw.Closing().Attach(func(_ *bool, _ walk.CloseReason) {
		v.closeBar()
		// A window must lose its tag before it closes.
		v.tagViewerWindows("")
		v.closeViews()
		v.mu.Lock()
		v.closed = true
		cancel := v.cancel
		v.cancel = nil
		client := v.client
		v.mu.Unlock()
		v.setControlling(false)
		if cancel != nil {
			cancel()
		}
		if client != nil {
			_ = client.Close()
		}
		close(v.inputs)
		v.releaseCursorResources()
		v.frameMu.Lock()
		if v.frameDIB != 0 {
			win.DeleteObject(win.HGDIOBJ(v.frameDIB))
			v.frameDIB, v.bgra = 0, nil
		}
		v.frameMu.Unlock()
	})
	return nil
}

func enableScreenZoomGesture(hwnd win.HWND) {
	config := screenGestureConfig{ID: gidZoom, Want: 1}
	_, _, _ = setGestureConfigScreen.Call(uintptr(hwnd), 0, 1, uintptr(unsafe.Pointer(&config)), unsafe.Sizeof(config))
}

func (v *screenViewer) liveClient() *screenview.LiveClient {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.client
}

// start opens the screen session: live and encrypted when a screen key is
// saved, otherwise the read-only legacy stream.
func (v *screenViewer) start() {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	if v.cancel != nil {
		v.cancel()
	}
	if v.client != nil {
		_ = v.client.Close()
		v.client = nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.cancel = cancel
	v.mu.Unlock()
	v.setStatus("Connecting to the Work screen service...")
	v.onUI(v.updateControlButtons)
	go v.run(ctx)
}

// run keeps a screen session open until the user stops it: when a session
// drops on its own (a proxy or the relay cut the connection), it reconnects
// with a growing delay. When the person at the Work PC stops sharing, it
// stops instead.
func (v *screenViewer) run(ctx context.Context) {
	attempt := 0
	reconnecting := false
	for {
		started := time.Now()
		established, reason, endedByWork := v.runSession(ctx, reconnecting)
		if ctx.Err() != nil {
			return
		}
		if endedByWork {
			v.mu.Lock()
			cancel := v.cancel
			v.cancel = nil
			v.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			v.owner.appendLog("Screen session ended: %s.", reason)
			v.setStatus(screenEndedStatus(reason))
			v.onUI(v.updateControlButtons)
			return
		}
		if !established && !reconnecting {
			// The first connection failed; runSession reported why. This run
			// is still the current one (a newer Start would have cancelled
			// ctx), so mark the viewer as not running.
			v.mu.Lock()
			cancel := v.cancel
			v.cancel = nil
			v.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			v.onUI(v.updateControlButtons)
			return
		}
		if established && time.Since(started) > time.Minute {
			attempt = 0
		}
		delay := screenReconnectDelay(attempt)
		attempt++
		reconnecting = true
		v.owner.appendLog("Screen session ended: %s; reconnecting in %s.", reason, delay)
		v.setStatus(fmt.Sprintf("Connection lost (%s); reconnecting in %d s... Select Stop to stop.", reason, int(delay.Seconds())))
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		v.setStatus("Reconnecting to the Work screen service...")
	}
}

// screenEndedStatus is the status line after the Work PC ended the session.
func screenEndedStatus(reason string) string {
	return "Stopped: " + reason + ". Select Start to view it again."
}

// screenReconnectDelay returns the wait before reconnect attempt n: 2, 4, 8,
// 16, then 30 seconds.
func screenReconnectDelay(attempt int) time.Duration {
	if attempt >= 4 {
		return 30 * time.Second
	}
	return 2 * time.Second << attempt
}

// runSession opens one screen session and returns when it ends: whether it
// was established, why it ended, and whether the Work PC ended it on purpose.
func (v *screenViewer) runSession(ctx context.Context, reconnecting bool) (bool, string, bool) {
	cfg := v.cfg
	var conn net.Conn
	var route relayConnectionRoute
	waited := false
	err := tunnel.DialWithRetryAfter(ctx, func() (err error) {
		conn, route, err = dialRelayService(ctx, cfg, tunnel.ServiceScreen)
		return err
	}, func(text string, seconds int) {
		if !waited {
			waited = true
			v.owner.appendLog("Screen session waiting %d s: %s.", seconds, text)
		}
		v.setStatus(fmt.Sprintf("%s; connecting in %d s... Select Stop to stop.", text, seconds))
	})
	if err != nil {
		if ctx.Err() == nil && !reconnecting {
			v.setStatus("Screen connection failed: " + tunnel.RejectionText(err))
		}
		return false, err.Error(), false
	}
	v.owner.appendLog("Screen connection selected relay=%s proxy=%s protocol=%s relay_protocol=%s.", route.RelayAddr, route.Proxy, route.Protocol, route.RelayProtocol)
	v.setStatus(fmt.Sprintf("Connected through %s via %s (%s); waiting for the Work PC...", route.RelayAddr, route.Proxy, route.Protocol))
	hostname, _ := os.Hostname()
	minFPS := v.minFPS
	client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{
		ScreenKey:    cfg.screenKey(),
		MinFPS:       &minFPS,
		VideoDecoder: screenview.MediaFoundationDecoder,
		Client:       "viewer",
		Name:         hostname,
		User:         osuser.DisplayName(),
		OnFrame:      v.onFrame,
		OnStatus:     v.onStatus,
		OnCursor:     v.onCursor,
		OnAudio:      v.onAudio,
		// Adaptive audio: the Work PC picks among these as the link allows.
		AudioCodecs:   viewerAudioCodecs,
		OnAudioRecord: v.onAudioRecord,
		OnClipboard:   v.onClipboard,
		// Clipboard sync runs on its own relay connection.
		DialClipboard:     v.dialClipboard,
		ClipboardFilesDir: newClipboardFilesDir,
		OnClipboardEvent:  v.onClipboardEvent,
	})
	if err != nil {
		_ = conn.Close()
		if ctx.Err() == nil && !reconnecting {
			v.setStatus("Screen session failed: " + err.Error())
		}
		return false, err.Error(), false
	}
	v.mu.Lock()
	if v.closed || ctx.Err() != nil {
		v.mu.Unlock()
		_ = client.Close()
		return false, "stopped", false
	}
	v.client = client
	v.mu.Unlock()
	v.frameMu.Lock()
	v.legacy = client.Legacy()
	v.frameMu.Unlock()
	// Frames that arrived before the client was stored were not copied.
	v.onFrame(screenview.FrameUpdate{Dirty: []image.Rectangle{image.Rect(0, 0, 1<<15, 1<<15)}})
	switch {
	case client.Legacy():
		v.controlAllowed.Store(false)
		v.setStatus("Read-only view: the Work PC runs an older DeskFerry without live view and control.")
	default:
		v.controlAllowed.Store(client.Hello().ControlAllowed)
		if client.Hello().ControlAllowed {
			v.setStatus("Live. Select Take control to use the Work PC's mouse and keyboard.")
		} else {
			v.setStatus("Live, view only: remote control is turned off in the Work PC's DeskFerry Work Services settings.")
		}
	}
	v.onUI(v.updateControlButtons)
	go v.applySoundSetting(client)
	go v.sendSoundQuality(client)
	go v.startDisplays(client)
	go v.applyAutoCopySetting(client)
	go v.restoreSessionToggles(client)
	// Tag the windows with the Work PC's name for this session.
	host := client.Hello().Host
	v.onUI(func() { v.tagViewerWindows(host) })
	defer v.onUI(func() { v.tagViewerWindows("") })
	// sessionCtx ends with this session, whichever side ends it.
	sessionCtx, sessionCancel := context.WithCancel(ctx)
	defer sessionCancel()
	go v.watchLocalClipboard(sessionCtx, client)
	// The sound output and microphone belong to this session.
	defer v.closeAudioOutput()
	defer v.stopMic(false)
	v.statsAt = time.Now()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = client.Close()
			return true, "stopped", false
		case <-client.Done():
			reason := "the connection closed"
			err := client.Err()
			if err != nil {
				reason = err.Error()
			}
			// Forget the ended session, so the controls stop offering it and
			// Start/Stop act on what is really running.
			v.mu.Lock()
			if v.client == client {
				v.client = nil
			}
			v.mu.Unlock()
			v.setControlling(false)
			v.onUI(func() {
				_ = v.stats.SetText("")
				v.updateControlButtons()
			})
			return true, reason, screenview.EndedByWorkPC(err)
		case now := <-ticker.C:
			v.updateStats(client, now)
			v.refreshDisplays(client)
			v.followPrivacy(client)
		}
	}
}

func (v *screenViewer) updateStats(client *screenview.LiveClient, now time.Time) {
	frames := v.framesShown.Load()
	received := client.BytesReceived()
	elapsed := now.Sub(v.statsAt).Seconds()
	if elapsed <= 0 {
		return
	}
	fps := float64(frames-v.statsFrames) / elapsed
	mbps := float64(received-v.statsBytes) * 8 / elapsed / 1e6
	v.statsFrames, v.statsBytes, v.statsAt = frames, received, now
	v.frameMu.Lock()
	lossless, legacy, width, height := v.lossless, v.legacy, v.frameWidth, v.frameHeight
	v.frameMu.Unlock()
	quality := "lossy"
	if lossless {
		quality = "lossless"
	}
	mode := "Live"
	if legacy {
		mode = "Read-only"
	}
	if compression := client.Status().Compression; compression != "" && compression != "full quality" && !legacy {
		quality = compression
	}
	text := fmt.Sprintf("%s · %dx%d · %.0f fps · %.2f Mbit/s · %s", mode, width, height, fps, mbps, quality)
	if tier := client.Status().AudioTier; tier != "" && v.soundOn() {
		text += " · sound " + tier
	}
	v.onUI(func() { _ = v.stats.SetText(text) })
}

// statsLine shows the session's figures at the right of the status bar. It
// repaints itself on a change instead of asking for a new layout.
type statsLine struct {
	widget *walk.CustomWidget
	text   string
}

func (s *statsLine) SetText(text string) error {
	if s == nil || s.widget == nil || text == s.text {
		return nil
	}
	s.text = text
	// No erase: paint fills the background itself, so the text never blinks.
	win.InvalidateRect(s.widget.Handle(), nil, false)
	return nil
}

func (s *statsLine) Text() string { return s.text }

func (s *statsLine) Handle() win.HWND { return s.widget.Handle() }

func (s *statsLine) paint(canvas *walk.Canvas) error {
	if s == nil {
		return nil
	}
	bounds := s.widget.ClientBoundsPixels()
	brush, err := walk.NewSolidColorBrush(uikit.ColorDarkSurfaceSubtle)
	if err != nil {
		return err
	}
	defer brush.Dispose()
	if err := canvas.FillRectanglePixels(brush, bounds); err != nil {
		return err
	}
	if s.text == "" {
		return nil
	}
	// The shared caption font, never disposed: disposing it deleted the
	// font of every caption label and the status line, which Windows then
	// drew in its bold system font, too big for their boxes.
	return canvas.DrawTextPixels(s.text, uikit.WalkFont(uikit.CaptionFont()), uikit.ColorDarkTextMuted, bounds, walk.TextRight|walk.TextVCenter|walk.TextSingleLine|walk.TextEndEllipsis)
}

// onFrame copies the dirty rectangles into the GDI buffer.
func (v *screenViewer) onFrame(update screenview.FrameUpdate) {
	client := v.liveClient()
	if client == nil {
		// The first frame can arrive before StartLive returns; it is drawn
		// with the next one or on resize.
		return
	}
	resized := false
	client.WithFramebuffer(func(fb *image.RGBA, _ uint64, lossless bool) {
		if fb == nil {
			return
		}
		width, height := fb.Bounds().Dx(), fb.Bounds().Dy()
		v.frameMu.Lock()
		defer v.frameMu.Unlock()
		dirty := update.Dirty
		if v.frameWidth != width || v.frameHeight != height || v.bgra == nil {
			if v.frameDIB != 0 {
				win.DeleteObject(win.HGDIOBJ(v.frameDIB))
				v.frameDIB, v.bgra = 0, nil
			}
			v.frameDIB, v.bgra = createFrameDIB(width, height)
			if v.frameDIB == 0 {
				return
			}
			v.frameWidth, v.frameHeight = width, height
			dirty = []image.Rectangle{fb.Bounds()}
			resized = true
		}
		v.lossless = lossless
		for _, rect := range dirty {
			rect = rect.Intersect(fb.Bounds())
			for y := rect.Min.Y; y < rect.Max.Y; y++ {
				src := fb.Pix[fb.PixOffset(rect.Min.X, y):]
				dst := v.bgra[(y*width+rect.Min.X)*4:]
				for x := 0; x < rect.Dx()*4; x += 4 {
					dst[x], dst[x+1], dst[x+2], dst[x+3] = src[x+2], src[x+1], src[x], 255
				}
			}
		}
	})
	v.framesShown.Add(1)
	if !v.paintPending.CompareAndSwap(false, true) && !resized {
		return
	}
	v.onUI(func() {
		v.paintPending.Store(false)
		v.frameMu.Lock()
		width, height := v.frameWidth, v.frameHeight
		v.frameMu.Unlock()
		v.sizeWindowForFirstFrame(width, height)
		v.layoutScreen()
		if v.canvas != nil {
			win.InvalidateRect(v.canvas.Handle(), nil, false)
		}
		v.invalidateViews()
	})
}

func (v *screenViewer) onStatus(status screenview.Status) {
	v.controlAllowed.Store(status.ControlAllowed)
	if !status.ControlActive && v.controlling.Load() {
		// The person at the Work PC stopped control from the banner.
		v.setControlling(false)
		v.setStatus("Control was stopped on the Work PC. Viewing continues.")
	}
	if status.Locked {
		v.setStatus("The Work PC shows its lock screen or another secure desktop (" + status.Desktop + ").")
	} else if v.secureDesktop.Swap(false) {
		// Back on the normal desktop: replace the lock-screen message.
		v.setStatus("Live. The Work PC is back on its desktop.")
	}
	if status.Locked {
		v.secureDesktop.Store(true)
	}
	v.onUI(v.updateControlButtons)
}

func (v *screenViewer) onCursor(cursor screenview.CursorState) {
	v.frameMu.Lock()
	previous := v.cursor
	v.cursor = cursor
	v.frameMu.Unlock()
	if previous.X == cursor.X && previous.Y == cursor.Y && previous.ShapeID == cursor.ShapeID && previous.Visible == cursor.Visible {
		return
	}
	v.onUI(func() {
		v.updateCursorResources(cursor)
		if v.canvas != nil && !v.controlling.Load() {
			win.InvalidateRect(v.canvas.Handle(), nil, false)
		}
		v.invalidateViews()
	})
}

func (v *screenViewer) onUI(fn func()) {
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	if closed || v.mw == nil {
		return
	}
	v.mw.Synchronize(func() {
		v.mu.Lock()
		closed := v.closed
		v.mu.Unlock()
		if !closed {
			fn()
		}
	})
}

func (v *screenViewer) setStatus(text string) {
	v.mu.Lock()
	v.statusText = text
	v.mu.Unlock()
	v.onUI(func() { _ = v.status.SetText(text) })
}

func (v *screenViewer) toggleLive() {
	// A session, or reconnecting to one, is running while its context is.
	v.mu.Lock()
	running := v.cancel != nil
	v.mu.Unlock()
	if running {
		v.stop()
		return
	}
	v.start()
}

func (v *screenViewer) stop() {
	v.setControlling(false)
	v.mu.Lock()
	cancel := v.cancel
	v.cancel = nil
	client := v.client
	v.client = nil
	v.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if client != nil {
		_ = client.Close()
	}
	_ = v.stats.SetText("")
	v.updateControlButtons()
	v.setStatus("Screen stopped. Select Start to view the Work PC again.")
}

func (v *screenViewer) toggleControl() {
	v.setControlling(!v.controlling.Load())
	on := v.controlling.Load()
	v.saveToggle(func(t *viewerToggles) { t.Control = boolOf(on) })
}

// setControlling turns control on or off on the Work PC and locally.
func (v *screenViewer) setControlling(enable bool) {
	client := v.liveClient()
	if enable {
		if client == nil || client.Legacy() || !v.controlAllowed.Load() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := client.SetControl(ctx, true, false)
		cancel()
		if err != nil {
			v.setStatus("Could not take control: " + err.Error())
			return
		}
		v.controlling.Store(true)
		v.syncMatch()
		v.onUI(func() {
			v.installKeyboardHook()
			if v.canvas != nil {
				v.focusCanvas()
			}
			v.updateControlButtons()
		})
		v.setStatus("Controlling the Work PC. Press Ctrl+Alt+Shift+C or select Release control to stop.")
		return
	}
	if !v.controlling.Swap(false) {
		return
	}
	// The Work PC ends the microphone and matched resolutions together with
	// control.
	v.forgetMatch()
	v.stopMic(false)
	v.queueInput(screenview.InputEvent{T: "release_all"})
	if client != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = client.SetControl(ctx, false, false)
		}()
	}
	v.onUI(func() {
		v.removeKeyboardHook()
		v.updateControlButtons()
		if v.canvas != nil {
			win.InvalidateRect(v.canvas.Handle(), nil, false)
		}
	})
	v.setStatus("Viewing only. Select Take control to use the Work PC's mouse and keyboard.")
}

func (v *screenViewer) queueInput(event screenview.InputEvent) {
	defer func() { _ = recover() }() // the channel closes with the window
	select {
	case v.inputs <- event:
	default:
	}
}

// inputSender batches queued input into commands, keeping the UI thread and
// the keyboard hook free of network writes.
func (v *screenViewer) inputSender() {
	for event := range v.inputs {
		batch := []screenview.InputEvent{event}
	collect:
		for len(batch) < 64 {
			select {
			case next, ok := <-v.inputs:
				if !ok {
					break collect
				}
				batch = append(batch, next)
			default:
				break collect
			}
		}
		if client := v.liveClient(); client != nil && !client.Legacy() {
			_ = client.SendInput(batch...)
		}
	}
}

func (v *screenViewer) sendSAS() {
	client := v.liveClient()
	if client == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := client.Call(ctx, screenview.Command{Cmd: "sas"}); err != nil {
			v.setStatus("Ctrl+Alt+Del failed: " + err.Error())
		}
	}()
}

// canvasToFrame maps client pixels of a canvas (the main window's or a
// monitor window's) to Work framebuffer pixels.
func (v *screenViewer) canvasToFrame(hwnd win.HWND, x, y int) (int, int) {
	source, dst := v.canvasMapping(hwnd)
	return mapToFrame(x, y, source, dst)
}

// canvasMapping is the frame area a canvas shows and where it draws it.
func (v *screenViewer) canvasMapping(hwnd win.HWND) (image.Rectangle, image.Rectangle) {
	if view := v.viewFor(hwnd); view != nil {
		return view.mapping()
	}
	return v.mainSource(), image.Rect(0, 0, v.renderWidth, v.renderHeight)
}

// mapToFrame maps a point drawn in dst to the frame pixel of source there,
// clamped to source.
func mapToFrame(x, y int, source, dst image.Rectangle) (int, int) {
	if source.Empty() || dst.Empty() {
		return 0, 0
	}
	fx := source.Min.X + int(math.Floor(float64(x-dst.Min.X)*float64(source.Dx())/float64(dst.Dx())))
	fy := source.Min.Y + int(math.Floor(float64(y-dst.Min.Y)*float64(source.Dy())/float64(dst.Dy())))
	return max(source.Min.X, min(source.Max.X-1, fx)), max(source.Min.Y, min(source.Max.Y-1, fy))
}

func pointFromLParam(lParam uintptr) (int, int) {
	return int(int16(uint16(lParam))), int(int16(uint16(lParam >> 16)))
}

func (v *screenViewer) mouseEvent(hwnd win.HWND, kind string, lParam uintptr) screenview.InputEvent {
	px, py := pointFromLParam(lParam)
	x, y := v.canvasToFrame(hwnd, px, py)
	return screenview.InputEvent{T: kind, X: screenview.At(x), Y: screenview.At(y)}
}

// handleControlMessage forwards mouse input on the canvas while controlling.
func (v *screenViewer) handleControlMessage(hwnd win.HWND, msg uint32, wParam, lParam uintptr) (bool, uintptr) {
	button := func(name string, down bool) {
		event := v.mouseEvent(hwnd, "button", lParam)
		event.B, event.Down = name, down
		v.flushMove()
		v.queueInput(event)
		if down {
			win.SetCapture(hwnd)
			win.SetFocus(hwnd)
		} else if wParam&(win.MK_LBUTTON|win.MK_RBUTTON|win.MK_MBUTTON|0x20|0x40) == 0 {
			win.ReleaseCapture()
		}
	}
	switch msg {
	case win.WM_MOUSEMOVE:
		event := v.mouseEvent(hwnd, "move", lParam)
		if time.Since(v.lastMove) >= moveInterval {
			v.lastMove = time.Now()
			v.pendingMove = nil
			v.queueInput(event)
		} else {
			if v.pendingMove == nil {
				time.AfterFunc(moveInterval, func() { v.onUI(v.flushMove) })
			}
			v.pendingMove = &event
		}
		return true, 0
	case win.WM_LBUTTONDOWN, win.WM_LBUTTONDBLCLK:
		button("left", true)
		return true, 0
	case win.WM_LBUTTONUP:
		button("left", false)
		return true, 0
	case win.WM_RBUTTONDOWN, win.WM_RBUTTONDBLCLK:
		button("right", true)
		return true, 0
	case win.WM_RBUTTONUP:
		button("right", false)
		return true, 0
	case win.WM_MBUTTONDOWN, win.WM_MBUTTONDBLCLK:
		button("middle", true)
		return true, 0
	case win.WM_MBUTTONUP:
		button("middle", false)
		return true, 0
	case wmXButtonDown, wmXButtonUp:
		name := "x1"
		if (wParam>>16)&0xFFFF == 2 {
			name = "x2"
		}
		button(name, msg == wmXButtonDown)
		return true, 1
	case win.WM_MOUSEWHEEL, wmMouseHWheel:
		delta := int(int16(uint16(wParam >> 16)))
		// Wheel messages carry screen coordinates.
		point := win.POINT{X: int32(int16(uint16(lParam))), Y: int32(int16(uint16(lParam >> 16)))}
		win.ScreenToClient(hwnd, &point)
		x, y := v.canvasToFrame(hwnd, int(point.X), int(point.Y))
		event := screenview.InputEvent{T: "wheel", X: screenview.At(x), Y: screenview.At(y)}
		if msg == win.WM_MOUSEWHEEL {
			event.DY = delta
		} else {
			event.DX = delta
		}
		v.queueInput(event)
		return true, 0
	case win.WM_KEYDOWN, win.WM_SYSKEYDOWN, win.WM_KEYUP, win.WM_SYSKEYUP, win.WM_CHAR, win.WM_SYSCHAR:
		// The low-level hook forwards keys; keep them from the local UI.
		return true, 0
	case wmSetCursor:
		if v.localCursor != 0 && uint16(lParam) == win.HTCLIENT {
			win.SetCursor(v.localCursor)
			return true, 1
		}
	case wmKillFocus:
		v.queueInput(screenview.InputEvent{T: "release_all"})
	case win.WM_GETDLGCODE:
		return true, win.DLGC_WANTALLKEYS
	}
	return false, 0
}

func (v *screenViewer) flushMove() {
	if v.pendingMove == nil {
		return
	}
	event := *v.pendingMove
	v.pendingMove = nil
	v.lastMove = time.Now()
	v.queueInput(event)
}

type kbdLLHookStruct struct {
	VKCode    uint32
	ScanCode  uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

func (v *screenViewer) installKeyboardHook() {
	if v.keyboardHook != 0 {
		return
	}
	if keyboardHookProc == 0 {
		keyboardHookProc = windows.NewCallback(screenKeyboardHook)
	}
	module, _, _ := getModuleHandleScreen.Call(0)
	hook, _, _ := setWindowsHookScreen.Call(wmKeyboardLL, keyboardHookProc, module, 0)
	if hook == 0 {
		v.setStatus("Keyboard forwarding is unavailable; only the mouse controls the Work PC.")
		return
	}
	v.keyboardHook = hook
	activeHookViewer.Store(v)
}

func (v *screenViewer) removeKeyboardHook() {
	if v.keyboardHook == 0 {
		return
	}
	unhookScreen.Call(v.keyboardHook)
	v.keyboardHook = 0
	activeHookViewer.CompareAndSwap(v, nil)
}

var hookModifiers struct {
	ctrl, alt, shift bool
}

// screenKeyboardHook forwards every key to the Work PC while a controlling
// viewer's canvas has the keyboard focus, including Windows, Alt+Tab and
// other shortcuts the local shell would otherwise take.
func screenKeyboardHook(code int, wParam, lParam uintptr) uintptr {
	v := activeHookViewer.Load()
	if code < 0 || v == nil || lParam == 0 || !v.controlling.Load() || v.canvas == nil {
		result, _, _ := callNextHookScreen.Call(0, uintptr(code), wParam, lParam)
		return result
	}
	// lParam carries a pointer to the hook's event; read it as one.
	info := (*kbdLLHookStruct)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
	up := info.Flags&llkhfUp != 0
	switch info.VKCode {
	case 0x11, 0xA2, 0xA3:
		hookModifiers.ctrl = !up
	case 0x12, 0xA4, 0xA5:
		hookModifiers.alt = !up
	case 0x10, 0xA0, 0xA1:
		hookModifiers.shift = !up
	}
	if !v.ownsCanvas(win.GetFocus()) || info.Flags&llkhfInjected != 0 {
		result, _, _ := callNextHookScreen.Call(0, uintptr(code), wParam, lParam)
		return result
	}
	if info.VKCode == 'C' && !up && hookModifiers.ctrl && hookModifiers.alt && hookModifiers.shift {
		v.queueInput(screenview.InputEvent{T: "release_all"})
		go func() {
			v.setControlling(false)
			v.saveToggle(func(t *viewerToggles) { t.Control = boolOf(false) })
		}()
		return 1
	}
	if info.VKCode == 'F' && !up && hookModifiers.ctrl && hookModifiers.alt && hookModifiers.shift {
		v.queueInput(screenview.InputEvent{T: "release_all"})
		v.onUI(v.toggleFullscreen)
		return 1
	}
	v.queueInput(screenview.InputEvent{
		T:    "key",
		VK:   int(info.VKCode),
		Scan: int(info.ScanCode),
		Ext:  info.Flags&llkhfExtended != 0,
		Down: !up,
	})
	return 1
}

func (v *screenViewer) handlePanMessage(hwnd win.HWND, msg uint32, wParam uintptr) bool {
	switch msg {
	case win.WM_LBUTTONDOWN:
		if !v.screenCanPan() {
			return false
		}
		var point win.POINT
		if !win.GetCursorPos(&point) {
			return false
		}
		v.panActive = true
		v.panStart = point
		v.panStartX = screenScrollPosition(v.viewport.Handle(), win.SB_HORZ)
		v.panStartY = screenScrollPosition(v.viewport.Handle(), win.SB_VERT)
		win.SetCapture(hwnd)
		return true

	case win.WM_MOUSEMOVE:
		if !v.panActive || wParam&win.MK_LBUTTON == 0 {
			return false
		}
		var point win.POINT
		if win.GetCursorPos(&point) {
			v.setScreenPan(v.panStartX-int(point.X-v.panStart.X), v.panStartY-int(point.Y-v.panStart.Y))
		}
		return true

	case win.WM_LBUTTONUP:
		if !v.panActive {
			return false
		}
		v.panActive = false
		win.ReleaseCapture()
		return true

	case win.WM_CAPTURECHANGED:
		v.panActive = false
	}
	return false
}

func (v *screenViewer) screenCanPan() bool {
	if v.viewport == nil {
		return false
	}
	bounds := v.viewport.ClientBoundsPixels()
	return v.renderWidth > bounds.Width || v.renderHeight > bounds.Height
}

func screenScrollPosition(hwnd win.HWND, bar int32) int {
	info := win.SCROLLINFO{CbSize: uint32(unsafe.Sizeof(win.SCROLLINFO{})), FMask: win.SIF_POS}
	if !win.GetScrollInfo(hwnd, bar, &info) {
		return 0
	}
	return int(info.NPos)
}

func screenScrollLimit(hwnd win.HWND, bar int32) int {
	info := win.SCROLLINFO{CbSize: uint32(unsafe.Sizeof(win.SCROLLINFO{})), FMask: win.SIF_PAGE | win.SIF_RANGE}
	if !win.GetScrollInfo(hwnd, bar, &info) {
		return 0
	}
	return max(0, int(info.NMax+1-int32(info.NPage)))
}

func (v *screenViewer) setScreenPan(x, y int) {
	if v.viewport == nil || v.canvas == nil {
		return
	}
	hwnd := v.viewport.Handle()
	x = max(0, min(screenScrollLimit(hwnd, win.SB_HORZ), x))
	y = max(0, min(screenScrollLimit(hwnd, win.SB_VERT), y))
	for _, value := range []struct {
		bar int32
		pos int
	}{{win.SB_HORZ, x}, {win.SB_VERT, y}} {
		info := win.SCROLLINFO{CbSize: uint32(unsafe.Sizeof(win.SCROLLINFO{})), FMask: win.SIF_POS, NPos: int32(value.pos)}
		win.SetScrollInfo(hwnd, value.bar, &info, true)
	}
	content := win.GetParent(v.canvas.Handle())
	win.SetWindowPos(content, 0, int32(-x), int32(-y), 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
}

func (v *screenViewer) handleZoomMessage(msg uint32, wParam, lParam uintptr) bool {
	switch msg {
	case win.WM_MOUSEWHEEL:
		delta := int16(uint16(wParam >> 16))
		if delta == 0 {
			return false
		}
		v.zoomBy(math.Pow(1.1, float64(delta)/120.0))
		return true

	case wmGesture:
		info := screenGestureInfo{Size: uint32(unsafe.Sizeof(screenGestureInfo{}))}
		ok, _, _ := getGestureInfoScreen.Call(lParam, uintptr(unsafe.Pointer(&info)))
		if ok == 0 || info.ID != gidZoom {
			return false
		}
		_, _, _ = closeGestureInfoScreen.Call(lParam)
		if info.Flags&gfBegin != 0 || v.gestureStartDistance == 0 {
			v.gestureStartDistance = info.Arguments
			v.gestureStartZoom = v.effectiveZoom()
			return true
		}
		if info.Arguments > 0 && v.gestureStartDistance > 0 {
			v.setZoom(v.gestureStartZoom*float64(info.Arguments)/float64(v.gestureStartDistance), true)
		}
		return true
	}
	return false
}

var minFPSChoices = []string{"0 (lossless)", "15", "24", "30", "45", "60"}

var zoomChoices = []string{"Auto Fit", "25%", "50%", "75%", "100%", "125%", "150%", "200%", "300%", "400%"}

// widestZoomText is the widest text setZoom writes into the Zoom box.
const widestZoomText = "1599.9%"

// parseMinFPS accepts "0 (lossless)", "30", "30 fps" and similar.
func parseMinFPS(text string) (int, bool) {
	text = strings.TrimSpace(strings.ToLower(text))
	if index := strings.IndexAny(text, " (f"); index > 0 {
		text = text[:index]
	}
	value, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil || value < 0 || value > screenview.MaxMinFPS {
		return 0, false
	}
	return value, true
}

func formatMinFPS(value int) string {
	if value == 0 {
		return minFPSChoices[0]
	}
	return strconv.Itoa(value)
}

func (v *screenViewer) showMinFPS() {
	if v.minFPSBox == nil {
		return
	}
	v.zoomControlUpdating = true
	_ = v.minFPSBox.SetText(formatMinFPS(v.minFPS))
	v.zoomControlUpdating = false
}

func (v *screenViewer) applyMinFPSSelection() {
	if v.minFPSBox == nil || v.zoomControlUpdating {
		return
	}
	value, ok := parseMinFPS(v.minFPSBox.Text())
	if !ok {
		v.setStatus(fmt.Sprintf("Min fps must be a whole number from 0 (lossless) to %d.", screenview.MaxMinFPS))
		v.showMinFPS()
		return
	}
	if value == v.minFPS {
		return
	}
	v.minFPS = value
	v.showMinFPS()
	if err := saveViewerMinFPS(v.cfg.SelectedDestination, value); err != nil {
		v.setStatus("Could not save Min fps: " + err.Error())
	}
	client := v.liveClient()
	if client == nil || client.Legacy() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := client.SetMinFPS(ctx, value); err != nil {
			v.setStatus("Could not change Min fps: " + err.Error())
			return
		}
		if value == 0 {
			v.setStatus("Min fps 0: the Work PC now sends everything losslessly.")
		} else {
			v.setStatus(fmt.Sprintf("Min fps %d: the Work PC compresses changing areas only when fewer frames arrive.", value))
		}
	}()
}

func (v *screenViewer) applyZoomSelection() {
	if v.zoomBox == nil || v.zoomControlUpdating {
		return
	}
	value, ok := parseScreenZoom(v.zoomBox.Text())
	if !ok {
		v.setStatus("Zoom must be Auto Fit or a value from 10% through 1600%.")
		return
	}
	v.setZoom(value, false)
}

func parseScreenZoom(text string) (float64, bool) {
	text = strings.TrimSpace(text)
	if strings.EqualFold(text, "Auto Fit") || strings.EqualFold(text, "Auto") || strings.EqualFold(text, "Fit") {
		return 0, true
	}
	text = strings.TrimSpace(strings.TrimSuffix(text, "%"))
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || value < minScreenZoom*100 || value > maxScreenZoom*100 {
		return 0, false
	}
	return value / 100, true
}

func (v *screenViewer) zoomBy(factor float64) {
	if factor <= 0 {
		return
	}
	v.setZoom(v.effectiveZoom()*factor, true)
}

func (v *screenViewer) setZoom(value float64, updateControl bool) {
	if value != 0 {
		value = math.Max(minScreenZoom, math.Min(maxScreenZoom, value))
	}
	v.mu.Lock()
	v.zoom = value
	v.mu.Unlock()
	v.saveZoomSoon(value)
	if updateControl && v.zoomBox != nil {
		label := "Auto Fit"
		if value > 0 {
			label = strconv.FormatFloat(value*100, 'f', 1, 64)
			label = strings.TrimSuffix(strings.TrimSuffix(label, "0"), ".") + "%"
		}
		v.zoomControlUpdating = true
		_ = v.zoomBox.SetText(label)
		v.zoomControlUpdating = false
	}
	v.layoutScreen()
}

func (v *screenViewer) frameSize() (int, int) {
	v.frameMu.Lock()
	defer v.frameMu.Unlock()
	return v.frameWidth, v.frameHeight
}

func (v *screenViewer) effectiveZoom() float64 {
	v.mu.Lock()
	zoom := v.zoom
	v.mu.Unlock()
	if zoom > 0 {
		return zoom
	}
	source := v.mainSource()
	width, height := source.Dx(), source.Dy()
	if width == 0 || v.viewport == nil {
		return 1
	}
	bounds := v.viewport.ClientBoundsPixels()
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return 1
	}
	return math.Min(float64(bounds.Width)/float64(width), float64(bounds.Height)/float64(height))
}

// centrePicture puts a picture smaller than the area in its middle: the
// area's grid places its one cell at the top left, so the spare room goes
// into the grid's margins (in 1/96 inch), half on each side.
func (v *screenViewer) centrePicture(width, height int) {
	layout := v.viewport.Layout()
	if layout == nil {
		return
	}
	area := v.viewport.ClientBoundsPixels()
	dpi := max(96, v.viewport.DPI())
	left, top := pictureMargins(area.Width, area.Height, width, height, dpi)
	margins := walk.Margins{HNear: left, VNear: top}
	if layout.Margins() != margins {
		_ = layout.SetMargins(margins)
	}
}

// pictureMargins returns the left and top margins, in 1/96 inch, that centre
// a picture of the given pixel size in an area; rounded down, so the picture
// never needs scroll bars it would not need without them.
func pictureMargins(areaWidth, areaHeight, width, height, dpi int) (int, int) {
	margin := func(area, size int) int {
		if area <= size {
			return 0
		}
		return (area - size) / 2 * 96 / dpi
	}
	return margin(areaWidth, width), margin(areaHeight, height)
}

func (v *screenViewer) layoutScreen() {
	if v.viewport == nil || v.canvas == nil {
		return
	}
	source := v.mainSource()
	sourceWidth, sourceHeight := source.Dx(), source.Dy()
	if sourceWidth == 0 {
		return
	}
	v.mu.Lock()
	zoom := v.zoom
	v.mu.Unlock()
	autoFit := zoom == 0
	if autoFit {
		bounds := v.viewport.ClientBoundsPixels()
		if bounds.Width <= 0 || bounds.Height <= 0 {
			return
		}
		zoom = math.Min(float64(bounds.Width)/float64(sourceWidth), float64(bounds.Height)/float64(sourceHeight))
	}
	width := max(1, int(math.Round(float64(sourceWidth)*zoom)))
	height := max(1, int(math.Round(float64(sourceHeight)*zoom)))
	v.centrePicture(width, height)
	if width == v.renderWidth && height == v.renderHeight && source == v.renderSource {
		if autoFit {
			v.setScreenPan(0, 0)
		}
		return
	}
	v.renderSource = source
	v.renderWidth = width
	v.renderHeight = height
	size := walk.Size{Width: width, Height: height}
	_ = v.canvas.SetMinMaxSizePixels(size, size)
	_ = v.canvas.SetSizePixels(size)
	v.viewport.RequestLayout()
	if autoFit {
		v.setScreenPan(0, 0)
	}
	win.InvalidateRect(v.canvas.Handle(), nil, false)
}

func (v *screenViewer) paintScreen(canvas *walk.Canvas, _ walk.Rectangle) error {
	if v.canvas == nil {
		return nil
	}
	bounds := v.canvas.ClientBoundsPixels()
	hdc := canvas.HDC()
	source := v.mainSource()
	v.frameMu.Lock()
	defer v.frameMu.Unlock()
	if v.frameDIB == 0 || v.frameWidth == 0 || source.Empty() {
		return nil
	}
	v.paintFrameLocked(hdc, source, image.Rect(0, 0, bounds.Width, bounds.Height))
	return nil
}

// paintFrameLocked draws source (frame pixels) into dst (client pixels) of
// hdc, with the Work PC's pointer while not controlling. frameMu is held.
func (v *screenViewer) paintFrameLocked(hdc win.HDC, source, dst image.Rectangle) {
	if v.frameDIB == 0 || source.Empty() || dst.Empty() {
		return
	}
	bounds := walk.Rectangle{X: dst.Min.X, Y: dst.Min.Y, Width: dst.Dx(), Height: dst.Dy()}
	// walk's paint DC does not accept StretchDIBits, so stretch the DIB
	// section from a memory DC instead.
	frameDC := win.CreateCompatibleDC(hdc)
	if frameDC == 0 {
		return
	}
	previousBitmap := win.SelectObject(frameDC, win.HGDIOBJ(v.frameDIB))
	setStretchModeScreen.Call(uintptr(hdc), halftone)
	setBrushOrgScreen.Call(uintptr(hdc), 0, 0, 0)
	win.StretchBlt(hdc, int32(bounds.X), int32(bounds.Y), int32(bounds.Width), int32(bounds.Height), frameDC,
		int32(source.Min.X), int32(source.Min.Y), int32(source.Dx()), int32(source.Dy()), win.SRCCOPY)
	win.SelectObject(frameDC, previousBitmap)
	win.DeleteDC(frameDC)
	if !v.controlling.Load() && v.cursor.Visible && v.cursorBitmap != 0 && v.cursor.Shape != nil {
		scaleX := float64(bounds.Width) / float64(source.Dx())
		scaleY := float64(bounds.Height) / float64(source.Dy())
		shape := v.cursor.Shape.Bounds()
		x := bounds.X + int(float64(v.cursor.X-source.Min.X-v.cursor.HotX)*scaleX)
		y := bounds.Y + int(float64(v.cursor.Y-source.Min.Y-v.cursor.HotY)*scaleY)
		width := max(1, int(float64(shape.Dx())*math.Max(scaleX, 0.5)))
		height := max(1, int(float64(shape.Dy())*math.Max(scaleY, 0.5)))
		memoryDC := win.CreateCompatibleDC(hdc)
		if memoryDC != 0 {
			previous := win.SelectObject(memoryDC, win.HGDIOBJ(v.cursorBitmap))
			blend := uintptr(acSrcOver) | 255<<16 | uintptr(acSrcAlpha)<<24
			alphaBlendScreen.Call(uintptr(hdc), uintptr(x), uintptr(y), uintptr(width), uintptr(height),
				uintptr(memoryDC), 0, 0, uintptr(shape.Dx()), uintptr(shape.Dy()), blend)
			win.SelectObject(memoryDC, previous)
			win.DeleteDC(memoryDC)
		}
	}
}

// updateCursorResources builds the overlay bitmap and the local cursor for a
// new remote pointer shape. It runs on the UI thread.
func (v *screenViewer) updateCursorResources(cursor screenview.CursorState) {
	if cursor.ShapeID == v.cursorShapeID || cursor.Shape == nil {
		return
	}
	v.releaseCursorResources()
	v.cursorShapeID = cursor.ShapeID
	bitmap, bits := createPremultipliedDIB(cursor.Shape)
	if bitmap == 0 {
		return
	}
	v.cursorBitmap = bitmap
	_ = bits
	// The local cursor gets a real AND mask (transparent where the pointer
	// is) and straight-alpha color that is black where transparent. With an
	// empty mask, Windows draws every pixel opaque whenever it draws the
	// cursor without its alpha channel, which shows as a black box over
	// anything that is not black.
	width, height := cursor.Shape.Bounds().Dx(), cursor.Shape.Bounds().Dy()
	color, _ := createCursorColorDIB(cursor.Shape)
	if color == 0 {
		return
	}
	defer win.DeleteObject(win.HGDIOBJ(color))
	maskBits := cursorMaskBits(cursor.Shape)
	mask := win.CreateBitmap(int32(width), int32(height), 1, 1, unsafe.Pointer(&maskBits[0]))
	if mask != 0 {
		info := struct {
			IsIcon int32
			HotX   uint32
			HotY   uint32
			_      uint32
			Mask   win.HBITMAP
			Color  win.HBITMAP
		}{HotX: uint32(cursor.HotX), HotY: uint32(cursor.HotY), Mask: mask, Color: color}
		handle, _, _ := createIconIndirect.Call(uintptr(unsafe.Pointer(&info)))
		win.DeleteObject(win.HGDIOBJ(mask))
		v.localCursor = win.HCURSOR(handle)
	}
}

func (v *screenViewer) releaseCursorResources() {
	if v.cursorBitmap != 0 {
		win.DeleteObject(win.HGDIOBJ(v.cursorBitmap))
		v.cursorBitmap = 0
	}
	if v.localCursor != 0 {
		destroyCursorScreen.Call(uintptr(v.localCursor))
		v.localCursor = 0
	}
	v.cursorShapeID = 0
}

// createFrameDIB creates a top-down 32-bit DIB section for the frame and
// returns its pixel memory.
func createFrameDIB(width, height int) (win.HBITMAP, []byte) {
	header := win.BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
		BiWidth:       int32(width),
		BiHeight:      -int32(height),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	var pixels unsafe.Pointer
	bitmap := win.CreateDIBSection(0, &header, win.DIB_RGB_COLORS, &pixels, 0, 0)
	if bitmap == 0 || pixels == nil {
		return 0, nil
	}
	return bitmap, unsafe.Slice((*byte)(pixels), width*height*4)
}

func createPremultipliedDIB(shape *image.RGBA) (win.HBITMAP, []byte) {
	width, height := shape.Bounds().Dx(), shape.Bounds().Dy()
	header := win.BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
		BiWidth:       int32(width),
		BiHeight:      -int32(height),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	var pixels unsafe.Pointer
	bitmap := win.CreateDIBSection(0, &header, win.DIB_RGB_COLORS, &pixels, 0, 0)
	if bitmap == 0 || pixels == nil {
		return 0, nil
	}
	bits := unsafe.Slice((*byte)(pixels), width*height*4)
	for i := 0; i+3 < len(bits) && i+3 < len(shape.Pix); i += 4 {
		alpha := uint32(shape.Pix[i+3])
		bits[i] = byte(uint32(shape.Pix[i+2]) * alpha / 255)
		bits[i+1] = byte(uint32(shape.Pix[i+1]) * alpha / 255)
		bits[i+2] = byte(uint32(shape.Pix[i]) * alpha / 255)
		bits[i+3] = byte(alpha)
	}
	return bitmap, bits
}

// createCursorColorDIB returns the pointer's color as a 32-bit DIB section
// with straight alpha, black where the pointer is fully transparent.
func createCursorColorDIB(shape *image.RGBA) (win.HBITMAP, []byte) {
	width, height := shape.Bounds().Dx(), shape.Bounds().Dy()
	header := win.BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
		BiWidth:       int32(width),
		BiHeight:      -int32(height),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	var pixels unsafe.Pointer
	bitmap := win.CreateDIBSection(0, &header, win.DIB_RGB_COLORS, &pixels, 0, 0)
	if bitmap == 0 || pixels == nil {
		return 0, nil
	}
	bits := unsafe.Slice((*byte)(pixels), width*height*4)
	for i := 0; i+3 < len(bits) && i+3 < len(shape.Pix); i += 4 {
		if shape.Pix[i+3] == 0 {
			bits[i], bits[i+1], bits[i+2], bits[i+3] = 0, 0, 0, 0
			continue
		}
		bits[i], bits[i+1], bits[i+2], bits[i+3] = shape.Pix[i+2], shape.Pix[i+1], shape.Pix[i], shape.Pix[i+3]
	}
	return bitmap, bits
}

// cursorMaskBits returns a monochrome AND mask for the pointer: 1 (keep the
// screen) where it is mostly transparent, rows padded to 16 bits.
func cursorMaskBits(shape *image.RGBA) []byte {
	width, height := shape.Bounds().Dx(), shape.Bounds().Dy()
	stride := (width + 15) / 16 * 2
	bits := make([]byte, max(1, stride*height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			if shape.Pix[shape.PixOffset(x, y)+3] < 128 {
				bits[y*stride+x/8] |= 0x80 >> (x % 8)
			}
		}
	}
	return bits
}

func (v *screenViewer) sizeWindowForFirstFrame(frameWidth, frameHeight int) {
	v.mu.Lock()
	if v.startupSized {
		v.mu.Unlock()
		return
	}
	v.startupSized = true
	v.mu.Unlock()
	if v.mw == nil || v.viewport == nil || frameWidth <= 0 || frameHeight <= 0 {
		return
	}
	var monitor win.MONITORINFO
	monitor.CbSize = uint32(unsafe.Sizeof(monitor))
	if !win.GetMonitorInfo(win.MonitorFromWindow(v.mw.Handle(), win.MONITOR_DEFAULTTONEAREST), &monitor) {
		return
	}
	work := walk.Rectangle{
		X:      int(monitor.RcWork.Left),
		Y:      int(monitor.RcWork.Top),
		Width:  int(monitor.RcWork.Right - monitor.RcWork.Left),
		Height: int(monitor.RcWork.Bottom - monitor.RcWork.Top),
	}
	bounds, maximize := screenViewerStartupBounds(frameWidth, frameHeight, v.mw.BoundsPixels(), v.viewport.ClientBoundsPixels(), work, walk.Size{Width: 720, Height: 500})
	if maximize {
		win.ShowWindow(v.mw.Handle(), win.SW_MAXIMIZE)
		v.activateWindow()
		return
	}
	win.ShowWindow(v.mw.Handle(), win.SW_RESTORE)
	_ = v.mw.SetBoundsPixels(bounds)
	v.activateWindow()
}

func (v *screenViewer) activateWindow() {
	if v.mw == nil {
		return
	}
	win.BringWindowToTop(v.mw.Handle())
	win.SetForegroundWindow(v.mw.Handle())
	win.SetActiveWindow(v.mw.Handle())
	if v.canvas != nil {
		_ = v.canvas.SetFocus()
	}
}

func screenViewerStartupBounds(frameWidth, frameHeight int, window, viewport, work walk.Rectangle, minimum walk.Size) (walk.Rectangle, bool) {
	chromeWidth := max(0, window.Width-viewport.Width)
	chromeHeight := max(0, window.Height-viewport.Height)
	desiredWidth := max(minimum.Width, frameWidth+chromeWidth)
	desiredHeight := max(minimum.Height, frameHeight+chromeHeight)
	if desiredWidth >= work.Width || desiredHeight >= work.Height {
		return work, true
	}
	return walk.Rectangle{
		X:      work.X + (work.Width-desiredWidth)/2,
		Y:      work.Y + (work.Height-desiredHeight)/2,
		Width:  desiredWidth,
		Height: desiredHeight,
	}, false
}

// relayoutAtWindowSize makes walk lay the window out at its actual size.
// walk only takes a new layout size from a window-position change that
// reports a size, and leaving full screen back into a maximized window sends
// none, so the content stayed at full-screen size: the bottom of the picture
// and the status line fell below the window, and a strip showed at the right.
func (v *screenViewer) relayoutAtWindowSize() {
	// SetBoundsPixels records the size as walk's layout size; moving the
	// window to where it already is leaves it maximized.
	_ = v.mw.SetBoundsPixels(v.mw.BoundsPixels())
	v.mw.RequestLayout()
	v.layoutScreen()
}

func (v *screenViewer) savePNG() {
	client := v.liveClient()
	var frame *image.RGBA
	if client != nil {
		frame, _, _ = client.Snapshot()
	}
	if frame == nil {
		walk.MsgBox(v.mw, "DeskFerry Screen Viewer", "Wait for the Work PC's screen before saving.", walk.MsgBoxOK|walk.MsgBoxIconInformation)
		return
	}
	dialog := new(walk.FileDialog)
	dialog.Title = "Save DeskFerry Screenshot"
	dialog.Filter = "PNG images (*.png)|*.png"
	dialog.FilePath = filepath.Join(defaultScreenshotDirectory(), "DeskFerry-"+time.Now().Format("20060102-150405")+".png")
	accepted, err := dialog.ShowSave(v.mw)
	if err != nil || !accepted {
		if err != nil {
			walk.MsgBox(v.mw, "DeskFerry Screen Viewer", err.Error(), walk.MsgBoxOK|walk.MsgBoxIconError)
		}
		return
	}
	file, err := os.Create(dialog.FilePath)
	if err == nil {
		err = png.Encode(file, frame)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		walk.MsgBox(v.mw, "DeskFerry Screen Viewer", err.Error(), walk.MsgBoxOK|walk.MsgBoxIconError)
		return
	}
	v.setStatus("Saved " + dialog.FilePath)
}

func defaultScreenshotDirectory() string {
	if home, err := os.UserHomeDir(); err == nil {
		pictures := filepath.Join(home, "Pictures")
		if info, statErr := os.Stat(pictures); statErr == nil && info.IsDir() {
			return pictures
		}
	}
	return "."
}
