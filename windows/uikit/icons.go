//go:build windows

package uikit

// The shared icon set. Every icon is drawn on the 20x20 grid inside a
// 15-unit live area (2.5 to 17.5), with 1.5-unit strokes, round caps and
// joins, and 2-unit corner radii on boxes. An "off" icon is the "on" icon
// with offSlash through it.

// offSlash strikes an icon through from the top left to the bottom right,
// with a gap either side so the line stays readable over the icon.
var offSlash = shapes(gap(3.75, 3.75, 16.25, 16.25, 4.5), stroke(3.75, 3.75, 16.25, 16.25))

var (
	speakerBody  = path(true, 3.25, 8, 6.25, 8, 10, 4.75, 10, 15.25, 6.25, 12, 3.25, 12)
	speakerWaves = shapes(arc(10.5, 10, 2.75, -55, 55), arc(10.5, 10, 5.75, -50, 50))
	microphone   = shapes(outline(7.75, 2.75, 4.5, 8.5, 2.25), arc(10, 9.25, 5, 0, 180), stroke(10, 14.25, 10, 17.25))
	monitor      = shapes(outline(2.75, 3.75, 14.5, 9.5, 2), stroke(10, 13.25, 10, 15.75), stroke(6.75, 15.75, 13.25, 15.75))
	clipboard    = shapes(outline(4.25, 4.25, 11.5, 12.75, 2), hole(7, 2, 6, 4.5, 1.75), outline(7.75, 2.75, 4.5, 3, 1.25))
	swapArrows   = shapes(
		stroke(6.75, 9, 13.25, 9), path(false, 11.5, 7.25, 13.25, 9, 11.5, 10.75),
		stroke(6.75, 13.25, 13.25, 13.25), path(false, 8.5, 11.5, 6.75, 13.25, 8.5, 15),
	)
)

var (
	// IconPlay starts something: a triangle pointing right.
	IconPlay = newIcon("play", path(true, 7.25, 4.75, 15.25, 10, 7.25, 15.25))
	// IconStop stops something: a rounded square.
	IconStop = newIcon("stop", outline(5.25, 5.25, 9.5, 9.5, 2))
	// IconPointer is a mouse pointer, for remote control.
	IconPointer = newIcon("pointer", path(true, 4.75, 4.75, 15.75, 9, 11, 11, 9, 15.75))
	// IconKeyboard is a keyboard, for sending a key combination.
	IconKeyboard = newIcon("keyboard",
		outline(2.75, 5.75, 14.5, 8.5, 2),
		dot(6.25, 8.75, 1), dot(10, 8.75, 1), dot(13.75, 8.75, 1),
		stroke(7.25, 11.75, 12.75, 11.75),
	)
	// IconClipboardSync is a clipboard with arrows in both directions.
	IconClipboardSync = newIcon("clipboard-sync", clipboard, swapArrows)
	// IconClipboardSyncOff is the clipboard struck through.
	IconClipboardSyncOff = newIcon("clipboard-sync-off", clipboard, offSlash)
	// IconSpeaker is a loudspeaker playing sound.
	IconSpeaker = newIcon("speaker", speakerBody, speakerWaves)
	// IconSpeakerOff is the loudspeaker struck through.
	IconSpeakerOff = newIcon("speaker-off", speakerBody, speakerWaves, offSlash)
	// IconMicrophone is a microphone.
	IconMicrophone = newIcon("microphone", microphone)
	// IconMicrophoneOff is the microphone struck through.
	IconMicrophoneOff = newIcon("microphone-off", microphone, offSlash)
	// IconPrivacyOff is a monitor: the Work PC's screen shows as usual.
	IconPrivacyOff = newIcon("privacy-off", monitor)
	// IconPrivacy is the monitor struck through: the privacy screen hides
	// the Work PC's monitors and sound from people near it.
	IconPrivacy = newIcon("privacy", monitor, offSlash)
	// IconFullScreen is four corners pointing outwards.
	IconFullScreen = newIcon("full-screen",
		path(false, 3.75, 7.5, 3.75, 3.75, 7.5, 3.75),
		path(false, 12.5, 3.75, 16.25, 3.75, 16.25, 7.5),
		path(false, 3.75, 12.5, 3.75, 16.25, 7.5, 16.25),
		path(false, 12.5, 16.25, 16.25, 16.25, 16.25, 12.5),
	)
	// IconFullScreenExit is four corners pointing inwards.
	IconFullScreenExit = newIcon("full-screen-exit",
		path(false, 7.5, 3.75, 7.5, 7.5, 3.75, 7.5),
		path(false, 12.5, 3.75, 12.5, 7.5, 16.25, 7.5),
		path(false, 3.75, 12.5, 7.5, 12.5, 7.5, 16.25),
		path(false, 16.25, 12.5, 12.5, 12.5, 12.5, 16.25),
	)
	// IconCamera is a camera, for saving a picture of the screen.
	IconCamera = newIcon("camera",
		outline(2.75, 6.25, 14.5, 10, 2),
		gap(7.75, 6.25, 12.25, 6.25, 1.6),
		path(false, 7, 6.25, 8.25, 4.25, 11.75, 4.25, 13, 6.25),
		ring(10, 11.25, 2.75),
	)
	// IconSplit is two monitors side by side, for one window per monitor.
	IconSplit = newIcon("split",
		outline(3.25, 4.75, 6, 7.5, 1.5), outline(10.75, 4.75, 6, 7.5, 1.5),
		stroke(6.25, 12.25, 6.25, 15.25), stroke(13.75, 12.25, 13.75, 15.25),
		stroke(4.75, 15.25, 7.75, 15.25), stroke(12.25, 15.25, 15.25, 15.25),
	)
	// IconMonitors is a monitor with an arrow onto another, for choosing
	// which monitor shows what.
	IconMonitors = newIcon("monitors",
		outline(3.25, 3.75, 8.5, 6.5, 1.5), outline(8.25, 9.75, 8.5, 6.5, 1.5),
		stroke(5.5, 12.25, 5.5, 16.25), path(false, 3.75, 14.5, 5.5, 16.25, 7.25, 14.5),
	)
	// IconGather is a monitor with arrows into it from both sides, for
	// bringing the other monitors' windows to one.
	IconGather = newIcon("gather",
		outline(3.25, 3.75, 13.5, 9.5, 1.5), stroke(10, 13.25, 10, 16.25), stroke(7, 16.25, 13, 16.25),
		path(false, 5.75, 6.25, 8, 8.5, 5.75, 10.75), path(false, 14.25, 6.25, 12, 8.5, 14.25, 10.75),
	)
	// IconChevronDown is a small downward chevron, for the narrow button
	// that opens a split button's menu.
	IconChevronDown = newIcon("chevron-down", path(false, 6.75, 8.5, 10, 11.75, 13.25, 8.5))
)

// Icons lists the shared icon set.
func Icons() []Icon {
	return []Icon{
		IconPlay, IconStop, IconPointer, IconKeyboard, IconClipboardSync, IconClipboardSyncOff,
		IconSpeaker, IconSpeakerOff, IconMicrophone, IconMicrophoneOff, IconFullScreen, IconFullScreenExit, IconCamera,
		IconSplit, IconMonitors, IconPrivacyOff, IconPrivacy, IconGather, IconChevronDown,
	}
}
