//go:build windows

package screenview

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"deskferry/internal/winaudio"
)

// The privacy screen hides the Work PC from people near it while a viewer
// works on it: each monitor is covered by a black window that Windows leaves
// out of every screen capture (WDA_EXCLUDEFROMCAPTURE), so DeskFerry's own
// capture still sees the desktop underneath, and the speakers are muted,
// which leaves loopback capture of the output, and so the viewer's sound,
// untouched. The sharing banner stays above the black windows.

var (
	procPrivRegisterClassExW         = user32.NewProc("RegisterClassExW")
	procPrivCreateWindowExW          = user32.NewProc("CreateWindowExW")
	procPrivDestroyWindow            = user32.NewProc("DestroyWindow")
	procPrivDefWindowProcW           = user32.NewProc("DefWindowProcW")
	procPrivGetMessageW              = user32.NewProc("GetMessageW")
	procPrivTranslateMessage         = user32.NewProc("TranslateMessage")
	procPrivDispatchMessageW         = user32.NewProc("DispatchMessageW")
	procPrivPostThreadMessageW       = user32.NewProc("PostThreadMessageW")
	procPrivSetTimer                 = user32.NewProc("SetTimer")
	procPrivSetWindowPos             = user32.NewProc("SetWindowPos")
	procPrivSetWindowDisplayAffinity = user32.NewProc("SetWindowDisplayAffinity")
	procPrivSetLayeredWindowAttrs    = user32.NewProc("SetLayeredWindowAttributes")
	procPrivFindWindowExW            = user32.NewProc("FindWindowExW")
	procPrivGetStockObject           = windows.NewLazySystemDLL("gdi32.dll").NewProc("GetStockObject")
	procPrivGetCurrentThreadID       = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCurrentThreadId")
	privacyClassName, _              = syscall.UTF16PtrFromString("DeskFerryPrivacyScreen")
	privacyBannerClass, _            = syscall.UTF16PtrFromString("DeskFerryShareBanner")
	privacyWndProc                   = syscall.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
		result, _, _ := procPrivDefWindowProcW.Call(hwnd, msg, wParam, lParam)
		return result
	})
	privacyClassOnce sync.Once
	privacyClassErr  error
)

const (
	privWSPopup           = 0x80000000
	privWSVisible         = 0x10000000
	privWSExTopmost       = 0x00000008
	privWSExToolWindow    = 0x00000080
	privWSExLayered       = 0x00080000
	privWSExTransparent   = 0x00000020
	privWSExNoActivate    = 0x08000000
	privWDAExcludeCapture = 0x00000011
	privLWAAlpha          = 0x2
	privWMTimer           = 0x0113
	privWMQuit            = 0x0012
	privSWPNoActivate     = 0x0010
	privSWPShow           = 0x0040
	privHWNDTopmost       = ^uintptr(0) // (HWND)-1
	privBlackBrush        = 4
	privacyRecheck        = time.Second
)

type privacyMessage struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

// privacyScreen is the black windows of one session's privacy screen.
type privacyScreen struct {
	mu       sync.Mutex
	threadID uintptr
	done     chan struct{}
}

// errPrivacyUnsupported says this Windows cannot leave a window out of
// screen capture (it needs Windows 10 version 2004 or later).
var errPrivacyUnsupported = errors.New("this version of Windows cannot hide a window from screen capture (Windows 10 version 2004 or later is needed)")

// Enable covers every monitor with black. It fails, showing nothing, when
// Windows cannot keep the black windows out of DeskFerry's own capture.
func (p *privacyScreen) Enable() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done != nil {
		return nil
	}
	started := make(chan error, 1)
	done := make(chan struct{})
	go p.run(started, done)
	if err := <-started; err != nil {
		return err
	}
	p.done = done
	return nil
}

// Disable removes the black windows.
func (p *privacyScreen) Disable() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done == nil {
		return
	}
	procPrivPostThreadMessageW.Call(p.threadID, privWMQuit, 0, 0)
	<-p.done
	p.done = nil
}

// Active reports whether the black windows are up.
func (p *privacyScreen) Active() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.done != nil
}

func registerPrivacyClass() error {
	privacyClassOnce.Do(func() {
		type wndClassEx struct {
			Size                          uint32
			Style                         uint32
			WndProc                       uintptr
			ClsExtra, WndExtra            int32
			Instance, Icon, Cursor, Brush uintptr
			MenuName, ClassName           *uint16
			IconSm                        uintptr
		}
		brush, _, _ := procPrivGetStockObject.Call(privBlackBrush)
		class := wndClassEx{WndProc: privacyWndProc, Brush: brush, ClassName: privacyClassName}
		class.Size = uint32(unsafe.Sizeof(class))
		if atom, _, err := procPrivRegisterClassExW.Call(uintptr(unsafe.Pointer(&class))); atom == 0 {
			privacyClassErr = err
		}
	})
	return privacyClassErr
}

// run owns the black windows: one per monitor, re-placed below the sharing
// banners every second and rebuilt when monitors change.
func (p *privacyScreen) run(started chan<- error, done chan<- struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(done)
	id, _, _ := procPrivGetCurrentThreadID.Call()
	p.threadID = id
	if err := registerPrivacyClass(); err != nil {
		started <- err
		return
	}
	var windowsShown []uintptr
	var layout string
	build := func() error {
		for _, hwnd := range windowsShown {
			procPrivDestroyWindow.Call(hwnd)
		}
		windowsShown = nil
		displays := enumerateDisplays()
		layoutKey, _ := json.Marshal(displays)
		layout = string(layoutKey)
		for _, display := range displays {
			hwnd, _, err := procPrivCreateWindowExW.Call(privWSExTopmost|privWSExToolWindow|privWSExLayered|privWSExTransparent|privWSExNoActivate,
				uintptr(unsafe.Pointer(privacyClassName)), 0, privWSPopup|privWSVisible,
				uintptr(display.X), uintptr(display.Y), uintptr(display.Width), uintptr(display.Height), 0, 0, 0, 0)
			if hwnd == 0 {
				return err
			}
			windowsShown = append(windowsShown, hwnd)
			procPrivSetLayeredWindowAttrs.Call(hwnd, 0, 255, privLWAAlpha)
			// Without this the black would also hide the screen from the viewer.
			if ok, _, _ := procPrivSetWindowDisplayAffinity.Call(hwnd, privWDAExcludeCapture); ok == 0 {
				return errPrivacyUnsupported
			}
		}
		placeBelowBanners(windowsShown)
		return nil
	}
	if err := build(); err != nil {
		for _, hwnd := range windowsShown {
			procPrivDestroyWindow.Call(hwnd)
		}
		started <- err
		return
	}
	started <- nil
	procPrivSetTimer.Call(0, 0, uintptr(privacyRecheck/time.Millisecond), 0)
	var message privacyMessage
	for {
		got, _, _ := procPrivGetMessageW.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		if int32(got) <= 0 {
			break
		}
		if message.Message == privWMTimer && message.Hwnd == 0 {
			if key, _ := json.Marshal(enumerateDisplays()); string(key) != layout {
				_ = build()
			} else {
				placeBelowBanners(windowsShown)
			}
			continue
		}
		procPrivTranslateMessage.Call(uintptr(unsafe.Pointer(&message)))
		procPrivDispatchMessageW.Call(uintptr(unsafe.Pointer(&message)))
	}
	for _, hwnd := range windowsShown {
		procPrivDestroyWindow.Call(hwnd)
	}
}

// placeBelowBanners keeps the black windows on top of everything but the
// sharing banners, which must stay visible while a session is open.
func placeBelowBanners(black []uintptr) {
	after := privHWNDTopmost
	if banner, _, _ := procPrivFindWindowExW.Call(0, 0, uintptr(unsafe.Pointer(privacyBannerClass)), 0); banner != 0 {
		// Directly below the banner (any banner: the others are topmost too and
		// are re-raised by their own windows).
		after = banner
	}
	for _, hwnd := range black {
		procPrivSetWindowPos.Call(hwnd, after, 0, 0, 0, 0, 0x0001|0x0002|privSWPNoActivate|privSWPShow)
		after = hwnd
	}
}

// Speaker muting is shared by every session's helper: the first privacy
// screen mutes the outputs it finds unmuted, and the last one to end unmutes
// them. A record in ProgramData, guarded by a named mutex, lists the sessions
// (helper processes) that keep the speakers muted and the outputs DeskFerry
// muted, so a crashed helper's mute is undone by the next helper or by the
// Work service.

type privacyAudioRecord struct {
	Owners []uint32 `json:"owners"`
	Muted  []string `json:"muted"`
}

func privacyAudioPath() string {
	base := os.Getenv("ProgramData")
	if base == "" {
		base = `C:\ProgramData`
	}
	return filepath.Join(base, "DeskFerry", "privacy-audio.json")
}

// withPrivacyAudio runs change on the record under the machine-wide lock and
// saves it, or removes the file when it lists no owner.
func withPrivacyAudio(change func(record *privacyAudioRecord)) error {
	name, _ := syscall.UTF16PtrFromString(`Global\DeskFerryPrivacyAudio`)
	mutex, err := windows.CreateMutex(nil, false, name)
	if err != nil && mutex == 0 {
		return err
	}
	defer windows.CloseHandle(mutex)
	if event, _ := windows.WaitForSingleObject(mutex, 10_000); event != windows.WAIT_OBJECT_0 && event != windows.WAIT_ABANDONED {
		return errors.New("another session holds the speaker mute record")
	}
	defer windows.ReleaseMutex(mutex)
	path := privacyAudioPath()
	var record privacyAudioRecord
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &record)
	}
	alive := record.Owners[:0]
	for _, owner := range record.Owners {
		if processAlive(owner) {
			alive = append(alive, owner)
		}
	}
	record.Owners = alive
	change(&record)
	if len(record.Owners) == 0 {
		for _, id := range record.Muted {
			_ = winaudio.SetEndpointMuted(id, false)
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, _ := json.Marshal(record)
	return os.WriteFile(path, data, 0o644)
}

func processAlive(pid uint32) bool {
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	event, _ := windows.WaitForSingleObject(handle, 0)
	return event == uint32(windows.WAIT_TIMEOUT)
}

// muteSpeakersFor mutes the default output for the helper process pid,
// recording it if DeskFerry muted it; called again it follows a new default
// output.
func muteSpeakersFor(pid uint32) error {
	return withPrivacyAudio(func(record *privacyAudioRecord) {
		owned := false
		for _, owner := range record.Owners {
			owned = owned || owner == pid
		}
		if !owned {
			record.Owners = append(record.Owners, pid)
		}
		output, _, err := winaudio.DefaultEndpoints()
		if err != nil || output == "" {
			return
		}
		if muted, err := winaudio.EndpointMuted(output); err == nil && !muted {
			if winaudio.SetEndpointMuted(output, true) == nil {
				record.Muted = append(record.Muted, output)
			}
		}
	})
}

// unmuteSpeakersFor ends pid's hold on the mute; the last holder unmutes
// what DeskFerry muted.
func unmuteSpeakersFor(pid uint32) error {
	return withPrivacyAudio(func(record *privacyAudioRecord) {
		kept := record.Owners[:0]
		for _, owner := range record.Owners {
			if owner != pid {
				kept = append(kept, owner)
			}
		}
		record.Owners = kept
	})
}

// RestorePrivacyAudio unmutes outputs a privacy screen left muted when the
// helper that muted them has exited, for example after a crash. The Work
// service calls it when a capture helper exits, and helpers when they start.
func RestorePrivacyAudio() error {
	if _, err := os.Stat(privacyAudioPath()); err != nil {
		return nil
	}
	return withPrivacyAudio(func(*privacyAudioRecord) {})
}
