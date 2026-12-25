//go:build windows

package homewindows

import (
	"image"
	"strings"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"

	"deskferry/internal/screenview"
	"deskferry/windows/uikit"
)

// A Work PC with several monitors can be shown one window per monitor
// (Split monitors), or full screen with each of its monitors on a monitor of
// this PC (Full screen, set up with Monitors…). The session keeps sharing all
// of the Work PC's monitors as one picture, and each window draws its
// monitor's part of it, so there is one stream, one sound and one clipboard
// whatever the windows. In full screen the toolbar becomes a floating bar.

var (
	patBltScreen        = gdi32ScreenViewer.NewProc("PatBlt")
	setWindowLongPtrSVW = user32ScreenViewer.NewProc("SetWindowLongPtrW")
	getWindowLongPtrSVW = user32ScreenViewer.NewProc("GetWindowLongPtrW")
)

const (
	blackness       = 0x00000042
	gwlStyle        = -16
	gwlExStyle      = -20
	gwlpHwndParent  = -8
	wsPopup         = 0x80000000
	wsVisible       = 0x10000000
	wsBorder        = 0x00800000
	wsClipChildren  = 0x02000000
	wsExToolWindow  = 0x00000080
	wsExNoActivate  = 0x08000000
	swpFrameChanged = 0x0020
	vkEscape        = 0x1B
)

// displayRect is the part of the frame a Work PC monitor fills: the whole
// frame for "" or DisplayAll, or when the session shares only one monitor.
func (v *screenViewer) displayRect(id string) image.Rectangle {
	v.frameMu.Lock()
	frame := image.Rect(0, 0, v.frameWidth, v.frameHeight)
	v.frameMu.Unlock()
	if id == "" || id == screenview.DisplayAll {
		return frame
	}
	client := v.liveClient()
	if client == nil || !client.HasCapability(screenview.CapabilityDisplays) {
		return frame
	}
	displays, shared := client.Displays()
	return displayFrameRect(displays, shared, id, frame)
}

// displayFrameRect places monitor id inside frame, which shows every
// monitor's bounding box when shared is DisplayAll.
func displayFrameRect(displays []screenview.Display, shared, id string, frame image.Rectangle) image.Rectangle {
	if shared != screenview.DisplayAll && shared != "" {
		return frame
	}
	var union image.Rectangle
	for _, display := range displays {
		union = union.Union(display.Rect())
	}
	for _, display := range displays {
		if strings.EqualFold(display.ID, id) {
			if rect := display.Rect().Sub(union.Min).Intersect(frame); !rect.Empty() {
				return rect
			}
		}
	}
	return frame
}

// mainSource is the part of the frame the main window shows.
func (v *screenViewer) mainSource() image.Rectangle { return v.displayRect(v.mainDisplay) }

// fitRect centres size, scaled to fit width x height.
func fitRect(size image.Point, width, height int) image.Rectangle {
	if size.X <= 0 || size.Y <= 0 || width <= 0 || height <= 0 {
		return image.Rectangle{}
	}
	scale := min(float64(width)/float64(size.X), float64(height)/float64(size.Y))
	w, h := max(1, int(float64(size.X)*scale+0.5)), max(1, int(float64(size.Y)*scale+0.5))
	x, y := (width-w)/2, (height-h)/2
	return image.Rect(x, y, x+w, y+h)
}

// monitorView is a window showing one Work PC monitor (or all of them).
type monitorView struct {
	viewer     *screenViewer
	displayID  string
	fullscreen bool
	mw         *walk.MainWindow
	canvas     *walk.CustomWidget
	closing    bool
}

type monitorViewCanvas struct {
	*walk.CustomWidget
	view *monitorView
}

func (c *monitorViewCanvas) WndProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	v := c.view.viewer
	if v.controlling.Load() {
		if handled, result := v.handleControlMessage(hwnd, msg, wParam, lParam); handled {
			return result
		}
	} else {
		if isFullscreenShortcut(msg, wParam) {
			v.onUI(v.toggleFullscreen)
			return 0
		}
		switch msg {
		case win.WM_LBUTTONDOWN:
			win.SetFocus(hwnd)
		case win.WM_KEYDOWN:
			if wParam == vkEscape && v.mapped {
				v.onUI(func() {
					v.exitFullscreen()
					v.saveLayoutToggles()
				})
				return 0
			}
		}
	}
	if msg == win.WM_GETDLGCODE {
		return win.DLGC_WANTALLKEYS
	}
	return c.CustomWidget.WndProc(hwnd, msg, wParam, lParam)
}

// mapping is the frame area the view shows and where on its canvas.
func (view *monitorView) mapping() (image.Rectangle, image.Rectangle) {
	source := view.viewer.displayRect(view.displayID)
	bounds := view.canvas.ClientBoundsPixels()
	return source, fitRect(source.Size(), bounds.Width, bounds.Height)
}

func (view *monitorView) paint(canvas *walk.Canvas, _ walk.Rectangle) error {
	source, dst := view.mapping()
	bounds := view.canvas.ClientBoundsPixels()
	hdc := canvas.HDC()
	// Black bars around the picture.
	for _, bar := range []image.Rectangle{
		image.Rect(0, 0, bounds.Width, dst.Min.Y), image.Rect(0, dst.Max.Y, bounds.Width, bounds.Height),
		image.Rect(0, dst.Min.Y, dst.Min.X, dst.Max.Y), image.Rect(dst.Max.X, dst.Min.Y, bounds.Width, dst.Max.Y),
	} {
		if !bar.Empty() {
			patBltScreen.Call(uintptr(hdc), uintptr(bar.Min.X), uintptr(bar.Min.Y), uintptr(bar.Dx()), uintptr(bar.Dy()), blackness)
		}
	}
	v := view.viewer
	v.frameMu.Lock()
	v.paintFrameLocked(hdc, source, dst)
	v.frameMu.Unlock()
	return nil
}

// openView opens a window on a Work PC monitor: a normal window at bounds,
// or a borderless one covering bounds in full screen.
func (v *screenViewer) openView(displayID, title string, bounds walk.Rectangle, fullscreen bool) (*monitorView, error) {
	view := &monitorView{viewer: v, displayID: displayID, fullscreen: fullscreen}
	window := MainWindow{
		AssignTo:   &view.mw,
		Title:      title,
		Icon:       appIcon(),
		Background: SolidColorBrush{Color: walk.RGB(0, 0, 0)},
		MinSize:    Size{Width: 320, Height: 200},
		Layout:     VBox{MarginsZero: true, Spacing: 0},
		Children: []Widget{
			CustomWidget{
				AssignTo:            &view.canvas,
				Background:          SolidColorBrush{Color: walk.RGB(0, 0, 0)},
				PaintPixels:         view.paint,
				InvalidatesOnResize: true,
				ClearsBackground:    false,
			},
		},
	}
	if err := window.Create(); err != nil {
		return nil, err
	}
	wrapper := &monitorViewCanvas{CustomWidget: view.canvas, view: view}
	if err := walk.InitWrapperWindow(wrapper); err != nil {
		view.mw.Dispose()
		return nil, err
	}
	hwnd := view.mw.Handle()
	if fullscreen {
		setWindowLongPtrSVW.Call(uintptr(hwnd), uintptr(int32ToUintptr(gwlStyle)), wsPopup|wsVisible|wsClipChildren)
		win.SetWindowPos(hwnd, win.HWND_TOP, int32(bounds.X), int32(bounds.Y), int32(bounds.Width), int32(bounds.Height), swpFrameChanged)
	} else {
		_ = view.mw.SetBoundsPixels(bounds)
	}
	view.tagLoop(v.loopHost)
	view.mw.Closing().Attach(func(_ *bool, _ walk.CloseReason) {
		view.tagLoop("")
		if !view.closing {
			v.onUI(func() { v.viewClosedByUser(view) })
		}
	})
	view.mw.Show()
	return view, nil
}

func int32ToUintptr(value int32) uintptr { return uintptr(value) }

func (view *monitorView) close() {
	view.closing = true
	view.mw.Close()
}

func (v *screenViewer) viewFor(hwnd win.HWND) *monitorView {
	for _, view := range v.views {
		if view.canvas != nil && view.canvas.Handle() == hwnd {
			return view
		}
	}
	return nil
}

// ownsCanvas reports whether hwnd is one of this viewer's canvases, where
// keys go to the Work PC while controlling.
func (v *screenViewer) ownsCanvas(hwnd win.HWND) bool {
	if hwnd == 0 {
		return false
	}
	if v.canvas != nil && v.canvas.Handle() == hwnd {
		return true
	}
	return v.viewFor(hwnd) != nil
}

func (v *screenViewer) invalidateViews() {
	for _, view := range v.views {
		if view.canvas != nil {
			win.InvalidateRect(view.canvas.Handle(), nil, false)
		}
	}
}

func (v *screenViewer) closeViews() {
	views := v.views
	v.views = nil
	for _, view := range views {
		view.close()
	}
}

// viewClosedByUser ends split windows or full screen when one of their
// windows is closed.
func (v *screenViewer) viewClosedByUser(view *monitorView) {
	switch {
	case v.mapped:
		v.exitFullscreen()
	case v.split:
		v.setSplit(false)
	}
	v.saveLayoutToggles()
}

// shareAllForViews makes the session share every monitor while windows
// show them separately, remembering the display to go back to.
func (v *screenViewer) shareAllForViews(client *screenview.LiveClient) {
	if client == nil || !client.HasCapability(screenview.CapabilityDisplays) {
		return
	}
	if _, shared := client.Displays(); shared != screenview.DisplayAll && shared != "" {
		if v.restoreShare == "" {
			v.restoreShare = shared
		}
		go v.sendDisplay(client, screenview.DisplayAll)
	}
}

func (v *screenViewer) restoreShareAfterViews() {
	id := v.restoreShare
	v.restoreShare = ""
	if client := v.liveClient(); client != nil && id != "" && !v.split && !v.mapped {
		go v.sendDisplay(client, id)
	}
}

// splitPossible reports whether the session shows several Work PC monitors.
func (v *screenViewer) workDisplays() []screenview.Display {
	client := v.liveClient()
	if client == nil || client.Legacy() || !client.HasCapability(screenview.CapabilityDisplays) {
		return nil
	}
	displays, _ := client.Displays()
	return displays
}

func (v *screenViewer) toggleSplit() {
	v.setSplit(!v.split)
	v.saveLayoutToggles()
}

// setSplit shows each Work PC monitor in a window of its own (the main
// window keeps the first), or goes back to one window.
func (v *screenViewer) setSplit(on bool) {
	if on == v.split || v.mapped {
		return
	}
	if !on {
		v.split = false
		v.closeViews()
		v.mainDisplay = ""
		v.restoreShareAfterViews()
		v.afterViewsChanged()
		return
	}
	displays := v.workDisplays()
	if len(displays) < 2 {
		v.setStatus("The Work PC has one monitor.")
		return
	}
	v.split = true
	v.shareAllForViews(v.liveClient())
	v.mainDisplay = displays[0].ID
	main := v.mw.BoundsPixels()
	for index, display := range displays[1:] {
		size := fitRect(image.Pt(display.Width, display.Height), max(480, main.Width*3/4), max(320, main.Height*3/4))
		bounds := walk.Rectangle{X: main.X + 48*(index+1), Y: main.Y + 48*(index+1), Width: size.Dx(), Height: size.Dy() + 40}
		view, err := v.openView(display.ID, v.mw.Title()+" — "+display.Name, bounds, false)
		if err != nil {
			v.setStatus("Could not open a window for " + display.Name + ": " + err.Error())
			continue
		}
		v.views = append(v.views, view)
	}
	v.afterViewsChanged()
}

func (v *screenViewer) afterViewsChanged() {
	v.mu.Lock()
	v.renderWidth, v.renderHeight = 0, 0
	v.mu.Unlock()
	v.layoutScreen()
	if v.canvas != nil {
		win.InvalidateRect(v.canvas.Handle(), nil, false)
	}
	if client := v.liveClient(); client != nil {
		displays, shared := client.Displays()
		v.displayKey = "" // refresh the Display list's enabled state
		v.showDisplays(displays, shared)
	}
	v.updateControlButtons()
}

// fullscreenAssignment is what one of this PC's monitors shows in full
// screen: a Work PC monitor ID, DisplayAll, or "" for nothing.
type fullscreenAssignment struct {
	Local  string `json:"local"`
	Remote string `json:"remote"`
}

// defaultAssignments pairs this PC's monitors with the Work PC's: the main
// with the main, then left to right; extra local monitors stay empty. With
// one local monitor it shows what the window shows now.
func defaultAssignments(locals, remotes []screenview.Display, current string) []fullscreenAssignment {
	assignments := make([]fullscreenAssignment, len(locals))
	for index, local := range locals {
		assignments[index].Local = local.ID
	}
	if len(locals) == 0 {
		return assignments
	}
	if len(locals) == 1 || len(remotes) < 2 {
		if current == "" {
			current = screenview.DisplayAll
		}
		assignments[0].Remote = current
		return assignments
	}
	for index := range locals {
		if index < len(remotes) {
			assignments[index].Remote = remotes[index].ID
		}
	}
	return assignments
}

// resolveAssignments applies saved choices to this PC's monitors now:
// monitors without a saved choice, or whose saved Work PC monitor is gone,
// get the default.
func resolveAssignments(locals, remotes []screenview.Display, current string, saved []fullscreenAssignment) []fullscreenAssignment {
	result := defaultAssignments(locals, remotes, current)
	if showsNothing(saved) {
		// A map that shows nothing anywhere is unusable (0.21.0 and 0.21.1
		// saved one on every OK of the Monitors dialog); use the default.
		return result
	}
	known := func(id string) bool {
		if id == "" || id == screenview.DisplayAll {
			return true
		}
		for _, remote := range remotes {
			if strings.EqualFold(remote.ID, id) {
				return true
			}
		}
		return false
	}
	for index := range result {
		for _, choice := range saved {
			if strings.EqualFold(choice.Local, result[index].Local) && known(choice.Remote) {
				result[index].Remote = choice.Remote
			}
		}
	}
	return result
}

// showsNothing reports that no monitor in assignments shows the Work PC.
func showsNothing(assignments []fullscreenAssignment) bool {
	for _, assignment := range assignments {
		if assignment.Remote != "" {
			return false
		}
	}
	return true
}

func (v *screenViewer) assignments() ([]screenview.Display, []screenview.Display, []fullscreenAssignment) {
	locals := screenview.LocalDisplays()
	remotes := v.workDisplays()
	current := v.mainDisplay
	if current == "" {
		if client := v.liveClient(); client != nil && len(remotes) > 0 {
			_, current = client.Displays()
		}
	}
	return locals, remotes, resolveAssignments(locals, remotes, current, loadViewerMonitorMap(v.cfg.SelectedDestination))
}

func (v *screenViewer) toggleFullscreen() {
	if v.mapped {
		v.exitFullscreen()
	} else {
		v.enterFullscreen()
	}
	v.saveLayoutToggles()
}

// enterFullscreen shows the Work PC's monitors full screen on this PC's
// monitors as assigned, with the floating control bar.
func (v *screenViewer) enterFullscreen() {
	if v.split {
		v.setSplit(false)
	}
	locals, remotes, assignments := v.assignments()
	if len(locals) == 0 {
		v.setStatus("Could not find this PC's monitors.")
		return
	}
	// One Work PC monitor chosen in Display fills the monitor the window is
	// on; the Monitors choices are for All monitors.
	v.singleFullscreen = false
	if single := singleDisplayChoice(remotes, loadViewerDisplay(v.cfg.SelectedDestination)); single != "" {
		v.singleFullscreen = true
		current := localMonitorFor(locals, v.mw.BoundsPixels())
		assignments = make([]fullscreenAssignment, len(locals))
		for index, local := range locals {
			assignments[index].Local = local.ID
		}
		assignments[current].Remote = single
	}
	v.mapped = true
	needsAll := false
	for _, assignment := range assignments {
		if assignment.Remote != "" && assignment.Remote != v.sharedDisplay() {
			needsAll = true
		}
	}
	if needsAll {
		v.shareAllForViews(v.liveClient())
	}
	title := v.mw.Title()
	v.fullscreenPlaces = nil
	for index, assignment := range assignments {
		if assignment.Remote == "" {
			continue
		}
		local := locals[index]
		bounds := walk.Rectangle{X: local.X, Y: local.Y, Width: local.Width, Height: local.Height}
		view, err := v.openView(assignment.Remote, title, bounds, true)
		if err != nil {
			v.setStatus("Could not open full screen on " + local.Name + ": " + err.Error())
			continue
		}
		v.views = append(v.views, view)
		v.fullscreenPlaces = append(v.fullscreenPlaces, fullscreenPlace{local: local, remote: assignment.Remote})
	}
	if len(v.views) == 0 {
		v.mapped = false
		v.restoreShareAfterViews()
		v.setStatus("No monitor of this PC is set to show the Work PC. Choose some in Monitors….")
		v.updateControlButtons()
		return
	}
	win.ShowWindow(v.mw.Handle(), win.SW_HIDE)
	v.openBar(v.views[0])
	win.SetForegroundWindow(v.views[0].mw.Handle())
	win.SetFocus(v.views[0].canvas.Handle())
	v.updateControlButtons()
	if v.matchResolutionOn() {
		v.setMatch(matchTargets(locals, remotes, assignments))
	}
}

// reapplyDPI gives every control the fonts and sizes of the window's DPI
// now. A window shown again after full screen can pass through another
// monitor's DPI on the way back, and walk then left the toolbar's labels
// in that monitor's larger font inside boxes sized for this one.
func (v *screenViewer) reapplyDPI() {
	dpi := v.mw.DPI()
	children := v.mw.Children()
	for i := 0; i < children.Len(); i++ {
		if applier, ok := children.At(i).(walk.ApplyDPIer); ok {
			applier.ApplyDPI(dpi)
		}
	}
	v.mw.RequestLayout()
}

// singleDisplayChoice returns the Work PC monitor chosen in Display when it
// is one monitor that still exists, or "" for All monitors.
func singleDisplayChoice(remotes []screenview.Display, chosen string) string {
	if chosen == "" || chosen == screenview.DisplayAll || len(remotes) < 2 {
		return ""
	}
	for _, remote := range remotes {
		if strings.EqualFold(remote.ID, chosen) {
			return remote.ID
		}
	}
	return ""
}

// localMonitorFor returns the index of the local monitor that window
// overlaps most, the first one when it overlaps none.
func localMonitorFor(locals []screenview.Display, window walk.Rectangle) int {
	best, bestArea := 0, 0
	area := image.Rect(window.X, window.Y, window.X+window.Width, window.Y+window.Height)
	for index, local := range locals {
		overlap := area.Intersect(image.Rect(local.X, local.Y, local.X+local.Width, local.Y+local.Height))
		if size := overlap.Dx() * overlap.Dy(); size > bestArea {
			best, bestArea = index, size
		}
	}
	return best
}

func (v *screenViewer) sharedDisplay() string {
	if client := v.liveClient(); client != nil {
		if _, shared := client.Displays(); shared != "" {
			return shared
		}
	}
	return screenview.DisplayAll
}

func (v *screenViewer) exitFullscreen() {
	if !v.mapped {
		return
	}
	v.mapped = false
	v.setMatch(nil)
	v.closeBar()
	v.closeViews()
	win.ShowWindow(v.mw.Handle(), win.SW_SHOW)
	v.keepWindowOnScreen()
	v.reapplyDPI()
	v.activateWindow()
	v.restoreShareAfterViews()
	v.afterViewsChanged()
}

// monitorDialogStarted lets the manual test drive the Monitors dialog.
var monitorDialogStarted func(boxes []*walk.ComboBox, ok *walk.PushButton)

// showMonitorDialog lets the user choose what each of this PC's monitors
// shows in full screen.
func (v *screenViewer) showMonitorDialog() {
	locals, remotes, assignments := v.assignments()
	if len(locals) == 0 {
		return
	}
	labels := []string{"Nothing", "All monitors"}
	ids := []string{"", screenview.DisplayAll}
	for _, remote := range remotes {
		labels = append(labels, "Work PC "+screenview.DisplayLabel(remote))
		ids = append(ids, remote.ID)
	}
	boxes := make([]*walk.ComboBox, len(locals))
	rows := []Widget{}
	for index, local := range locals {
		current := 0
		for choice, id := range ids {
			if strings.EqualFold(id, assignments[index].Remote) {
				current = choice
			}
		}
		rows = append(rows,
			Label{Text: "This PC's " + screenview.DisplayLabelWithSize(local)},
			ComboBox{AssignTo: &boxes[index], Model: labels, CurrentIndex: current},
		)
	}
	intro := "Choose what each of this PC's monitors shows in full screen."
	if singleDisplayChoice(remotes, loadViewerDisplay(v.cfg.SelectedDestination)) != "" {
		intro += "\r\nThese choices apply when Display shows all monitors; one Work PC monitor fills the monitor its window is on."
	}
	chosen := make([]fullscreenAssignment, len(locals))
	match := v.matchResolutionOn()
	var matchBox *walk.CheckBox
	var dialog *walk.Dialog
	var ok, cancel *walk.PushButton
	owner := walk.Form(v.mw)
	if v.mapped && len(v.views) > 0 {
		owner = v.views[0].mw
	}
	err := Dialog{
		AssignTo:      &dialog,
		Title:         "Full-screen monitors",
		Font:          uikit.BodyFont(),
		DefaultButton: &ok,
		CancelButton:  &cancel,
		MinSize:       Size{Width: 420},
		Layout:        VBox{},
		Children: []Widget{
			Label{Text: intro},
			Composite{Layout: Grid{Columns: 2, MarginsZero: true}, Children: rows},
			CheckBox{AssignTo: &matchBox, Checked: match, Text: "Match this PC's resolution"},
			Label{Text: "While you control the Work PC in full screen, each of its monitors uses the resolution\r\nof the monitor showing it, or the nearest it offers. It goes back when you leave.", TextColor: uikit.ColorTextMuted},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					HSpacer{},
					// Read the choices before the dialog closes: closing
					// destroys its lists, which then all read as Nothing.
					PushButton{AssignTo: &ok, Text: "OK", OnClicked: func() {
						match = matchBox.Checked()
						for index, local := range locals {
							chosen[index].Local = local.ID
							if choice := boxes[index].CurrentIndex(); choice >= 0 && choice < len(ids) {
								chosen[index].Remote = ids[choice]
							}
						}
						dialog.Accept()
					}},
					PushButton{AssignTo: &cancel, Text: "Cancel", OnClicked: func() { dialog.Cancel() }},
				},
			},
		},
	}.Create(owner)
	if err != nil {
		return
	}
	if monitorDialogStarted != nil {
		dialog.Starting().Attach(func() { monitorDialogStarted(boxes, ok) })
	}
	if dialog.Run() != walk.DlgCmdOK {
		return
	}
	if err := saveViewerMonitorMap(v.cfg.SelectedDestination, chosen); err != nil {
		v.setStatus("Could not save the monitor choices: " + err.Error())
	}
	v.saveToggle(func(t *viewerToggles) { t.MatchResolution = boolOf(match) })
	if v.mapped {
		// Show the new choice at once.
		v.exitFullscreen()
		v.enterFullscreen()
	}
}

// floatingBar is the control bar in full screen: a small window that can be
// dragged by its grip, starting at the top centre of the first full-screen
// monitor.
type floatingBar struct {
	mw                                                   *walk.MainWindow
	live, control, cad, clipSync, sound, mic, fullscreen *uikit.IconButton
	privacy                                              *uikit.IconButton
	monitors                                             *uikit.IconButton
	camera, cameraMenu                                   *uikit.IconButton
	gather                                               *uikit.IconButton
	// dragging moves the bar: where the pointer and the bar were when the
	// grip was pressed.
	dragging   bool
	dragCursor win.POINT
	dragOrigin image.Point
	grip       *walk.CustomWidget
	// notice is the note below the bar (nil until first shown).
	notice *barNotice
	// monitor is the area of the monitor the bar was opened on.
	monitor image.Rectangle
}

func (v *screenViewer) openBar(owner *monitorView) {
	bar := &floatingBar{}
	tool := func(assign **uikit.IconButton, icon uikit.Icon, name, tooltip string, onClicked walk.EventHandler) Widget {
		return uikit.ToolbarButton{AssignTo: assign, Icon: icon, Name: name, ToolTipText: tooltip, OnClicked: onClicked}
	}
	var grip *walk.CustomWidget
	window := MainWindow{
		AssignTo:   &bar.mw,
		Title:      "DeskFerry controls",
		Icon:       appIcon(),
		Font:       uikit.BodyFont(),
		Background: SolidColorBrush{Color: uikit.ColorDarkSurface},
		Layout:     HBox{Margins: Margins{Left: uikit.Space4, Top: uikit.Space4, Right: uikit.Space8, Bottom: uikit.Space4}, Spacing: uikit.Space4},
		Children: []Widget{
			// The grip is a drawn control: a static label never receives the
			// mouse, so dragging it did nothing.
			CustomWidget{
				AssignTo:    &grip,
				MinSize:     Size{Width: 20, Height: uikit.ButtonHeight},
				MaxSize:     Size{Width: 20, Height: uikit.ButtonHeight},
				ToolTipText: "Drag to move the controls",
				Paint: func(canvas *walk.Canvas, _ walk.Rectangle) error {
					// Fill with the bar's colour: a custom widget draws over
					// the default light window background otherwise.
					brush, err := walk.NewSolidColorBrush(uikit.ColorDarkSurface)
					if err != nil {
						return err
					}
					defer brush.Dispose()
					if err := canvas.FillRectanglePixels(brush, grip.ClientBoundsPixels()); err != nil {
						return err
					}
					// Ten dots drawn on the grip's centre line, which is the
					// buttons' centre line; a "⋮⋮" glyph sits where its font
					// puts it, a little low.
					dots, err := walk.NewSolidColorBrush(uikit.ColorDarkTextSecondary)
					if err != nil {
						return err
					}
					defer dots.Dispose()
					for _, dot := range gripDots(grip.ClientBoundsPixels(), grip.DPI()) {
						if err := canvas.FillRectanglePixels(dots, dot); err != nil {
							return err
						}
					}
					return nil
				},
				// Dragging moves the bar with the pointer: Windows' own
				// title-bar drag does not start on a window without one.
				OnMouseDown: func(_, _ int, button walk.MouseButton) {
					if button != walk.LeftButton {
						return
					}
					var cursor win.POINT
					win.GetCursorPos(&cursor)
					bounds := bar.mw.BoundsPixels()
					bar.dragging, bar.dragCursor, bar.dragOrigin = true, cursor, image.Pt(bounds.X, bounds.Y)
					win.SetCapture(grip.Handle())
				},
				OnMouseMove: func(_, _ int, _ walk.MouseButton) {
					if !bar.dragging {
						return
					}
					var cursor win.POINT
					win.GetCursorPos(&cursor)
					x := bar.dragOrigin.X + int(cursor.X-bar.dragCursor.X)
					y := bar.dragOrigin.Y + int(cursor.Y-bar.dragCursor.Y)
					win.SetWindowPos(bar.mw.Handle(), 0, int32(x), int32(y), 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
				},
				OnMouseUp: func(_, _ int, button walk.MouseButton) {
					if button == walk.LeftButton && bar.dragging {
						bar.dragging = false
						win.ReleaseCapture()
						v.keepBarOnScreen()
					}
				},
			},
			tool(&bar.live, uikit.IconStop, "Stop", "", v.toggleLive),
			uikit.ToolbarDivider{},
			tool(&bar.control, uikit.IconPointer, "Take control", "", v.toggleControl),
			tool(&bar.cad, uikit.IconKeyboard, "Send Ctrl+Alt+Del", "", v.sendSAS),
			tool(&bar.clipSync, uikit.IconClipboardSync, "Sync clipboard", "", v.toggleClipboardSync),
			uikit.ToolbarDivider{},
			tool(&bar.sound, uikit.IconSpeaker, "Sound", "", v.toggleSound),
			tool(&bar.mic, uikit.IconMicrophoneOff, "Microphone", "", v.toggleMic),
			tool(&bar.privacy, uikit.IconPrivacyOff, "Privacy screen", "", v.togglePrivacy),
			uikit.ToolbarDivider{},
			tool(&bar.monitors, uikit.IconMonitors, "Monitors", toolbarTip("Monitors", "Choose what each of this PC's monitors shows in full screen.", ""), v.showMonitorDialog),
			tool(&bar.gather, uikit.IconGather, "Gather windows", "", func() { v.gatherWindows(bar.gather) }),
			tool(&bar.camera, uikit.IconCamera, "Save screenshot as PNG", "", v.takeScreenshot),
			uikit.ToolbarButton{AssignTo: &bar.cameraMenu, Icon: uikit.IconChevronDown, Name: "Where screenshots go", Narrow: true,
				ToolTipText: toolbarTip("Where screenshots go", "Copy them to the clipboard, or save them as PNG files.", ""),
				OnClicked:   func() { v.showScreenshotMenu(bar.cameraMenu) }},
			tool(&bar.fullscreen, uikit.IconFullScreenExit, "Exit full screen", "", v.toggleFullscreen),
		},
	}
	if err := window.Create(); err != nil {
		v.setStatus("Could not show the full-screen controls: " + err.Error())
		return
	}
	grip.SetCursor(walk.CursorSizeAll())
	bar.grip = grip
	hwnd := bar.mw.Handle()
	setWindowLongPtrSVW.Call(uintptr(hwnd), int32ToUintptr(gwlStyle), wsPopup|wsBorder|wsClipChildren)
	exStyle, _, _ := getWindowLongPtrSVW.Call(uintptr(hwnd), int32ToUintptr(gwlExStyle))
	setWindowLongPtrSVW.Call(uintptr(hwnd), int32ToUintptr(gwlExStyle), exStyle|wsExToolWindow)
	// Owned by the first full-screen window, so it stays above it.
	setWindowLongPtrSVW.Call(uintptr(hwnd), int32ToUintptr(gwlpHwndParent), uintptr(owner.mw.Handle()))
	dpi := int(win.GetDpiForWindow(hwnd))
	if dpi <= 0 {
		dpi = 96
	}
	scale := func(value int) int { return value * dpi / 96 }
	buttons := 12
	width := scale(20 + buttons*(uikit.ButtonHeight+uikit.Space4) + uikit.NarrowButtonWidth + uikit.Space4 + 3*(1+uikit.Space4) + uikit.Space4 + uikit.Space8 + 8)
	height := scale(uikit.ButtonHeight + 2*uikit.Space4 + 2)
	monitor := owner.mw.BoundsPixels()
	bar.monitor = image.Rect(monitor.X, monitor.Y, monitor.X+monitor.Width, monitor.Y+monitor.Height)
	x, y := barPosition(walk.Rectangle{X: monitor.X, Y: monitor.Y, Width: monitor.Width, Height: monitor.Height}, width, scale(12))
	win.SetWindowPos(hwnd, win.HWND_TOP, int32(x), int32(y), int32(width), int32(height), swpFrameChanged)
	bar.mw.Closing().Attach(func(_ *bool, reason walk.CloseReason) {
		if v.bar == bar {
			v.bar = nil
			v.onUI(v.exitFullscreen)
		}
	})
	v.bar = bar
	bar.mw.Show()
	// The layout can make the bar a little wider than worked out above:
	// centre what is really there.
	if real := windowRectOf(hwnd); real.Dx() != width {
		x, y = barPosition(walk.Rectangle{X: monitor.X, Y: monitor.Y, Width: monitor.Width, Height: monitor.Height}, real.Dx(), scale(12))
		win.SetWindowPos(hwnd, 0, int32(x), int32(y), 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
	}
	v.updateControlButtons()
	v.showCameraTips()
}

// gripDots returns two columns of five square dots centred in bounds, 2
// by 2 at 96 DPI with 2 between them, scaled to dpi.
func gripDots(bounds walk.Rectangle, dpi int) []walk.Rectangle {
	size := max(2, (2*dpi+48)/96)
	step := size * 2
	const rows = 5
	width, height := size+step, size+(rows-1)*step
	left := bounds.X + (bounds.Width-width)/2
	top := bounds.Y + (bounds.Height-height)/2
	var dots []walk.Rectangle
	for column := 0; column < 2; column++ {
		for row := 0; row < rows; row++ {
			dots = append(dots, walk.Rectangle{X: left + column*step, Y: top + row*step, Width: size, Height: size})
		}
	}
	return dots
}

// barPosition places a bar width wide at the top centre of monitor, top
// pixels below its top edge.
func barPosition(monitor walk.Rectangle, width, top int) (int, int) {
	return monitor.X + (monitor.Width-width)/2, monitor.Y + top
}

func (v *screenViewer) closeBar() {
	bar := v.bar
	v.bar = nil
	if bar != nil && bar.notice != nil && bar.notice.hide != nil {
		bar.notice.hide.Stop()
	}
	if bar != nil && bar.mw != nil {
		bar.mw.Close()
	}
}

// focusCanvas gives the keyboard to the picture the user sees: the first
// full-screen window in full screen, else the main window's.
func (v *screenViewer) focusCanvas() {
	if v.mapped && len(v.views) > 0 && v.views[0].canvas != nil {
		win.SetFocus(v.views[0].canvas.Handle())
		return
	}
	if v.canvas != nil {
		_ = v.canvas.SetFocus()
	}
}
