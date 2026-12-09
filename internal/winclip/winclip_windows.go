//go:build windows

// Package winclip reads and writes every format on the Windows clipboard as
// clipdata, and watches it for changes.
package winclip

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"deskferry/internal/clipdata"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")

	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procEnumClipboardFormats       = user32.NewProc("EnumClipboardFormats")
	procCountClipboardFormats      = user32.NewProc("CountClipboardFormats")
	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procOpenInputDesktop           = user32.NewProc("OpenInputDesktop")
	procSetThreadDesktop           = user32.NewProc("SetThreadDesktop")
	procCloseDesktop               = user32.NewProc("CloseDesktop")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procGetClipboardFormatNameW    = user32.NewProc("GetClipboardFormatNameW")
	procRegisterClipboardFormatW   = user32.NewProc("RegisterClipboardFormatW")
	procGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")
	procAddClipboardFormatListener = user32.NewProc("AddClipboardFormatListener")
	procRemoveClipboardListener    = user32.NewProc("RemoveClipboardFormatListener")
	procRegisterClassExW           = user32.NewProc("RegisterClassExW")
	procCreateWindowExW            = user32.NewProc("CreateWindowExW")
	procDestroyWindow              = user32.NewProc("DestroyWindow")
	procDefWindowProcW             = user32.NewProc("DefWindowProcW")
	procGetMessageW                = user32.NewProc("GetMessageW")
	procDispatchMessageW           = user32.NewProc("DispatchMessageW")
	procPostMessageW               = user32.NewProc("PostMessageW")
	procChangeWindowMessageFilter  = user32.NewProc("ChangeWindowMessageFilterEx")
	procGlobalAlloc                = kernel32.NewProc("GlobalAlloc")
	procGlobalFree                 = kernel32.NewProc("GlobalFree")
	procGlobalLock                 = kernel32.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32.NewProc("GlobalUnlock")
	procGlobalSize                 = kernel32.NewProc("GlobalSize")
	procGetModuleHandleW           = kernel32.NewProc("GetModuleHandleW")
	procGetEnhMetaFileBits         = gdi32.NewProc("GetEnhMetaFileBits")
	procSetEnhMetaFileBits         = gdi32.NewProc("SetEnhMetaFileBits")
	procDeleteEnhMetaFile          = gdi32.NewProc("DeleteEnhMetaFile")
	procDragQueryFileW             = shell32.NewProc("DragQueryFileW")
)

const (
	cfUnicodeText  = 13
	cfDIB          = 8
	cfDIBV5        = 17
	cfHDrop        = 15
	cfEnhMetaFile  = 14
	gmemMoveable   = 0x0002
	wmClipboard    = 0x031D
	wmStop         = 0x8001 // WM_APP + 1
	hwndMessage    = ^uintptr(2)
	dropEffectCopy = 1
)

// standardFormats are the predefined formats copied as raw bytes by name.
var standardFormats = map[uint32]string{4: "CF_SYLK", 5: "CF_DIF", 6: "CF_TIFF", 11: "CF_RIFF", 12: "CF_WAVE", cfEnhMetaFile: "CF_ENHMETAFILE"}

// skipped formats are rebuilt from others, only work inside one process
// (OLE), or describe a drag; files and portable items are carried separately.
var skipped = map[string]bool{
	"embed source": true, "link source": true, "link source descriptor": true, "object descriptor": true,
	"ownerlink": true, "native": true, "objectlink": true, "dataobject": true, "ole private data": true,
	"shell idlist array": true, "shell object offsets": true, "filename": true, "filenamew": true,
	"filecontents": true, "filegroupdescriptor": true, "filegroupdescriptorw": true,
	"preferred dropeffect": true, "performed dropeffect": true, "paste succeeded": true, "dropdescription": true,
	"dragimagebits": true, "dragcontext": true, "usingdefaultdragimage": true, "isshowinglayered": true,
	"isshowingtext": true, "computeddragimage": true, "inshelldragloop": true, "disabledragtext": true,
	"png": true, "html format": true, "rich text format": true,
}

// Sequence is the clipboard's change counter.
func Sequence() uint32 {
	value, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(value)
}

func open() error {
	for range 20 {
		if ok, _, _ := procOpenClipboard.Call(0); ok != 0 {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return errors.New("the clipboard is in use by another program")
}

func register(name string) uint32 {
	ptr, _ := syscall.UTF16PtrFromString(name)
	id, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(ptr)))
	return uint32(id)
}

func formatName(id uint32) string {
	var buf [256]uint16
	n, _, _ := procGetClipboardFormatNameW.Call(uintptr(id), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf[:n])
}

// lastReadProblem records why the last clipboard item could not be read,
// for the error a fully unreadable clipboard reports.
var lastReadProblem string

func globalBytes(handle uintptr) []byte {
	size, _, sizeErr := procGlobalSize.Call(handle)
	if size == 0 {
		lastReadProblem = fmt.Sprintf("GlobalSize: %v", sizeErr)
		return nil
	}
	ptr, _, lockErr := procGlobalLock.Call(handle)
	if ptr == 0 {
		lastReadProblem = fmt.Sprintf("GlobalLock: %v", lockErr)
		return nil
	}
	defer procGlobalUnlock.Call(handle)
	out := make([]byte, size)
	copy(out, unsafe.Slice((*byte)(unsafe.Pointer(ptr)), size))
	return out
}

func clipboardBytes(id uint32) []byte {
	handle, _, callErr := procGetClipboardData.Call(uintptr(id))
	if handle == 0 {
		lastReadProblem = fmt.Sprintf("GetClipboardData(%d): %v", id, callErr)
		return nil
	}
	return globalBytes(handle)
}

// Read copies the clipboard, passwords included (the user chose to sync
// everything), with no size limit: copied files are listed with their paths
// and sizes and read later, while they are sent. Markers that keep a copy out
// of clipboard history travel with it as ordinary formats, so the other PC
// keeps it out too. It returns nil without an error when the clipboard is
// empty.
func Read() (*clipdata.Data, error) {
	var data *clipdata.Data
	var err error
	onInputDesktop(func() { data, err = read() })
	return data, err
}

// onInputDesktop runs fn on a new thread attached to the input desktop.
// Windows hands clipboard data only to threads on the active desktop, and
// DeskFerry's capture helper (LocalSystem) starts elsewhere; it also ties an
// open clipboard to the thread that opened it. The thread is discarded
// afterwards, since it stays locked when the goroutine ends.
func onInputDesktop(fn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()       // never unlocked: the thread exits with the goroutine
		const desktopAccess = 0x01FF // DESKTOP_* rights for clipboard and windows
		if desktop, _, _ := procOpenInputDesktop.Call(0, 0, desktopAccess); desktop != 0 {
			defer procCloseDesktop.Call(desktop)
			procSetThreadDesktop.Call(desktop)
		}
		fn()
	}()
	<-done
}

func read() (*clipdata.Data, error) {
	if err := open(); err != nil {
		return nil, err
	}
	data := &clipdata.Data{}
	var paths []string
	var raws []clipdata.Item
	var dib []byte
	var pngRaw []byte
	virtualFiles := false
	// Where the bitmap and the metafile came in the listing: Windows lists
	// formats it makes from others after the ones the program set, so a
	// bitmap listed first is the program's own.
	order, dibAt, emfAt := 0, -1, -1
	var enumErr error
	formats := 0
	func() {
		defer procCloseClipboard.Call()
		count, _, _ := procCountClipboardFormats.Call()
		formats = int(count)
		lastReadProblem = ""
		seen := map[uint32]bool{}
		handle := func(id uint32) {
			seen[id] = true
			order++
			switch {
			case id == cfUnicodeText:
				if raw := clipboardBytes(id); raw != nil {
					units := unsafe.Slice((*uint16)(unsafe.Pointer(&raw[0])), len(raw)/2)
					end := 0
					for end < len(units) && units[end] != 0 {
						end++
					}
					data.Items = append(data.Items, clipdata.Item{Format: clipdata.Text, Data: []byte(string(utf16.Decode(units[:end])))})
				}
			case id == cfDIBV5:
				dib = clipboardBytes(id)
				if dibAt < 0 {
					dibAt = order
				}
			case id == cfDIB:
				if dib == nil {
					dib = clipboardBytes(id)
				}
				if dibAt < 0 {
					dibAt = order
				}
			case id == cfHDrop:
				handle, _, _ := procGetClipboardData.Call(cfHDrop)
				if handle != 0 {
					count, _, _ := procDragQueryFileW.Call(handle, 0xFFFFFFFF, 0, 0)
					for index := uintptr(0); index < count; index++ {
						length, _, _ := procDragQueryFileW.Call(handle, index, 0, 0)
						buf := make([]uint16, length+1)
						procDragQueryFileW.Call(handle, index, uintptr(unsafe.Pointer(&buf[0])), length+1)
						paths = append(paths, syscall.UTF16ToString(buf))
					}
				}
			case id == cfEnhMetaFile:
				emfAt = order
				handle, _, _ := procGetClipboardData.Call(cfEnhMetaFile)
				if handle != 0 {
					size, _, _ := procGetEnhMetaFileBits.Call(handle, 0, 0)
					if size > 0 {
						buf := make([]byte, size)
						procGetEnhMetaFileBits.Call(handle, size, uintptr(unsafe.Pointer(&buf[0])))
						raws = append(raws, clipdata.Item{Format: clipdata.WindowsPrefix + standardFormats[id], Data: buf})
					}
				}
			case standardFormats[id] != "":
				if raw := clipboardBytes(id); raw != nil {
					raws = append(raws, clipdata.Item{Format: clipdata.WindowsPrefix + standardFormats[id], Data: raw})
				}
			case id >= 0xC000:
				name := formatName(id)
				lower := strings.ToLower(name)
				switch {
				case name == "":
				case lower == "html format":
					if raw := clipboardBytes(id); raw != nil {
						if html, ok := HTMLFromCFHTML(raw); ok {
							data.Items = append(data.Items, clipdata.Item{Format: clipdata.HTML, Data: html})
						}
					}
				case lower == "rich text format":
					if raw := clipboardBytes(id); raw != nil {
						data.Items = append(data.Items, clipdata.Item{Format: clipdata.RTF, Data: []byte(strings.TrimRight(string(raw), "\x00"))})
					}
				case lower == "png":
					pngRaw = clipboardBytes(id)
				case lower == "filegroupdescriptorw":
					virtualFiles = true
				case skipped[lower]:
				default:
					if raw := clipboardBytes(id); raw != nil {
						raws = append(raws, clipdata.Item{Format: clipdata.WindowsPrefix + name, Data: raw})
					}
				}
			}
		}
		for id := uint32(0); ; {
			next, _, callErr := procEnumClipboardFormats.Call(uintptr(id))
			if next == 0 {
				if errno, ok := callErr.(syscall.Errno); ok && errno != 0 {
					enumErr = fmt.Errorf("list the clipboard's formats: %w", errno)
				}
				break
			}
			id = uint32(next)
			lastReadProblem += fmt.Sprintf(" [format %d]", id)
			handle(id)
		}
		// Listing can stop early when a LocalSystem process (the Work PC's
		// capture helper) reads a user's clipboard; ask for the formats that
		// matter directly too.
		probe := []uint32{cfUnicodeText, cfHDrop, cfDIBV5, cfDIB, cfEnhMetaFile}
		for _, name := range []string{"HTML Format", "Rich Text Format", "PNG", "Biff12", "Biff8", "XML Spreadsheet", "Csv", "FileGroupDescriptorW",
			"ExcludeClipboardContentFromMonitorProcessing", "CanIncludeInClipboardHistory", "CanUploadToCloudClipboard"} {
			probe = append(probe, register(name))
		}
		for _, id := range probe {
			if id != 0 && !seen[id] {
				if available, _, _ := procIsClipboardFormatAvailable.Call(uintptr(id)); available != 0 {
					lastReadProblem += fmt.Sprintf(" [probed %d]", id)
					handle(id)
				}
			}
		}
	}()
	switch {
	case pngRaw != nil:
		data.Items = append(data.Items, clipdata.Item{Format: clipdata.PNG, Data: pngRaw})
	case dib != nil:
		if converted, err := DIBToPNG(dib); err == nil {
			data.Items = append(data.Items, clipdata.Item{Format: clipdata.PNG, Data: converted})
		}
	}
	if pngRaw != nil || (dibAt >= 0 && (emfAt < 0 || dibAt < emfAt)) {
		// The picture already travels as PNG; copies of it in other
		// formats only made the transfer many times larger.
		raws = withoutImageCopies(raws)
	}
	data.Items = append(data.Items, raws...)
	if len(paths) > 0 {
		files, err := listFiles(paths)
		if err != nil {
			data.Omitted = append(data.Omitted, fmt.Sprintf("the copied files (%v)", err))
		} else {
			data.Files = files
		}
	} else if virtualFiles {
		data.Omitted = append(data.Omitted, "attachments copied from a program such as Outlook (save them as files first)")
	}
	if data.Empty() && len(data.Omitted) == 0 {
		if enumErr != nil || formats > 0 {
			return nil, fmt.Errorf("the clipboard has %d formats but none could be read (%v; %s)", formats, enumErr, lastReadProblem)
		}
		return nil, nil
	}
	return data, nil
}

// listFiles lists the copied files and folders, a folder before its
// contents, with each file's path on disk and size; nothing is read yet.
func listFiles(paths []string) ([]clipdata.File, error) {
	var files []clipdata.File
	for _, top := range paths {
		base := filepath.Base(top)
		err := filepath.WalkDir(top, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, relErr := filepath.Rel(top, path)
			if relErr != nil {
				return relErr
			}
			name := base
			if rel != "." {
				name = base + "/" + filepath.ToSlash(rel)
			}
			if entry.IsDir() {
				files = append(files, clipdata.File{Path: name, Dir: true})
				return nil
			}
			info, infoErr := entry.Info()
			if infoErr != nil {
				return infoErr
			}
			files = append(files, clipdata.File{Path: name, Source: path, Size: info.Size()})
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("%s could not be read: %w", base, err)
		}
	}
	return files, nil
}

func globalFrom(data []byte) (uintptr, error) {
	handle, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(max(1, len(data))))
	if handle == 0 {
		return 0, errors.New("could not allocate clipboard memory")
	}
	ptr, _, _ := procGlobalLock.Call(handle)
	if ptr == 0 {
		procGlobalFree.Call(handle)
		return 0, errors.New("could not lock clipboard memory")
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), len(data)), data)
	procGlobalUnlock.Call(handle)
	return handle, nil
}

func utf16Bytes(text string) []byte {
	units := utf16.Encode([]rune(text))
	out := make([]byte, 2*len(units)+2)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(out[2*i:], unit)
	}
	return out
}

func dropFiles(paths []string) []byte {
	var units []uint16
	for _, path := range paths {
		units = append(units, utf16.Encode([]rune(path))...)
		units = append(units, 0)
	}
	units = append(units, 0)
	out := make([]byte, 20+2*len(units))
	binary.LittleEndian.PutUint32(out[0:], 20) // pFiles
	binary.LittleEndian.PutUint32(out[16:], 1) // fWide
	for i, unit := range units {
		binary.LittleEndian.PutUint16(out[20+2*i:], unit)
	}
	return out
}

// Write replaces the clipboard with data. Files go on the clipboard as a file
// copy from data.FilesDir when they were received there, otherwise they are
// written under filesDir first.
func Write(data *clipdata.Data, filesDir string) error {
	var err error
	onInputDesktop(func() { err = write(data, filesDir) })
	return err
}

func write(data *clipdata.Data, filesDir string) error {
	type entry struct {
		id      uint32
		bytes   []byte
		emf     bool
		emfData []byte
	}
	var entries []entry
	add := func(id uint32, bytes []byte) {
		if id != 0 {
			entries = append(entries, entry{id: id, bytes: bytes})
		}
	}
	for _, item := range data.Items {
		switch {
		case item.Format == clipdata.Text:
			add(cfUnicodeText, utf16Bytes(string(item.Data)))
		case item.Format == clipdata.HTML:
			add(register("HTML Format"), append(CFHTMLFromHTML(item.Data), 0))
		case item.Format == clipdata.RTF:
			add(register("Rich Text Format"), append(append([]byte(nil), item.Data...), 0))
		case item.Format == clipdata.PNG:
			add(register("PNG"), item.Data)
			if v5, _, err := PNGToDIBs(item.Data); err == nil {
				add(cfDIBV5, v5)
			}
		case strings.HasPrefix(item.Format, clipdata.WindowsPrefix):
			name := strings.TrimPrefix(item.Format, clipdata.WindowsPrefix)
			if name == "CF_ENHMETAFILE" {
				entries = append(entries, entry{id: cfEnhMetaFile, emf: true, emfData: item.Data})
				continue
			}
			id := uint32(0)
			for standard, standardName := range standardFormats {
				if standardName == name {
					id = standard
				}
			}
			if id == 0 && !skipped[strings.ToLower(name)] {
				id = register(name)
			}
			add(id, item.Data)
		}
	}
	if data.FilesDir != "" {
		filesDir = data.FilesDir
	}
	if len(data.Files) > 0 {
		if err := os.MkdirAll(filesDir, 0o755); err != nil {
			return err
		}
		top, err := clipdata.WriteFiles(data, filesDir)
		if err != nil {
			return err
		}
		add(cfHDrop, dropFiles(top))
		effect := make([]byte, 4)
		binary.LittleEndian.PutUint32(effect, dropEffectCopy)
		add(register("Preferred DropEffect"), effect)
	}
	if len(entries) == 0 {
		return errors.New("nothing to put on the clipboard")
	}
	if err := open(); err != nil {
		return err
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()
	set := 0
	for _, e := range entries {
		var handle uintptr
		if e.emf {
			handle, _, _ = procSetEnhMetaFileBits.Call(uintptr(len(e.emfData)), uintptr(unsafe.Pointer(&e.emfData[0])))
			if handle == 0 {
				continue
			}
			if ok, _, _ := procSetClipboardData.Call(cfEnhMetaFile, handle); ok == 0 {
				procDeleteEnhMetaFile.Call(handle)
				continue
			}
			set++
			continue
		}
		handle, err := globalFrom(e.bytes)
		if err != nil {
			continue
		}
		if ok, _, _ := procSetClipboardData.Call(uintptr(e.id), handle); ok == 0 {
			procGlobalFree.Call(handle)
			continue
		}
		set++
	}
	if set == 0 {
		return errors.New("could not set the clipboard")
	}
	return nil
}

// listeners maps watcher windows to their channels.
var (
	listenerMu  sync.Mutex
	listeners   = map[uintptr]chan<- struct{}{}
	classOnce   sync.Once
	className   *uint16
	wndProcFunc uintptr
)

func wndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	if msg == wmClipboard {
		listenerMu.Lock()
		changes := listeners[hwnd]
		listenerMu.Unlock()
		if changes != nil {
			select {
			case changes <- struct{}{}:
			default:
			}
		}
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return ret
}

// Watch reports clipboard changes until ctx ends, using Windows' clipboard
// change notification on a message-only window.
func Watch(ctx context.Context) (<-chan struct{}, error) {
	classOnce.Do(func() {
		className, _ = syscall.UTF16PtrFromString("DeskFerryClipboardWatch")
		wndProcFunc = syscall.NewCallback(wndProc)
		instance, _, _ := procGetModuleHandleW.Call(0)
		type wndClassEx struct {
			size, style                   uint32
			proc                          uintptr
			classExtra, windowExtra       int32
			instance, icon, cursor, brush uintptr
			menuName, className           *uint16
			smallIcon                     uintptr
		}
		class := wndClassEx{proc: wndProcFunc, instance: instance, className: className}
		class.size = uint32(unsafe.Sizeof(class))
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&class)))
	})
	changes := make(chan struct{}, 1)
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		hwnd, _, callErr := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
		if hwnd == 0 {
			ready <- fmt.Errorf("create clipboard watcher window: %v", callErr)
			return
		}
		defer procDestroyWindow.Call(hwnd)
		listenerMu.Lock()
		listeners[hwnd] = changes
		listenerMu.Unlock()
		defer func() {
			listenerMu.Lock()
			delete(listeners, hwnd)
			listenerMu.Unlock()
		}()
		// The Work PC's capture helper runs as LocalSystem: without this,
		// Windows' integrity rules can keep clipboard notices caused by the
		// signed-in user's programs from reaching it.
		procChangeWindowMessageFilter.Call(hwnd, wmClipboard, 1 /* MSGFLT_ALLOW */, 0)
		if ok, _, callErr := procAddClipboardFormatListener.Call(hwnd); ok == 0 {
			ready <- fmt.Errorf("watch the clipboard: %v", callErr)
			return
		}
		defer procRemoveClipboardListener.Call(hwnd)
		ready <- nil
		go func() {
			<-ctx.Done()
			procPostMessageW.Call(hwnd, wmStop, 0, 0)
		}()
		// Backstop: compare the clipboard's change counter twice a second,
		// in case a notice is filtered out anyway. This is a local check of
		// a counter, not a read of the clipboard.
		go func() {
			last := Sequence()
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
				if seq := Sequence(); seq != last {
					last = seq
					select {
					case changes <- struct{}{}:
					default:
					}
				}
			}
		}()
		var msg [48]byte
		for {
			got, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
			if int32(got) <= 0 {
				return
			}
			if *(*uint32)(unsafe.Pointer(&msg[unsafe.Sizeof(uintptr(0))])) == wmStop {
				return
			}
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg[0])))
		}
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return changes, nil
}
